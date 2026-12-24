package cron

import (
	"bigdevops/src/models"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bndr/gojenkins"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestSyncJenkinsBuilds(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:jenkinsbuild?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&models.JenkinsJob{}, &models.JenkinsBuildRecord{}); err != nil {
		t.Fatal(err)
	}
	models.Db = db

	now := time.Now().Truncate(time.Second)
	justNow := now
	api := &models.JenkinsJob{InstanceID: 1, ProjectName: "shop/web", Name: "api", Status: "NOT_BUILT", DeployEnv: "prod"}
	queued := &models.JenkinsJob{InstanceID: 1, Name: "queued", Status: "BUILDING", Count: 3, LastBuildTime: &justNow}
	other := &models.JenkinsJob{InstanceID: 2, ProjectName: "shop/web", Name: "api", Status: "NOT_BUILT"}
	for _, j := range []*models.JenkinsJob{api, queued, other} {
		if err := db.Create(j).Error; err != nil {
			t.Fatal(err)
		}
	}

	build := func(n int64, result string, ago time.Duration) map[string]interface{} {
		return map[string]interface{}{"number": n, "result": result, "building": result == "", "duration": 1500, "timestamp": now.Add(-ago).UnixMilli()}
	}
	builds := []interface{}{build(12, "", time.Minute), build(11, "FAILURE", 48*time.Hour), build(10, "SUCCESS", 100*24*time.Hour)}
	builds[1].(map[string]interface{})["changeSets"] = []interface{}{map[string]interface{}{"items": []interface{}{
		map[string]interface{}{"timestamp": now.Add(-50 * time.Hour).UnixMilli()}, map[string]interface{}{"timestamp": now.Add(-60 * time.Hour).UnixMilli()}}}}
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/json" || r.URL.Query().Get("tree") == "" {
			t.Errorf("请求地址不对: %s", r.URL)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"jobs": []interface{}{
			map[string]interface{}{"name": "shop", "jobs": []interface{}{
				map[string]interface{}{"name": "web", "jobs": []interface{}{map[string]interface{}{"name": "api", "builds": builds}}}}},
			map[string]interface{}{"name": "queued", "builds": []interface{}{build(3, "SUCCESS", time.Hour)}},
			map[string]interface{}{"name": "unknown", "builds": []interface{}{build(1, "SUCCESS", time.Hour)}},
		}})
	}))
	defer srv.Close()
	client := gojenkins.CreateJenkins(nil, srv.URL, "u", "t")
	run := func() error { return syncJenkinsBuilds(context.Background(), 1, client, 20) }
	job := func(id uint) (j models.JenkinsJob) { db.First(&j, id); return }
	records := func() (list []models.JenkinsBuildRecord) { db.Order("job_id, build_number").Find(&list); return }

	if err := run(); err != nil {
		t.Fatal(err)
	}
	if got := records(); len(got) != 3 || got[0].BuildNumber != 11 || got[0].Result != "FAILURE" || got[1].Result != "BUILDING" || got[2].JobID != queued.ID {
		t.Fatalf("应写入 3 条，忽略 90 天前和未纳管的: %+v", got)
	}
	if at := records()[0].CommitAt; at == nil || !at.Equal(now.Add(-60*time.Hour)) || records()[1].CommitAt != nil {
		t.Fatalf("应保存最早一次提交的时间: %v", at)
	}
	if j := job(api.ID); j.Status != "BUILDING" || j.Count != 12 || j.DeployEnv != "prod" {
		t.Fatalf("服务状态应更新且不改配置: %+v", j)
	}
	if j := job(queued.ID); j.Status != "BUILDING" {
		t.Fatalf("排队中的任务不能被上一次的结果覆盖: %s", j.Status)
	}
	if j := job(other.ID); j.Status != "NOT_BUILT" {
		t.Fatalf("不能影响其他实例的同名服务: %s", j.Status)
	}

	builds[0] = build(12, "SUCCESS", time.Minute)
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if got := records(); len(got) != 3 || got[1].Result != "SUCCESS" {
		t.Fatalf("构建结束后应更新原记录: %+v", got)
	}
	if j := job(api.ID); j.Status != "SUCCESS" {
		t.Fatalf("服务状态应变为成功: %s", j.Status)
	}

	status = http.StatusInternalServerError
	if run() == nil {
		t.Fatal("Jenkins 返回错误时应报错")
	}
}
