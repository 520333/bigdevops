package rpc

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"testing"

	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestAssignAction(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:rpcjob?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.JobTask{}, &models.JobResult{}); err != nil {
		t.Fatal(err)
	}
	models.Db = db
	s := &JobExecServer{SC: &config.ServerConfig{Logger: zap.NewNop()}}
	task := &models.JobTask{Status: common.JOB_STATUS_RUNNING}
	db.Create(task)
	db.Create(&models.JobResult{JobId: task.ID, HostIP: "running", Status: common.AGENT_TASK_STATUS_RUNNING})
	db.Create(&models.JobResult{JobId: task.ID, HostIP: "done", Status: common.AGENT_TASK_STATUS_SUCCESS})

	for _, c := range []struct{ status, ip, action string }{
		{common.JOB_STATUS_RUNNING, "new", common.AGENT_TASK_ACTION_START},
		{common.JOB_STATUS_KILLING, "running", common.AGENT_TASK_ACTION_KILL},
		{common.JOB_STATUS_KILLING, "new", ""},
		{common.JOB_STATUS_KILLING, "done", ""},
		{common.JOB_STATUS_KILLED, "new", ""},
		{common.JOB_STATUS_PAUSED, "new", ""},
	} {
		db.Model(task).Update("status", c.status)
		if action, ok := s.assignAction(task.ID, c.ip); action != c.action || ok != (c.action != "") {
			t.Errorf("%s/%s: %q %v", c.status, c.ip, action, ok)
		}
	}
}
