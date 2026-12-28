package rpc

import (
	"bigdevops/src/config"
	"bigdevops/src/models"
	"bigdevops/src/pbms"
	"context"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

func TestAgentInfoReport(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&models.StreeNode{}, &models.ResourceEcs{}); err != nil {
		t.Fatal(err)
	}
	models.Db = db
	s := &InfoReportServer{SC: &config.ServerConfig{Logger: zap.NewNop()}}
	report := func(sn, ip string) string {
		r, err := s.AgentInfoReport(context.Background(), &pbms.AgentInfoReportRequest{Sn: sn, Ip: ip, Hostname: "h-" + sn, Cpu: 2, Mem: 2048, Disk: 50})
		if err != nil {
			t.Fatal(err)
		}
		return r.Status
	}
	get := func(id uint) (e models.ResourceEcs) { db.Preload("BindNodes").First(&e, id); return }

	// 云主机：磁盘信息以云平台为准，没有时才用 Agent 的
	node := &models.StreeNode{Title: "n", IsLeaf: true}
	db.Create(node)
	cloud := &models.ResourceEcs{InstanceId: "i-1", PrivateIpAddress: models.StringArray{"10.0.0.1"}, DiskIds: models.StringArray{"d-1(100G)", "d-2(20G)"}}
	cloud.Vendor, cloud.Hash = "aws", "1"
	noDisk := &models.ResourceEcs{InstanceId: "i-2", PrivateIpAddress: models.StringArray{"10.0.0.2"}}
	noDisk.Vendor, noDisk.Hash = "aws", "2"
	for _, e := range []*models.ResourceEcs{cloud, noDisk} {
		db.Create(e)
		e.UpdateBindNodes([]*models.StreeNode{node})
	}
	report("uuid-1", "10.0.0.1")
	report("uuid-2", "10.0.0.2")
	if got := get(cloud.ID).DiskIds; len(got) != 2 || got[0] != "d-1(100G)" {
		t.Errorf("云磁盘信息被覆盖：%v", got)
	}
	// 旧版 Agent 写入的纯数字也要计入
	old := &models.ResourceEcs{InstanceId: "i-3", DiskIds: models.StringArray{"30"}}
	old.Hash = "3"
	db.Create(old)
	old.UpdateBindNodes([]*models.StreeNode{node})
	n, _ := models.GetStreeNodeById(int(node.ID))
	if n.FillFrontAllData(); n.EcsDiskTotal != 200 {
		t.Errorf("磁盘合计 %d，应为 200", n.EcsDiskTotal)
	}

	// 自建机：SN 变化后沿用原记录和绑定
	report("sn-old", "10.9.9.9")
	var self models.ResourceEcs
	db.Where("instance_id = ?", "sn-old").First(&self)
	self.UpdateBindNodes([]*models.StreeNode{node})
	if report("sn-new", "10.9.9.9") != "failed" || get(self.ID).InstanceId != "sn-old" {
		t.Error("原机器还在线时，不应被同 IP 的另一台机器覆盖")
	}
	db.Model(&models.ResourceEcs{}).Where("id = ?", self.ID).Update("last_heartbeat_time", time.Now().Add(-time.Hour))
	if s := report("sn-new", "10.9.9.9"); s != "success" {
		t.Errorf("原机器离线后应更新成功，返回 %s", s)
	}
	e := get(self.ID)
	e.FillFrontAllData()
	if e.InstanceId != "sn-new" || e.HostName != "h-sn-new" || e.Status != "Running" || len(e.BindNodes) != 1 {
		t.Errorf("SN 变化后记录没有更新：%s %s %s 绑定 %d", e.InstanceId, e.HostName, e.Status, len(e.BindNodes))
	}
	if report("sn-new", "10.9.9.9") != "success" {
		t.Error("更新后应能正常上报")
	}

	// 手动录入的机器装上 Agent 后，按 IP 认领，保留名称、其他 IP、说明和环境
	manual := &models.ResourceEcs{InstanceId: "manual-1", InstanceName: "支付库", Description: "说明", PrivateIpAddress: models.StringArray{"10.8.0.1", "10.8.0.2"}}
	manual.Vendor, manual.Hash, manual.Env = "self", "m", "prod"
	db.Create(manual)
	manual.UpdateBindNodes([]*models.StreeNode{node})
	report("sn-m", "10.8.0.2")
	report("sn-m", "10.8.0.2")
	m := get(manual.ID)
	if m.InstanceId != "sn-m" || m.HostName != "h-sn-m" || m.InstanceName != "支付库" || len(m.PrivateIpAddress) != 2 ||
		m.Description != "说明" || m.Env != "prod" || m.LastHeartbeatTime == nil || len(m.BindNodes) != 1 {
		t.Errorf("认领手动录入的机器后数据不对：%+v", m)
	}
}
