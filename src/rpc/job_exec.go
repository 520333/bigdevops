package rpc

import (
	"bigdevops/src/cache"
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"bigdevops/src/pbms"
	"context"

	"go.uber.org/zap"
)

type JobExecServer struct {
	pbms.JobExecServer
	SC        *config.ServerConfig
	taskCache *cache.TaskCache
}

func (s *JobExecServer) TaskReport(ctx context.Context, in *pbms.TaskReportRequest) (resp *pbms.TaskReportResponse, err error) {
	s.SC.Logger.Info("收到任务执行结果上报请求",
		zap.String("ip", in.GetIp()),
		zap.String("hostname", in.GetHostname()),
	)

	// 刷新 Agent 机器心跳保活
	_ = models.UpdateEcsHeartbeatByIp(in.GetIp())

	// 1.结果落库
	// 2 是否有新任务需要下发
	resp = &pbms.TaskReportResponse{}
	for _, result := range in.GetResults() {
		result := result
		s.SC.Logger.Info("收到结果上报的请求：每个任务结果",
			zap.String("ip", in.GetIp()),
			zap.String("hostname", in.GetHostname()),
			zap.Any("任务id", result.Id),
			zap.Any("任务状态", result.Status),
			zap.Any("任务stdout", result.Stdout),
			zap.Any("任务stderr", result.Stderr),
		)

		dbResult, err := models.GetJobResultByJobIdAndHostIp(int(result.Id), in.GetIp())
		if err != nil {
			s.SC.Logger.Error("收到结果上报的请求：更新结果前查询记录错误",
				zap.Error(err),
				zap.String("ip", in.GetIp()),
				zap.String("hostname", in.GetHostname()),
				zap.Any("任务id", result.Id),
				zap.Any("任务状态", result.Status),
				zap.Any("任务stdout", result.Stdout),
				zap.Any("任务stderr", result.Stderr),
			)
			continue
		}

		// 赋值并更新
		dbResult.Status = result.Status
		dbResult.Stdout = result.Stdout
		dbResult.Stderr = result.Stderr

		err = dbResult.UpdateOne()
		if err != nil {
			s.SC.Logger.Error("收到结果上报的请求：更新结果 错误",
				zap.Error(err),
				zap.String("ip", in.GetIp()),
				zap.String("hostname", in.GetHostname()),
				zap.Any("任务id", result.Id),
			)
			continue
		}

		// 记录回执，告知 Agent 成功接收
		resp.ReceivedTaskIds = append(resp.ReceivedTaskIds, result.Id)

		// 执行原有的单机错误熔断策略
		_ = dbResult.JudgeByOnErrorStrategy()

		// 🚀 终极修复：每次更新完单台机器状态后，检查整个主任务是否已经全部完工
		dbJobTask, _ := models.GetJobTaskById(int(result.Id))
		if dbJobTask != nil && dbJobTask.Status == common.JOB_STATUS_RUNNING {
			err = dbJobTask.CheckAndComplete()
			if err != nil {
				s.SC.Logger.Error("更新主任务完工状态失败", zap.Error(err), zap.Int32("taskId", result.Id))
			}
		}
	}

	// 取到任务 下发
	finalTasks := []*pbms.TaskAssignOne{}
	tasks := s.taskCache.GetTaskByIp(in.GetIp())

	// 遍历task转化为 proto
	for _, task := range tasks {
		// 缓存最多会晚一轮，下发前按最新状态再确认一次，避免终止后机器才开始执行
		action, ok := s.assignAction(task.ID, in.GetIp())
		if !ok {
			continue
		}

		pt := &pbms.TaskAssignOne{
			Id:                 int32(task.ID),
			ExecTimeoutSeconds: int32(task.ExecTimeoutSeconds),
			ScriptContext:      task.ScriptContent,
			Account:            task.Account,
			Args:               task.Args,
			Action:             action,
			Lang:               execLang(task.Lang),
		}
		finalTasks = append(finalTasks, pt)
		if action == common.AGENT_TASK_ACTION_KILL {
			continue
		}

		// 新建结果表 status设置为running 目的是下次cache中就没有这个任务了
		dbJobResult := &models.JobResult{
			JobId:    task.ID,
			Status:   common.JOB_STATUS_RUNNING,
			HostIP:   in.GetIp(),
			HostName: in.GetHostname(),
		}
		err = dbJobResult.GetOrCreate()
		if err != nil {
			s.SC.Logger.Error("grpc收到agent上报数据，下发新任务，初始化创建任务结果表错误",
				zap.String("ip", in.GetIp()),
				zap.String("hostname", in.GetHostname()),
				zap.Any("任务id", task.ID),
				zap.Error(err),
			)
		}
	}

	resp.Tasks = finalTasks
	return
}

// assignAction 决定给这台机器下发什么动作，ok 为 false 表示不需要下发
func (s *JobExecServer) assignAction(taskID uint, ip string) (action string, ok bool) {
	task, err := models.GetJobTaskById(int(taskID))
	if err != nil {
		s.SC.Logger.Error("下发任务前查询任务状态失败", zap.Error(err), zap.Any("任务id", taskID))
		return "", false
	}
	switch task.Status {
	case common.JOB_STATUS_RUNNING:
		return common.AGENT_TASK_ACTION_START, true
	case common.JOB_STATUS_KILLING:
		// 只终止正在执行的机器。没有执行过的机器不发，旧版 Agent 会把它当成新任务
		result, err := models.GetJobResultByJobIdAndHostIp(int(taskID), ip)
		if err == nil && result.Status == common.AGENT_TASK_STATUS_RUNNING {
			return common.AGENT_TASK_ACTION_KILL, true
		}
	}
	return "", false
}

// execLang 以前页面上选 ansible 会存成 yaml，Agent 不认识就当成 shell 执行
func execLang(lang string) string {
	if lang == "yaml" {
		return common.AGENT_TASK_EXEC_ANSIBLE
	}
	return lang
}
