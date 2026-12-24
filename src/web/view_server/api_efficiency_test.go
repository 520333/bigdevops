package view_server

import (
	"bigdevops/src/config"
	"bigdevops/src/models"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestEfficiency(t *testing.T) {
	setupLoginTest(t, &config.ServerConfig{JWTC: testJWT()})
	db := models.Db
	if err := db.AutoMigrate(&models.JenkinsJob{}, &models.JenkinsBuildRecord{}); err != nil {
		t.Fatal(err)
	}
	api := &models.JenkinsJob{InstanceID: 1, ProjectName: "shop", Name: "api", DeployEnv: "prod"}
	web := &models.JenkinsJob{InstanceID: 1, ProjectName: "pay", Name: "web", DeployEnv: "prod"}
	dev := &models.JenkinsJob{InstanceID: 1, ProjectName: "shop", Name: "dev", DeployEnv: "dev"}
	for _, j := range []*models.JenkinsJob{api, web, dev} {
		if err := db.Create(j).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 3, 20, 15, 0, 0, 0, time.Local)
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	n := int64(0)
	record := func(job *models.JenkinsJob, result string, start time.Time, commit *time.Time) {
		n++
		if err := db.Create(&models.JenkinsBuildRecord{JobID: job.ID, BuildNumber: n, Result: result, StartTime: start,
			Duration: time.Hour.Milliseconds(), CommitAt: commit}).Error; err != nil {
			t.Fatal(err)
		}
	}
	at := func(h int) *time.Time { v := ago(h); return &v }

	record(api, "SUCCESS", ago(24*20), nil) // 上个周期开始之前，说明上个周期数据完整
	record(api, "SUCCESS", ago(24*10), at(24*10+3))
	record(api, "FAILURE", ago(30), at(40)) // 失败，提交未上线
	record(api, "ABORTED", ago(28), nil)
	record(api, "FAILURE", ago(26), nil)
	record(api, "SUCCESS", ago(20), at(22)) // 恢复：29 小时前失败结束，19 小时前成功结束，共 10 小时；前置：40-19=21 小时
	record(web, "SUCCESS", ago(2), at(4))   // 前置 3 小时
	record(web, "BUILDING", ago(1), nil)
	record(dev, "FAILURE", ago(5), nil)

	jobs := func() *gorm.DB { return db.Model(&models.JenkinsJob{}) }
	get := func(days int, env, project string) *EfficiencyResp {
		t.Helper()
		r, err := efficiencyOverview(jobs, days, env, project, now)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	eq := func(name string, got *float64, want float64) {
		t.Helper()
		if got == nil || *got < want-0.01 || *got > want+0.01 {
			t.Fatalf("%s 应为 %v，得到 %v", name, want, got)
		}
	}

	r := get(7, efficiencyAutoEnv, "")
	if r.Env != "prod" || len(r.Envs) != 2 || len(r.Projects) != 2 {
		t.Fatalf("默认应看生产环境: %+v", r)
	}
	if c := r.Current; c.Success != 2 || c.Failure != 2 || c.Other != 1 {
		t.Fatalf("次数不对: %+v", c)
	}
	eq("失败率", r.Current.FailureRate, 50)
	eq("前置时间", r.Current.LeadTime, 12*60)
	eq("恢复时间", r.Current.RecoverTime, 10*60)
	if r.Previous == nil || r.Previous.Success != 1 {
		t.Fatalf("上个周期不对: %+v", r.Previous)
	}
	eq("上期前置时间", r.Previous.LeadTime, 4*60)
	if len(r.Trend) != 7 || r.Trend[6].Success != 1 || r.Trend[5].Success != 1 || r.Trend[0].FailureRate != nil {
		t.Fatalf("趋势不对: %+v", r.Trend)
	}
	if len(r.ByProj) != 2 || len(r.Services) != 2 || r.Services[0].LastResult != "SUCCESS" {
		t.Fatalf("分组不对: %+v %+v", r.ByProj, r.Services)
	}

	if r := get(7, "prod", "pay"); r.Current.Success != 1 || r.Previous != nil || r.Current.RecoverTime != nil {
		t.Fatalf("按项目筛选不对，没有更早的数据时不应和上期比较: %+v", r)
	}
	if r := get(7, "", ""); r.Current.Failure != 3 {
		t.Fatalf("全部环境不对: %+v", r.Current)
	}
	if r := get(84, "prod", ""); len(r.Trend) != 12 || r.Step != 7 || r.Current.Success != 4 {
		t.Fatalf("按周统计不对: %d %+v", len(r.Trend), r.Current)
	}
	if r := get(7, "none", ""); r.Current.Success != 0 || len(r.Services) != 0 || len(r.Trend) != 7 {
		t.Fatalf("没有服务时应返回空数据: %+v", r)
	}
}
