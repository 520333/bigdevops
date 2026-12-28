package view_server

import (
	"bigdevops/src/models"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSelfHosts(t *testing.T) {
	root, a, b, call := setupStree(t)
	count := func() (n int64) { models.Db.Model(&models.ResourceEcs{}).Count(&n); return }
	create := func(user string, node uint, hosts string) string {
		return call(createSelfHosts, user, "/", fmt.Sprintf(`{"node_id":%d,"hosts":[%s]}`, node, hosts))
	}
	cloud := &models.ResourceEcs{InstanceId: "i-1", InstanceName: "cloud", PrivateIpAddress: models.StringArray{"10.0.0.9"}}
	cloud.Vendor, cloud.Hash = "aws", "x"
	models.Db.Create(cloud)

	one := `{"name":"db-1","privateIps":["10.0.0.1"," 10.0.0.2 "],"cpu":4,"memoryGb":8,"diskGb":100,"env":"prod"}`
	if r := create("bob", a.ID, one); ok(r) || count() != 1 {
		t.Fatal("不是负责人不能录入到节点：", r)
	}
	if r := create("alice", root.ID, one); ok(r) {
		t.Fatal("不能绑定到非叶子节点")
	}
	if r := create("alice", a.ID, one); !ok(r) {
		t.Fatal(r)
	}
	var h models.ResourceEcs
	models.Db.Preload("BindNodes").Where("instance_name = 'db-1'").First(&h)
	if h.Vendor != "self" || h.VmType != 2 || h.Memory != 8192 || len(h.PrivateIpAddress) != 2 || h.PrivateIpAddress[1] != "10.0.0.2" ||
		len(h.BindNodes) != 1 || h.BindNodes[0].ID != a.ID || !strings.HasPrefix(h.InstanceId, manualIdPrefix) {
		t.Errorf("录入结果不对：%+v", h)
	}
	if n, _ := models.GetStreeNodeById(int(a.ID)); n.Title != "a" {
		t.Error("录入时改到了节点")
	}

	// 批量：一台有问题就全部不录入，并指出行号
	r := create("root", 0, `{"row":2,"name":"ok","privateIps":["10.0.1.1"]},{"row":3,"name":"","privateIps":["10.0.1.2"]},{"row":4,"name":"x","privateIps":["10.0.0.300"]},
		{"row":5,"name":"x","privateIps":["10.0.0.9"]},{"row":6,"name":"x","privateIps":["10.0.1.1"]},{"row":7,"name":"x"},{"row":8,"name":"x","privateIps":["10.0.1.8"],"env":"foo"},{"row":9,"name":"x","sn":"i-1","privateIps":["10.0.1.9"]}`)
	for _, want := range []string{"第 3 行：名称不能为空", "第 4 行：IP 10.0.0.300", "第 5 行：内网 IP 10.0.0.9 和已有主机「cloud」重复", "第 6 行：内网 IP 10.0.1.1 和第 2 行重复", "第 7 行：至少填一个", "第 8 行：环境", "第 9 行：SN i-1"} {
		if !strings.Contains(r, want) {
			t.Errorf("缺少提示 %q：%s", want, r)
		}
	}
	if count() != 2 {
		t.Error("有错误时不应录入任何机器")
	}
	if r := create("root", 0, `{"name":"m1","privateIps":["10.0.1.1"]},{"name":"m2","sn":"SN2","privateIps":["10.0.1.2"]}`); !ok(r) || count() != 4 {
		t.Fatal("批量录入失败：", r)
	}

	// 编辑
	upd := fmt.Sprintf(`{"id":%d,"name":"db-1b","privateIps":["10.0.0.1"],"cpu":8}`, h.ID)
	if r := call(updateSelfHost, "bob", "/", upd); ok(r) {
		t.Error("不是负责人不能编辑")
	}
	if r := call(updateSelfHost, "alice", "/", upd); !ok(r) {
		t.Error(r)
	}
	old := h.InstanceId
	h = models.ResourceEcs{}
	models.Db.Preload("BindNodes").Where("instance_name = 'db-1b'").First(&h)
	if h.Cpu != 8 || h.InstanceId != old || len(h.BindNodes) != 1 {
		t.Errorf("编辑结果不对：%+v", h)
	}
	if r := call(updateSelfHost, "root", "/", fmt.Sprintf(`{"id":%d,"name":"x","privateIps":["10.9.9.9"]}`, cloud.ID)); ok(r) {
		t.Error("不能编辑云主机")
	}

	// 下架
	del := func(user string, ids ...uint) string {
		body, _ := json.Marshal(map[string]any{"ids": ids})
		return call(deleteSelfHosts, user, "/", string(body))
	}
	if ok(del("root", cloud.ID)) || ok(del("bob", h.ID)) {
		t.Error("云主机、没有节点权限时不能下架")
	}
	models.Db.Model(&h).Update("last_heartbeat_time", time.Now())
	if r := del("alice", h.ID); ok(r) || !strings.Contains(r, "Agent 还在上报") {
		t.Error(r)
	}
	if r := call(updateSelfHost, "alice", "/", upd); ok(r) {
		t.Error("Agent 维护的机器不能手动编辑")
	}
	models.Db.Model(&h).Update("last_heartbeat_time", time.Now().Add(-time.Hour))
	if r := del("alice", h.ID); !ok(r) || count() != 3 {
		t.Error("下架失败：", r)
	}
	var links int64
	if models.Db.Table("resource_stree_bind_ecss").Count(&links); links != 0 {
		t.Error("下架后还有绑定关系")
	}
	_ = b
}

// TestResourceList 列表的筛选、分页和统计
func TestResourceList(t *testing.T) {
	root, a, b, call := setupStree(t)
	now, old := time.Now(), time.Now().Add(-time.Hour)
	add := func(id, vendor, status, account string, beat *time.Time, nodes ...*models.StreeNode) *models.ResourceEcs {
		e := &models.ResourceEcs{InstanceId: id, InstanceName: "n_" + id, Status: status, LastHeartbeatTime: beat, Cpu: 2, Memory: 1024, PrivateIpAddress: models.StringArray{"10.0.0." + id}}
		e.Vendor, e.AccountName, e.Hash = vendor, account, id
		models.Db.Create(e)
		e.UpdateBindNodes(nodes)
		return e
	}
	add("1", "aws", "running", "Acc(1)", nil, a, b) // 绑了两个节点只算一台
	add("2", "aliyun", "Stopped", "ali", nil, a)
	add("3", "self", "Running", "", &now, a)
	add("4", "self", "Running", "", &old, b) // 库里是在线，实际心跳超时
	add("5", "self", "", "", nil, b)
	add("6", "aws", "running", "", nil) // 没有绑定
	for i, typ := range []string{"application", "ALB", "network"} {
		lb := &models.ResourceElb{LoadBalancerId: fmt.Sprintf("lb%d", i), LoadBalancerType: typ}
		lb.Hash = fmt.Sprint(i)
		models.Db.Create(lb)
		lb.UpdateBindNodes([]*models.StreeNode{a})
	}
	rds := &models.ResourceRds{DBInstanceId: "r1", DBInstanceStatus: "Available"}
	rds.Hash = "r"
	models.Db.Create(rds)
	rds.UpdateBindNodes([]*models.StreeNode{a})
	for _, d := range []*models.ResourceDns{{Domain: "a.com", Name: "x", Type: "A", EcsInstanceId: "1"}, {Domain: "a.com", Name: "lb", Type: "CNAME", AssociatedInstanceId: "lb0"}, {Domain: "b.com", Name: "m", Type: "A"}, {Domain: "c.com", Name: "none", Type: "A"}} {
		models.Db.Create(d)
		if d.Name == "m" {
			d.UpdateBindNodes([]*models.StreeNode{b})
		}
	}

	list := func(node *models.StreeNode, query string) string {
		var resp struct {
			Result struct {
				Total int
				Items []struct{ InstanceId, LoadBalancerId, DBInstanceId, Name string }
			}
		}
		json.Unmarshal([]byte(call(fetchResourceByNode, "root", fmt.Sprintf("/?nodeId=%d&%s", node.ID, query), "")), &resp)
		out := []string{fmt.Sprint(resp.Result.Total)}
		for _, i := range resp.Result.Items {
			out = append(out, i.InstanceId+i.LoadBalancerId+i.DBInstanceId+i.Name)
		}
		return strings.Join(out, " ")
	}
	for _, tc := range []struct {
		node        *models.StreeNode
		query, want string
	}{
		{root, "resourceType=ecs", "5 1 2 3 4 5"},
		{root, "resourceType=ecs&page=2&pageSize=2", "5 3 4"},
		{b, "resourceType=ecs", "3 1 4 5"},
		{root, "resourceType=ecs&status=running", "2 1 3"},
		{root, "resourceType=ecs&status=stopped", "2 2 4"},
		{root, "resourceType=ecs&status=unknown", "1 5"},
		{root, "resourceType=ecs&status=running&vendor=self", "1 3"},
		{root, "resourceType=ecs&account=acc", "1 1"},
		{root, "resourceType=ecs&keyword=10.0.0.2", "1 2"},
		{root, "resourceType=ecs&keyword=N_4", "1 4"},
		{root, "resourceType=ecs&keyword=none", "0"},
		{root, "resourceType=elb&type=alb", "2 lb0 lb1"},
		{a, "resourceType=elb&type=nlb", "1 lb2"},
		{b, "resourceType=elb", "0"},
		{root, "resourceType=rds&status=available", "1 r1"},
		{a, "resourceType=dns", "2 lb x"}, // 自动关联
		{b, "resourceType=dns", "1 m"},    // 手动绑定后不再自动关联
		{root, "resourceType=dns&type=A&keyword=x.a.com", "1 x"},
	} {
		got := list(tc.node, tc.query)
		if strings.Contains(tc.query, "dns") { // 按更新时间排序，这里不比较顺序
			f := strings.Fields(got)
			if len(f) == 3 && f[1] > f[2] {
				got = f[0] + " " + f[2] + " " + f[1]
			}
		}
		if got != tc.want {
			t.Errorf("%s %s 得到 %q，应为 %q", tc.node.Title, tc.query, got, tc.want)
		}
	}
	if r := call(fetchResourceByNode, "root", "/?nodeId=999&resourceType=ecs", ""); ok(r) {
		t.Error("节点不存在时应报错")
	}

	nodes, _ := models.GetStreeNodeByLevel(1)
	leaf, _ := models.GetStreeNodesByPId(int(root.ID))
	nodes = append(nodes, leaf...)
	for range 2 { // 重复填充不能翻倍
		if err := models.FillStreeNodes(nodes); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, n := range nodes {
		got = append(got, fmt.Sprintf("%s ecs%d cpu%d mem%d elb%d rds%d dns%d leaf%d", n.NodePath, n.EcsNum, n.EcsCpuTotal, n.EcsMemoryTotal, n.ElbNum, n.RdsNum, n.DnsNum, n.LeafNodeNum))
	}
	want := "root ecs5 cpu10 mem5 elb3 rds1 dns3 leaf2,root.a ecs3 cpu6 mem3 elb3 rds1 dns2 leaf0,root.b ecs3 cpu6 mem3 elb0 rds0 dns1 leaf0"
	if strings.Join(got, ",") != want {
		t.Errorf("统计不对：\n%s\n应为\n%s", strings.Join(got, ","), want)
	}
}
