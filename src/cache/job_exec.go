package cache

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"context"
	"encoding/json"
	"sort"
	"sync"
	"time"

	"go.uber.org/zap"
	"k8s.io/apimachinery/pkg/util/wait"
)

type TaskCache struct {
	sync.RWMutex
	M           map[string][]*models.JobTask
	Sc          *config.ServerConfig
	UnderUpdate bool // 在全量更新中的标志位
}

func (tc *TaskCache) ReNewCache() {
	tc.SyncCache(context.TODO())

}

func NewTaskCache(sc *config.ServerConfig) *TaskCache {
	tc := &TaskCache{
		RWMutex: sync.RWMutex{},
		M:       make(map[string][]*models.JobTask),
		Sc:      sc,
	}
	return tc
}

func (tc *TaskCache) TaskCacheManager(ctx context.Context) error {
	go wait.UntilWithContext(ctx, tc.SyncCache, time.Duration(tc.Sc.JobExec.RunIntervalSeconds)*time.Second)
	<-ctx.Done()
	tc.Sc.Logger.Info("SyncCache 收到其他任务退出信号")
	return nil
}

func (tc *TaskCache) SyncCache(ctx context.Context) {
	nowTime := time.Now()
	tasks, err := models.GetJobTaskUnDone([]string{common.JOB_STATUS_RUNNING, common.JOB_STATUS_KILLING})
	if err != nil {
		tc.Sc.Logger.Error("[任务执行模块]扫描数据库中待处理的任务失败", zap.Error(err))
		return
	}

	resM := make(map[string][]*models.JobTask)
	for _, task := range tasks {
		results, err := models.GetJobResultByJobId(int(task.ID))
		if err != nil {
			tc.Sc.Logger.Error("[任务执行模块]查找这个任务已经下发的IP列表错误",
				zap.Error(err),
				zap.Any("任务id", task.ID),
				zap.Any("任务名称", task.Title),
			)
			continue
		}

		var ips []string
		if task.Status == common.JOB_STATUS_KILLING {
			ips = killTargets(task, results, nowTime)
			if len(ips) == 0 {
				task.Status = common.JOB_STATUS_KILLED
				if err := task.UpdateOne(); err != nil {
					tc.Sc.Logger.Error("[任务执行模块]更新任务为已终止失败", zap.Error(err), zap.Any("任务id", task.ID))
				}
			}
		} else if ips, err = startTargets(task, results); err != nil {
			tc.Sc.Logger.Error("[任务执行模块]json解析这个任务ip列表错误",
				zap.Error(err),
				zap.Any("任务id", task.ID),
				zap.Any("任务名称", task.Title),
			)
			continue
		}
		for _, ip := range ips {
			resM[ip] = append(resM[ip], task)
		}
	}

	for ip, tasks := range resM {
		taskIds := []uint{}
		for _, task := range tasks {
			task := task
			taskIds = append(taskIds, task.ID)
		}
		tc.Sc.Logger.Info("[任务执行模块]打印这个resM",
			zap.Any("总数量", len(tasks)),
			zap.Any("这个ip的任务数量", len(tasks)),
			zap.Any("ip", ip),
			zap.Any("任务", taskIds),
		)
	}

	tc.Lock()
	tc.M = resM
	tc.Unlock()
	tc.Sc.Logger.Info("[任务执行模块]扫描数据库中待处理的任务结果",
		zap.Any("数量", len(tasks)),
		zap.Duration("耗时", time.Since(nowTime)),
	)

}

// killWaitLimit 终止任务时，最多等待机器响应的时间
const killWaitLimit = 10 * time.Minute

// killTargets 需要发送终止指令的机器：只包含正在执行的，还没开始的不再下发。
// 返回空表示已经全部停止，或者剩下的机器一直没有响应
func killTargets(task *models.JobTask, results []*models.JobResult, now time.Time) (ips []string) {
	if now.Sub(task.UpdatedAt) > killWaitLimit {
		return nil
	}
	for _, r := range results {
		if r.Status == common.AGENT_TASK_STATUS_RUNNING {
			ips = append(ips, r.HostIP)
		}
	}
	return ips
}

// startTargets 本轮需要下发任务的机器：还没有下发过的，每轮最多 BatchSize 台
func startTargets(task *models.JobTask, results []*models.JobResult) (ips []string, err error) {
	var all []string
	if err = json.Unmarshal([]byte(task.HostsRaw), &all); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(all))
	for _, r := range results {
		seen[r.HostIP] = true
	}
	for _, ip := range all {
		if !seen[ip] {
			seen[ip] = true
			ips = append(ips, ip)
		}
	}
	sort.Strings(ips)
	if task.BatchSize > 0 && len(ips) > task.BatchSize {
		ips = ips[:task.BatchSize]
	}
	return ips, nil
}

func (tc *TaskCache) GetTaskByIp(ip string) []*models.JobTask {
	tc.RLock()
	defer tc.RUnlock()
	return tc.M[ip]
}
