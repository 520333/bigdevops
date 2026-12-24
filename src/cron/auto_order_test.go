package cron

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestAutoOrderDoesNotFakeSuccess(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:autoorder?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.WorkOrderInstance{}); err != nil {
		t.Fatal(err)
	}
	models.Db = db
	cm := &CronManager{Sc: &config.ServerConfig{Logger: zap.NewNop(), WorkOrderAutoActionC: &config.WorkOrderAutoAction{ServiceAccount: "robot"}}}
	order := func(title string, age time.Duration) *models.WorkOrderInstance {
		o := &models.WorkOrderInstance{Title: title, Status: common.WORKORDER_INSTANCE_PENDING_ACTION, CurrentFlowNode: "robot",
			ActualFlowData: `[{"type":"执行节点","actualUser":"","defineUserOrGroup":"robot"}]`}
		if err := db.Create(o).Error; err != nil {
			t.Fatal(err)
		}
		db.Model(o).UpdateColumn("updated_at", time.Now().Add(-age))
		return o
	}
	read := func(o *models.WorkOrderInstance) (r models.WorkOrderInstance) {
		db.First(&r, o.ID)
		return
	}

	ecs := order("vm", 0)
	cm.RunAutoOrderOneByEcs(ecs)
	if r := read(ecs); r.Status != common.WORKORDER_INSTANCE_APPROVAL_REJECT || r.CurrentFlowNode != "" || !strings.Contains(r.ActualFlowData, "没有创建虚拟机") {
		t.Errorf("虚拟机工单: %s %q %s", r.Status, r.CurrentFlowNode, r.ActualFlowData)
	}
	running := order("running", time.Minute)
	cm.RunAutoOrderOnePipeline(running)
	if r := read(running); r.Status != common.WORKORDER_INSTANCE_PENDING_ACTION {
		t.Errorf("正在创建的流水线工单被改成了 %s", r.Status)
	}
	lost := order("lost", time.Hour)
	cm.RunAutoOrderOnePipeline(lost)
	if r := read(lost); r.Status != common.WORKORDER_INSTANCE_APPROVAL_REJECT {
		t.Errorf("中断的流水线工单: %s", r.Status)
	}
}
