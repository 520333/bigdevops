package view_server

import (
	"bigdevops/src/models"
	"sort"
	"time"

	"gorm.io/gorm"
)

// 效能度量：服务基线的一次构建视为一次部署，全部由 Jenkins 构建记录计算
//   - 部署次数：成功的构建数
//   - 失败率：失败 ÷（成功 + 失败），不含已中止和不稳定
//   - 前置时间：从最早一次未上线的提交，到部署成功
//   - 恢复时间：同一服务从部署失败，到下一次部署成功
//
// 两个时间都取中位数，避免个别极端值影响整体

const (
	efficiencyAutoEnv = "auto" // 有生产环境时看生产环境，否则看全部
	efficiencyProdEnv = "prod"
	// 向前多读一段记录，用来找到统计开始之前的失败和未上线的提交
	efficiencyLookback = 30
)

// EfficiencyMetrics 一段时间的指标，没有样本的项为 nil
type EfficiencyMetrics struct {
	Success     int      `json:"success"`
	Failure     int      `json:"failure"`
	Other       int      `json:"other"`
	FailureRate *float64 `json:"failureRate"` // 百分比
	LeadTime    *float64 `json:"leadTime"`    // 分钟
	RecoverTime *float64 `json:"recoverTime"` // 分钟

	leads    []float64
	recovers []float64
}

// EfficiencyPoint 趋势图上的一个点，按天或按周
type EfficiencyPoint struct {
	Date string `json:"date"`
	EfficiencyMetrics
}

// EfficiencyProject 单个项目的指标
type EfficiencyProject struct {
	Project string `json:"project"`
	EfficiencyMetrics
}

// EfficiencyService 单个服务的指标
type EfficiencyService struct {
	JobID       uint       `json:"jobId"`
	Name        string     `json:"name"`
	ProjectName string     `json:"projectName"`
	DeployEnv   string     `json:"deployEnv"`
	Duration    *float64   `json:"duration"` // 成功构建的耗时中位数，毫秒
	LastTime    *time.Time `json:"lastTime"`
	LastResult  string     `json:"lastResult"`
	EfficiencyMetrics

	durations []float64
}

// EfficiencyResp 效能度量，两个页面共用
type EfficiencyResp struct {
	Env      string               `json:"env"`
	Envs     []string             `json:"envs"`
	Projects []string             `json:"projects"`
	Days     int                  `json:"days"`
	Step     int                  `json:"step"` // 每个点包含的天数
	Current  *EfficiencyMetrics   `json:"current"`
	Previous *EfficiencyMetrics   `json:"previous"` // 上一个同样长的周期，数据不完整时为 nil
	Trend    []*EfficiencyPoint   `json:"trend"`
	ByProj   []*EfficiencyProject `json:"byProject"`
	Services []*EfficiencyService `json:"services"`
	SyncedAt int64                `json:"syncedAt"`
}

func (m *EfficiencyMetrics) add(result string, lead, recover *float64) {
	switch result {
	case "SUCCESS":
		m.Success++
	case "FAILURE":
		m.Failure++
	default:
		m.Other++
	}
	if lead != nil {
		m.leads = append(m.leads, *lead)
	}
	if recover != nil {
		m.recovers = append(m.recovers, *recover)
	}
}

func (m *EfficiencyMetrics) finish() {
	if judged := m.Success + m.Failure; judged > 0 {
		rate := float64(m.Failure) * 100 / float64(judged)
		m.FailureRate = &rate
	}
	m.LeadTime, m.RecoverTime = median(m.leads), median(m.recovers)
}

func median(list []float64) *float64 {
	n := len(list)
	if n == 0 {
		return nil
	}
	sort.Float64s(list)
	v := list[n/2]
	if n%2 == 0 {
		v = (v + list[n/2-1]) / 2
	}
	return &v
}

func efficiencyOverview(jobs func() *gorm.DB, days int, env, project string, now time.Time) (*EfficiencyResp, error) {
	step := 1
	switch days {
	case 7, 30:
	case 84:
		step = 7
	default:
		days = 30
	}
	resp := &EfficiencyResp{Days: days, Step: step, Current: &EfficiencyMetrics{}, SyncedAt: models.GetJenkinsBuildSyncedAt(),
		Envs: []string{}, Projects: []string{}, ByProj: []*EfficiencyProject{}, Services: []*EfficiencyService{}}

	var all []*models.JenkinsJob
	if err := jobs().Find(&all).Error; err != nil {
		return nil, err
	}
	resp.Envs = distinct(all, func(j *models.JenkinsJob) string { return j.DeployEnv })
	resp.Projects = distinct(all, func(j *models.JenkinsJob) string { return j.ProjectName })
	if env == efficiencyAutoEnv {
		env = ""
		for _, e := range resp.Envs {
			if e == efficiencyProdEnv {
				env = e
			}
		}
	}
	resp.Env = env

	services := make(map[uint]*EfficiencyService)
	ids := make([]uint, 0, len(all))
	for _, j := range all {
		if (env != "" && j.DeployEnv != env) || (project != "" && j.ProjectName != project) {
			continue
		}
		ids = append(ids, j.ID)
		services[j.ID] = &EfficiencyService{JobID: j.ID, Name: j.Name, ProjectName: j.ProjectName, DeployEnv: j.DeployEnv}
	}

	// 日期边界用 AddDate 计算，夏令时切换当天也正确
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	first := today.AddDate(0, 0, 1-days)
	previousFirst := first.AddDate(0, 0, -days)
	dayIndex := make(map[string]int, days)
	for i := 0; i < days; i++ {
		date := first.AddDate(0, 0, i).Format(time.DateOnly)
		dayIndex[date] = i / step
		if i%step == 0 {
			resp.Trend = append(resp.Trend, &EfficiencyPoint{Date: date})
		}
	}

	records, err := efficiencyRecords(ids, previousFirst.AddDate(0, 0, -efficiencyLookback))
	if err != nil {
		return nil, err
	}
	previous := &EfficiencyMetrics{}
	projects := make(map[string]*EfficiencyProject)
	hasOlder := false

	var jobID uint
	var failedAt, commitAt *time.Time
	for _, r := range records {
		if r.JobID != jobID {
			jobID, failedAt, commitAt = r.JobID, nil, nil
		}
		end := r.StartTime.Add(time.Duration(r.Duration) * time.Millisecond)
		// 失败的构建没有上线，它包含的提交要算到下一次成功的部署里
		if r.CommitAt != nil && (commitAt == nil || r.CommitAt.Before(*commitAt)) {
			commitAt = r.CommitAt
		}
		var lead, recovered *float64
		switch r.Result {
		case "SUCCESS":
			lead, recovered = minutesBetween(commitAt, end), minutesBetween(failedAt, end)
			failedAt, commitAt = nil, nil
		case "FAILURE":
			if failedAt == nil {
				failedAt = &end
			}
		}

		if r.StartTime.Before(previousFirst) {
			hasOlder = true
			continue
		}
		if r.StartTime.Before(first) {
			previous.add(r.Result, lead, recovered)
			continue
		}
		i, ok := dayIndex[r.StartTime.In(now.Location()).Format(time.DateOnly)]
		if !ok {
			continue
		}
		s := services[r.JobID]
		if projects[s.ProjectName] == nil {
			projects[s.ProjectName] = &EfficiencyProject{Project: s.ProjectName}
		}
		for _, m := range []*EfficiencyMetrics{resp.Current, &resp.Trend[i].EfficiencyMetrics,
			&projects[s.ProjectName].EfficiencyMetrics, &s.EfficiencyMetrics} {
			m.add(r.Result, lead, recovered)
		}
		if r.Result == "SUCCESS" {
			s.durations = append(s.durations, float64(r.Duration))
		}
		start := r.StartTime
		s.LastTime, s.LastResult = &start, r.Result
	}

	resp.Current.finish()
	// 上个周期开始之前就有记录，才能确定上个周期的数据是完整的
	if hasOlder {
		previous.finish()
		resp.Previous = previous
	}
	for _, p := range resp.Trend {
		p.finish()
	}
	for _, p := range projects {
		p.finish()
		resp.ByProj = append(resp.ByProj, p)
	}
	sort.Slice(resp.ByProj, func(i, j int) bool {
		a, b := resp.ByProj[i], resp.ByProj[j]
		if a.Success != b.Success {
			return a.Success > b.Success
		}
		return a.Project < b.Project
	})
	for _, s := range services {
		if s.LastTime == nil {
			continue
		}
		s.finish()
		s.Duration = median(s.durations)
		resp.Services = append(resp.Services, s)
	}
	sort.Slice(resp.Services, func(i, j int) bool {
		a, b := resp.Services[i], resp.Services[j]
		if a.Success != b.Success {
			return a.Success > b.Success
		}
		return a.JobID < b.JobID
	})
	return resp, nil
}

// efficiencyRecords 按服务、构建号排序的构建记录，不含正在构建的
func efficiencyRecords(ids []uint, since time.Time) ([]models.JenkinsBuildRecord, error) {
	var records []models.JenkinsBuildRecord
	if len(ids) == 0 {
		return records, nil
	}
	err := models.Db.Where("job_id IN ? AND start_time >= ? AND result <> ?", ids, since, models.JenkinsStatusBuilding).
		Order("job_id, build_number").Find(&records).Error
	return records, err
}

func minutesBetween(from *time.Time, to time.Time) *float64 {
	if from == nil || to.Before(*from) {
		return nil
	}
	m := to.Sub(*from).Minutes()
	return &m
}

func distinct(jobs []*models.JenkinsJob, key func(*models.JenkinsJob) string) []string {
	seen := map[string]bool{"": true}
	list := []string{}
	for _, j := range jobs {
		if k := key(j); !seen[k] {
			seen[k] = true
			list = append(list, k)
		}
	}
	sort.Strings(list)
	return list
}
