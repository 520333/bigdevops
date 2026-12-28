package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// setupStree 建内存库：root(负责人 alice) 下有叶子 a、b。返回以指定用户调用接口的函数
func setupStree(t *testing.T) (root, a, b *models.StreeNode, call func(h gin.HandlerFunc, user, target, body string) string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&models.SystemUser{}, &models.SystemRole{}, &models.StreeNode{}, &models.ResourceDns{}, &models.ResourceEcs{}, &models.ResourceElb{}, &models.ResourceRds{}); err != nil {
		t.Fatal(err)
	}
	models.Db = db
	alice := &models.SystemUser{Username: "alice"}
	for _, u := range []*models.SystemUser{alice, {Username: "bob"}, {Username: "root", Roles: []*models.SystemRole{{RoleName: "超管", RoleValue: "super", Status: "1"}}}} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	root = &models.StreeNode{Title: "root", Level: 1, OpsAdmins: []*models.SystemUser{alice}}
	db.Create(root)
	a = &models.StreeNode{Title: "a", Level: 2, Pid: root.ID, IsLeaf: true}
	b = &models.StreeNode{Title: "b", Level: 2, Pid: root.ID, IsLeaf: true}
	db.Create(a)
	db.Create(b)

	sc := &config.ServerConfig{Logger: zap.NewNop(), SuperRoleName: "super"}
	return root, a, b, func(h gin.HandlerFunc, user, target, body string) string {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", target, strings.NewReader(body))
		c.Set(common.GIN_CTX_CONFIG_CONFIG, sc)
		c.Set(common.GIN_CTX_JWT_USER_NAME, user)
		h(c)
		return w.Body.String()
	}
}

func ok(resp string) bool { return strings.Contains(resp, `"code":0`) }

func TestStreePermission(t *testing.T) {
	root, a, _, call := setupStree(t)
	ecs := &models.ResourceEcs{InstanceId: "i-1"}
	models.Db.Create(ecs)
	elb := &models.ResourceElb{LoadBalancerId: "lb-1"}
	elb.Hash = "lb"
	models.Db.Create(elb)
	rds := &models.ResourceRds{DBInstanceId: "rds-1"}
	rds.Hash = "rds"
	models.Db.Create(rds)
	models.Db.Create(&models.ResourceDns{Domain: "a.com"})

	bind := fmt.Sprintf(`{"node_id":%d,"resource_ids":["1"]}`, a.ID)
	cases := []struct {
		name string
		h    gin.HandlerFunc
		body string
	}{
		{"编辑", updateStreeNode, fmt.Sprintf(`{"id":%d,"desc":"x"}`, a.ID)},
		{"绑定ECS", bindEcsToStreeNode, bind}, {"解绑ECS", unBindEcsToStreeNode, bind},
		{"绑定ELB", bindElbToStreeNode, bind}, {"解绑ELB", unBindElbToStreeNode, bind},
		{"绑定RDS", bindRdsToStreeNode, bind}, {"解绑RDS", unBindRdsToStreeNode, bind},
		{"绑定DNS", bindDnsToStreeNode, bind}, {"解绑DNS", unBindDnsToStreeNode, bind},
	}
	for _, tc := range cases {
		if r := call(tc.h, "bob", "/", tc.body); ok(r) {
			t.Errorf("%s：不是负责人也成功了", tc.name)
		}
		for _, user := range []string{"alice", "root"} { // 上级节点负责人、超管
			if r := call(tc.h, user, "/", tc.body); !ok(r) {
				t.Errorf("%s：%s 应该成功，返回 %s", tc.name, user, r)
			}
		}
	}

	// 请求里自带负责人不能绕过，也不能顺带绑定资源
	for _, body := range []string{
		`{"title":"x","ops_admins":[{"userName":"bob"}]}`,
		fmt.Sprintf(`{"title":"x","pId":%d,"ops_admins":[{"userName":"bob"}]}`, root.ID),
	} {
		if r := call(createStreeNode, "bob", "/", body); ok(r) {
			t.Errorf("bob 不应能创建节点：%s", body)
		}
	}
	if r := call(createStreeNode, "alice", "/", fmt.Sprintf(`{"title":"c","pId":%d,"bind_ecss":[{"id":1}]}`, root.ID)); !ok(r) {
		t.Fatalf("alice 创建子节点失败：%s", r)
	}
	var c models.StreeNode
	models.Db.Preload("BindEcss").Where("title = 'c'").First(&c)
	if len(c.BindEcss) != 0 {
		t.Error("创建节点时不应写入请求里的资源绑定")
	}

	// 不能把自己的节点移到没有权限的节点下
	other := &models.StreeNode{Title: "other", Level: 1}
	models.Db.Create(other)
	if r := call(updateStreeNode, "alice", "/", fmt.Sprintf(`{"id":%d,"pId":%d}`, a.ID, other.ID)); ok(r) {
		t.Error("移动到没有权限的节点下不应成功")
	}
}

func TestStreeCycleAndTitle(t *testing.T) {
	root, a, b, call := setupStree(t)
	for name, body := range map[string]string{
		"父节点是自己":  fmt.Sprintf(`{"id":%d,"pId":%d}`, root.ID, root.ID),
		"父节点是下级":  fmt.Sprintf(`{"id":%d,"pId":%d}`, root.ID, a.ID),
		"父节点不存在":  fmt.Sprintf(`{"id":%d,"pId":999}`, a.ID),
		"改成同级的名称": fmt.Sprintf(`{"id":%d,"title":"b"}`, a.ID),
	} {
		if r := call(updateStreeNode, "root", "/", body); ok(r) {
			t.Errorf("%s 不应成功", name)
		}
	}
	for name, body := range map[string]string{
		"同名":  fmt.Sprintf(`{"title":" a ","pId":%d}`, root.ID),
		"空名称": fmt.Sprintf(`{"title":" ","pId":%d}`, root.ID),
	} {
		if r := call(createStreeNode, "root", "/", body); ok(r) {
			t.Errorf("新建%s节点不应成功", name)
		}
	}
	if r := call(createStreeNode, "root", "/", `{"title":"a","level":1}`); !ok(r) {
		t.Errorf("不同父节点下可以同名：%s", r)
	}

	// 历史上已经重名的节点，不改名时仍能编辑
	models.Db.Model(b).Update("title", "a")
	if r := call(updateStreeNode, "root", "/", fmt.Sprintf(`{"id":%d,"title":"a","desc":"新描述"}`, b.ID)); !ok(r) {
		t.Errorf("已重名的节点应能编辑描述：%s", r)
	}

	// 库里已经成环时，查询要能正常结束
	models.Db.Model(root).Update("pid", a.ID)
	models.Db.Model(a).Update("is_leaf", false)
	call(getStreeNodeSelect, "root", "/", "")
	call(getChildrenStreeNodes, "root", "/", "")
	if err := a.GetFullNodePath(); err == nil {
		t.Error("成环时应返回错误")
	}
	if nodes, _ := models.GetSubtreeNodeIds(root.ID); len(nodes) != 3 {
		t.Errorf("成环时应得到 2 个下级节点，得到 %d", len(nodes))
	}
}

func TestStreeDnsPerNode(t *testing.T) {
	root, a, b, call := setupStree(t)
	ecs := &models.ResourceEcs{InstanceId: "i-b"}
	models.Db.Create(ecs)
	ecs.UpdateBindNodes([]*models.StreeNode{b})
	bound := &models.ResourceDns{Domain: "a.com", Name: "www", Type: "A"}
	models.Db.Create(bound)
	models.Db.Create(&models.ResourceDns{Domain: "b.com", Name: "www", Type: "A", EcsInstanceId: "i-b", AssociatedInstanceId: "i-b"})
	bound.UpdateBindNodes([]*models.StreeNode{a})

	targets := call(getDnsBlackboxTargets, "", fmt.Sprintf("/?leafNodeIds=%d,%d", a.ID, b.ID), "")
	for _, want := range []string{"https://www.a.com", "https://www.b.com"} {
		if !strings.Contains(targets, want) {
			t.Errorf("拨测目标缺少 %s：%s", want, targets)
		}
	}

	list := func(node uint, extra string) (total int) {
		var resp struct{ Result struct{ Total int } }
		json.Unmarshal([]byte(call(fetchResourceByNode, "root", fmt.Sprintf("/?resourceType=dns&nodeId=%d%s", node, extra), "")), &resp)
		return resp.Result.Total
	}
	for _, tc := range []struct {
		node  uint
		extra string
		want  int
	}{{root.ID, "", 2}, {a.ID, "", 1}, {b.ID, "", 1}, {root.ID, "&keyword=b.com", 1}} {
		if got := list(tc.node, tc.extra); got != tc.want {
			t.Errorf("节点 %d%s 有 %d 条域名，应为 %d", tc.node, tc.extra, got, tc.want)
		}
	}
	n, _ := models.GetStreeNodeById(int(root.ID))
	if n.FillFrontAllData(); n.DnsNum != 2 {
		t.Errorf("上级节点统计到 %d 条域名，应为 2", n.DnsNum)
	}
}

func TestElbTypeFilter(t *testing.T) {
	_, a, _, call := setupStree(t)
	for _, typ := range []string{"application", "alb", "network", "clb"} {
		o := &models.ResourceElb{LoadBalancerId: typ, LoadBalancerType: typ}
		o.Hash = typ
		models.Db.Create(o)
		o.UpdateBindNodes([]*models.StreeNode{a})
	}
	for typ, want := range map[string]string{"alb": `"total":2`, "nlb": `"total":1`, "clb": `"total":1`, "": `"total":4`} {
		if r := call(fetchResourceByNode, "root", fmt.Sprintf("/?resourceType=elb&nodeId=%d&type=%s", a.ID, typ), ""); !strings.Contains(r, want) {
			t.Errorf("类型 %q 应为 %s，返回 %s", typ, want, r)
		}
	}
}

func TestSearchResources(t *testing.T) {
	_, a, b, call := setupStree(t)
	ecs := &models.ResourceEcs{InstanceId: "i-1", InstanceName: "web_1", HostName: "host-1", PrivateIpAddress: models.StringArray{"10.0.0.1"}}
	ecs.Hash = "1"
	models.Db.Create(ecs)
	free := &models.ResourceEcs{InstanceId: "i-2", InstanceName: "webx1", PrivateIpAddress: models.StringArray{"10.0.0.2"}}
	free.Hash = "2"
	models.Db.Create(free)
	ecs.UpdateBindNodes([]*models.StreeNode{a, b})
	models.Db.Create(&models.ResourceDns{Domain: "a.com", Name: "www.api", Type: "A", Value: "10.0.0.1", EcsInstanceId: "i-1", AssociatedInstanceId: "i-1"})
	bound := &models.ResourceDns{Domain: "b.com", Name: "@", Type: "A", Value: "1.1.1.1"}
	models.Db.Create(bound)
	bound.UpdateBindNodes([]*models.StreeNode{b})

	search := func(kw string) string {
		var resp struct{ Result struct{ Items []resourceHit } }
		json.Unmarshal([]byte(call(fetchResourceByNode, "root", "/?keyword="+url.QueryEscape(kw), "")), &resp)
		var out []string
		for _, h := range resp.Result.Items {
			out = append(out, fmt.Sprintf("%s:%s%v", h.Type, h.Name, h.NodeIds))
		}
		return strings.Join(out, " ")
	}
	// b 手动绑定过域名，自动关联的 www.api.a.com 只出现在 a
	dns := fmt.Sprintf("dns:www.api.a.com[%d]", a.ID)
	web := fmt.Sprintf("ecs:web_1[%d %d]", a.ID, b.ID)
	for kw, want := range map[string]string{
		"10.0.0.1":      web + " " + dns,
		"HOST-1":        web,
		"web_1":         web, // _ 不是通配符，不能搜到 webx1
		"i-2":           "ecs:webx1[]",
		"www.api.a.com": dns,
		"api.a":         dns,
		"b.com":         fmt.Sprintf("dns:b.com[%d]", b.ID),
		"%":             "",
		"没有":            "",
	} {
		if got := search(kw); got != want {
			t.Errorf("搜索 %q 得到 %q，应为 %q", kw, got, want)
		}
	}

	// 关联弹窗的列表要带上已绑定的节点
	var list struct{ Result []models.ResourceEcs }
	json.Unmarshal([]byte(call(getResourceEcsUnbindList, "root", "/", "")), &list)
	if len(list.Result) != 2 || len(list.Result[0].BindNodes) != 2 || len(list.Result[1].BindNodes) != 0 {
		t.Errorf("主机列表的绑定节点不对：%+v", list.Result)
	}
}
