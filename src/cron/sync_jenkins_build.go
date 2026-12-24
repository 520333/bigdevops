package cron

import (
	"bigdevops/src/cache"
	"bigdevops/src/models"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bndr/gojenkins"
	"go.uber.org/zap"
	"k8s.io/apimachinery/pkg/util/wait"
)

const (
	jenkinsBuildSyncInterval = 5 * time.Minute
	jenkinsBuildSyncTimeout  = 2 * time.Minute
	jenkinsBuildFirstLimit   = 100 // 启动后首次同步，每个任务补录的构建数
	jenkinsBuildLimit        = 20
	jenkinsBuildBackfill     = 90 * 24 * time.Hour
	jenkinsBuildRetention    = 180 * 24 * time.Hour
)

type jenkinsChangeSet struct {
	Items []struct {
		Timestamp int64 `json:"timestamp"`
	} `json:"items"`
}

type jenkinsBuildNode struct {
	Number     int64              `json:"number"`
	Result     string             `json:"result"`
	Timestamp  int64              `json:"timestamp"`
	Duration   float64            `json:"duration"`
	Building   bool               `json:"building"`
	ChangeSet  jenkinsChangeSet   `json:"changeSet"`  // 自由风格任务
	ChangeSets []jenkinsChangeSet `json:"changeSets"` // 流水线任务
}

// firstCommitAt 本次构建包含的最早一次提交的时间，没有新提交时为 nil
func (b *jenkinsBuildNode) firstCommitAt() *time.Time {
	var first int64
	for _, cs := range append(b.ChangeSets, b.ChangeSet) {
		for _, item := range cs.Items {
			if item.Timestamp > 0 && (first == 0 || item.Timestamp < first) {
				first = item.Timestamp
			}
		}
	}
	if first == 0 {
		return nil
	}
	t := time.UnixMilli(first)
	return &t
}

// jenkinsJobNode 文件夹和任务共用的结构，文件夹带有下级 jobs
type jenkinsJobNode struct {
	Name   string             `json:"name"`
	Builds []jenkinsBuildNode `json:"builds"`
	Jobs   []jenkinsJobNode   `json:"jobs"`
}

// SyncJenkinsBuildManager 定时把 Jenkins 的构建记录同步到数据库
func (cm *CronManager) SyncJenkinsBuildManager(ctx context.Context, jc *cache.JenkinsCache) error {
	lastSynced := make(map[uint]time.Time)
	// 每分钟检查一次：实例恢复连接后能尽快补录，正常情况下每个实例 5 分钟才同步一次
	wait.UntilWithContext(ctx, func(ctx context.Context) { cm.runSyncJenkinsBuilds(ctx, jc, lastSynced) }, time.Minute)
	cm.Sc.Logger.Info("SyncJenkinsBuildManager收到其他任务退出信号")
	return nil
}

func (cm *CronManager) runSyncJenkinsBuilds(ctx context.Context, jc *cache.JenkinsCache, lastSynced map[uint]time.Time) {
	instances, err := models.GetJenkinsInstanceAll()
	if err != nil {
		cm.Sc.Logger.Error("同步构建记录时查询 Jenkins 实例失败", zap.Error(err))
		return
	}
	for _, inst := range instances {
		client := jc.GetJenkinsClientById(inst.ID)
		last, synced := lastSynced[inst.ID]
		if client == nil || time.Since(last) < jenkinsBuildSyncInterval {
			continue
		}
		limit := jenkinsBuildLimit
		if !synced {
			limit = jenkinsBuildFirstLimit
		}
		syncCtx, cancel := context.WithTimeout(ctx, jenkinsBuildSyncTimeout)
		err := syncJenkinsBuilds(syncCtx, inst.ID, client, limit)
		cancel()
		if err != nil {
			cm.Sc.Logger.Error("同步 Jenkins 构建记录失败", zap.Uint("instanceId", inst.ID), zap.Error(err))
			continue
		}
		lastSynced[inst.ID] = time.Now()
		models.SetJenkinsBuildSyncedAt(time.Now())
	}
	if err := models.Db.Where("start_time < ?", time.Now().Add(-jenkinsBuildRetention)).
		Delete(&models.JenkinsBuildRecord{}).Error; err != nil {
		cm.Sc.Logger.Error("清理过期构建记录失败", zap.Error(err))
	}
}

func syncJenkinsBuilds(ctx context.Context, instanceId uint, client *gojenkins.Jenkins, limit int) error {
	var jobs []*models.JenkinsJob
	if err := models.Db.Where("instance_id = ?", instanceId).Find(&jobs).Error; err != nil {
		return err
	}
	if len(jobs) == 0 {
		return nil
	}

	// 一次请求取回所有任务的近期构建，最多支持 5 层文件夹
	fields := fmt.Sprintf("name,builds[number,result,timestamp,duration,building,changeSet[items[timestamp]],changeSets[items[timestamp]]]{0,%d}", limit)
	tree := "jobs[" + fields + "]"
	for i := 0; i < 5; i++ {
		tree = "jobs[" + fields + "," + tree + "]"
	}
	var root jenkinsJobNode
	resp, err := client.Requester.GetJSON(ctx, "/", &root, map[string]string{"tree": tree})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Jenkins 返回状态码 %d", resp.StatusCode)
	}
	buildsByPath := make(map[string][]jenkinsBuildNode)
	collectJenkinsBuilds(root.Jobs, "", buildsByPath)

	since := time.Now().Add(-jenkinsBuildBackfill)
	// 首次同步时全部重写一遍，补齐旧版本没有保存的字段
	var finished map[[2]int64]bool
	if limit < jenkinsBuildFirstLimit {
		if finished, err = finishedBuilds(instanceId, since); err != nil {
			return err
		}
	}
	var records []*models.JenkinsBuildRecord
	for _, job := range jobs {
		builds := buildsByPath[strings.Trim(job.ProjectName+"/"+job.Name, "/")]
		for i, b := range builds {
			result := b.Result
			if b.Building {
				result = models.JenkinsStatusBuilding
			}
			if result == "" {
				continue
			}
			start := time.UnixMilli(b.Timestamp)
			if i == 0 { // Jenkins 按构建号倒序返回，第一条就是最新的
				if err := refreshJobStatus(job, b.Number, result, start); err != nil {
					return err
				}
			}
			if start.Before(since) || finished[[2]int64{int64(job.ID), b.Number}] {
				continue
			}
			records = append(records, &models.JenkinsBuildRecord{
				JobID: job.ID, BuildNumber: b.Number, Result: result, StartTime: start, Duration: int64(b.Duration),
				CommitAt: b.firstCommitAt(),
			})
		}
	}
	return models.SaveJenkinsBuildRecords(records)
}

func collectJenkinsBuilds(nodes []jenkinsJobNode, parent string, out map[string][]jenkinsBuildNode) {
	for _, n := range nodes {
		path := strings.Trim(parent+"/"+n.Name, "/")
		if len(n.Builds) > 0 {
			out[path] = n.Builds
		}
		collectJenkinsBuilds(n.Jobs, path, out)
	}
}

// finishedBuilds 已入库且已结束的构建，不需要重复写入
func finishedBuilds(instanceId uint, since time.Time) (map[[2]int64]bool, error) {
	var rows []models.JenkinsBuildRecord
	err := models.Db.Select("job_id", "build_number").
		Where("start_time >= ? AND result <> ?", since, models.JenkinsStatusBuilding).
		Where("job_id IN (?)", models.Db.Model(&models.JenkinsJob{}).Select("id").Where("instance_id = ?", instanceId)).
		Find(&rows).Error
	done := make(map[[2]int64]bool, len(rows))
	for _, r := range rows {
		done[[2]int64{int64(r.JobID), r.BuildNumber}] = true
	}
	return done, err
}

// refreshJobStatus 用最新一次构建更新服务的运行状态，不改动任何业务配置
func refreshJobStatus(job *models.JenkinsJob, number int64, result string, start time.Time) error {
	// 刚在平台触发、仍在 Jenkins 排队的任务，此时最新构建还是上一次的，不能用旧结果覆盖“构建中”
	queued := job.Status == models.JenkinsStatusBuilding && number <= job.Count &&
		job.LastBuildTime != nil && job.LastBuildTime.After(start.Add(2*time.Second)) &&
		time.Since(*job.LastBuildTime) < 30*time.Minute
	if queued || (job.Status == result && job.Count == number && job.LastBuildTime != nil) {
		return nil
	}
	return models.Db.Model(&models.JenkinsJob{}).Where("id = ?", job.ID).Updates(map[string]interface{}{
		"status": result, "count": number, "last_build_time": start,
	}).Error
}
