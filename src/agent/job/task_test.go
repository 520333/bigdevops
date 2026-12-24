//go:build linux

package job

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/pbms"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"
)

func testManager(t *testing.T) *TaskManager {
	sc := &config.AgentConfig{Logger: zap.NewNop(), JobExecC: &config.JobExec{TaskDir: t.TempDir(), ExecTimeoutSeconds: 60}}
	return NewTaskManager(sc)
}

func TestKillUnknownTaskIsIgnored(t *testing.T) {
	tm := testManager(t)
	mark := filepath.Join(t.TempDir(), "ran")
	tm.AssignTask(&pbms.TaskReportResponse{Tasks: []*pbms.TaskAssignOne{{Id: 1, Action: common.AGENT_TASK_ACTION_KILL, ScriptContext: "touch " + mark, Account: "root"}}})
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil || len(tm.LM) != 0 {
		t.Fatal("没有执行过的任务收到终止指令后被启动了")
	}
}

// 脚本的子进程在新会话里（与 su -c 相同），也要一起终止
func TestKillStopsWholeTree(t *testing.T) {
	tm := testManager(t)
	mark := filepath.Join(t.TempDir(), "ran")
	assign := func(action string) {
		tm.AssignTask(&pbms.TaskReportResponse{Tasks: []*pbms.TaskAssignOne{{Id: 2, Action: action, Account: "root",
			ScriptContext: "setsid -w bash -c 'sleep 3; touch " + mark + "'"}}})
	}
	assign(common.AGENT_TASK_ACTION_START)
	time.Sleep(time.Second)
	assign(common.AGENT_TASK_ACTION_KILL)
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(mark); err == nil {
		t.Error("终止后脚本仍然执行完了")
	}
	if s := tm.GetTask(2).GetStatus(); s != common.AGENT_TASK_STATUS_KILLED {
		t.Errorf("状态 = %s", s)
	}
	assign(common.AGENT_TASK_ACTION_KILL) // 重复终止不能崩溃
	time.Sleep(200 * time.Millisecond)
}
