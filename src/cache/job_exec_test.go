package cache

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"context"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestSyncCacheKill(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:jobexec?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.JobTask{}, &models.JobResult{}); err != nil {
		t.Fatal(err)
	}
	models.Db = db
	task := &models.JobTask{Title: "t", Status: common.JOB_STATUS_RUNNING, HostsRaw: `["a","b","c","d"]`, BatchSize: 2, OnErrorStrategy: common.JOB_ONERROR_STRATEGY_STOP}
	db.Create(task)
	tc := NewTaskCache(&config.ServerConfig{Logger: zap.NewNop()})
	check := func(name, want string) {
		t.Helper()
		tc.SyncCache(context.Background())
		got := ""
		for _, ip := range []string{"a", "b", "c", "d"} {
			if len(tc.GetTaskByIp(ip)) > 0 {
				got += ip
			}
		}
		if got != want {
			t.Errorf("%s: 下发给 %q，应为 %q", name, got, want)
		}
	}
	status := func() string {
		dbTask, _ := models.GetJobTaskById(int(task.ID))
		return dbTask.Status
	}

	check("首批", "ab")
	a := &models.JobResult{JobId: task.ID, HostIP: "a", Status: common.AGENT_TASK_STATUS_RUNNING}
	b := &models.JobResult{JobId: task.ID, HostIP: "b", Status: common.AGENT_TASK_STATUS_RUNNING}
	db.Create(a)
	db.Create(b)
	check("第二批", "cd")

	task.Status, task.Action = common.JOB_STATUS_KILLING, common.AGENT_TASK_ACTION_KILL
	_ = task.UpdateOne()
	check("终止只发给正在执行的机器", "ab")

	a.Status = common.AGENT_TASK_STATUS_KILLED
	_ = a.UpdateOne()
	_ = a.JudgeByOnErrorStrategy()
	if status() != common.JOB_STATUS_KILLING {
		t.Errorf("一台停止后，任务状态不应按错误策略变成 %s", status())
	}
	check("继续终止剩下的机器", "b")

	b.Status = common.AGENT_TASK_STATUS_KILLED
	_ = b.UpdateOne()
	check("全部停止", "")
	if status() != common.JOB_STATUS_KILLED {
		t.Errorf("状态 = %s，应为已终止", status())
	}
	check("没有任务时清空缓存", "")

	// 机器一直没有响应时，不能永远停在终止中
	b.Status = common.AGENT_TASK_STATUS_RUNNING
	_ = b.UpdateOne()
	db.Model(task).UpdateColumns(map[string]interface{}{"status": common.JOB_STATUS_KILLING, "updated_at": time.Now().Add(-killWaitLimit - time.Minute)})
	check("超时放弃", "")
	if status() != common.JOB_STATUS_KILLED {
		t.Errorf("超时后状态 = %s", status())
	}
}
