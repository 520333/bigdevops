package models

import (
	"sync/atomic"
	"time"

	"gorm.io/gorm/clause"
)

// JenkinsBuildRecord 构建记录，由定时任务从 Jenkins 同步，供工作台统计使用
type JenkinsBuildRecord struct {
	ID          uint       `json:"id" gorm:"primarykey"`
	JobID       uint       `json:"jobId" gorm:"uniqueIndex:uk_job_build;not null;comment:关联 jenkins_job 的 ID"`
	BuildNumber int64      `json:"buildNumber" gorm:"uniqueIndex:uk_job_build;not null;comment:构建号"`
	Result      string     `json:"result" gorm:"type:varchar(32);not null;comment:构建结果，构建中为 BUILDING"`
	StartTime   time.Time  `json:"startTime" gorm:"type:datetime;index;not null;comment:构建开始时间"`
	Duration    int64      `json:"duration" gorm:"comment:耗时(毫秒)"`
	CommitAt    *time.Time `json:"commitAt" gorm:"type:datetime;comment:本次构建包含的最早一次提交的时间"`
}

func (JenkinsBuildRecord) TableName() string {
	return "jenkins_build_record"
}

const JenkinsStatusBuilding = "BUILDING"

// SaveJenkinsBuildRecords 批量写入构建记录，已存在的更新结果和耗时
func SaveJenkinsBuildRecords(records []*JenkinsBuildRecord) error {
	if len(records) == 0 {
		return nil
	}
	return Db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "job_id"}, {Name: "build_number"}},
		DoUpdates: clause.AssignmentColumns([]string{"result", "start_time", "duration", "commit_at"}),
	}).CreateInBatches(records, 200).Error
}

// 最近一次从 Jenkins 成功同步构建记录的时间（毫秒时间戳），0 表示启动后还没有同步成功过
var jenkinsBuildSyncedAt atomic.Int64

func SetJenkinsBuildSyncedAt(t time.Time) { jenkinsBuildSyncedAt.Store(t.UnixMilli()) }
func GetJenkinsBuildSyncedAt() int64      { return jenkinsBuildSyncedAt.Load() }
