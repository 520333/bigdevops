package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"encoding/json"
	"net/url"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestDashboard(t *testing.T) {
	sc := &config.ServerConfig{SuperRoleName: "super", JWTC: testJWT()}
	setupLoginTest(t, sc)
	db := models.Db
	if err := db.AutoMigrate(&models.WorkOrderInstance{}, &models.ResourceEcs{}, &models.K8sCluster{}, &models.MonitorAlertManagerEvent{},
		&models.JenkinsJob{}, &models.JenkinsBuildRecord{}, &models.JenkinsJobPermission{}); err != nil {
		t.Fatal(err)
	}
	create := func(v interface{}) {
		t.Helper()
		if err := db.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	super, dev := addRole(t, "super"), addRole(t, "dev")
	addUser(t, &models.SystemUser{Username: "root", RealName: "管理员", Password: "x", Roles: []*models.SystemRole{super}})
	alice := addUser(t, &models.SystemUser{Username: "alice", RealName: "爱丽丝", Password: "x", Roles: []*models.SystemRole{dev}})
	addUser(t, &models.SystemUser{Username: "nobody", Password: "x"})
	create(&models.JenkinsJobPermission{RoleID: dev.ID, ProjectName: "shop", DeployEnv: "*"})

	shop := &models.JenkinsJob{InstanceID: 1, ProjectName: "shop", Name: "api", Status: "FAILURE", Count: 9}
	pay := &models.JenkinsJob{InstanceID: 1, ProjectName: "pay", Name: "core", Status: "SUCCESS"}
	idle := &models.JenkinsJob{InstanceID: 1, ProjectName: "pay", Name: "idle", Status: "NOT_BUILT"}
	create(shop)
	create(pay)
	create(idle)
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	record := func(job *models.JenkinsJob, n int64, result string, at time.Time) {
		create(&models.JenkinsBuildRecord{JobID: job.ID, BuildNumber: n, Result: result, StartTime: at})
	}
	record(shop, 9, "FAILURE", midnight)                   // 今天零点整，算今天
	record(shop, 8, "SUCCESS", midnight.Add(-time.Second)) // 昨天最后一秒
	record(shop, 7, "ABORTED", midnight.Add(-time.Hour))
	record(pay, 1, "SUCCESS", midnight.AddDate(0, 0, -20))
	record(pay, 2, "BUILDING", midnight)

	order := func(status, node string, user uint) {
		create(&models.WorkOrderInstance{Title: status, Status: status, CurrentFlowNode: node, UserID: user})
	}
	for i := 0; i < 7; i++ {
		order(common.WORKORDER_INSTANCE_PENDINGAPPROVAL, "组@dev", 1)
	}
	order(common.WORKORDER_INSTANCE_PENDING_ACTION, "用户@alice", 1)
	order(common.WORKORDER_INSTANCE_PENDING_ACTION, "用户@other", alice.ID)
	order(common.WORKORDER_INSTANCE_FINISHED, "", alice.ID)
	for i, s := range []string{"firing", "upgraded", "renling", "silenced", "resolved"} {
		create(&models.MonitorAlertManagerEvent{AlertName: s, FingerPrint: string(rune('a' + i)), Status: s})
	}

	get := func(user, query string, out interface{}) apiResp {
		t.Helper()
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(common.GIN_CTX_CONFIG_CONFIG, sc)
			c.Set(common.GIN_CTX_JWT_USER_NAME, user)
		})
		r.GET("/d", getDashboardOverviewData)
		resp := call(t, r, "GET", query, nil, nil)
		if out != nil {
			if resp.status != 200 {
				t.Fatalf("%s 失败: %s", query, resp.Message)
			}
			if err := json.Unmarshal(resp.Result, out); err != nil {
				t.Fatal(err)
			}
		}
		return resp
	}

	var a DashboardOverviewResp
	get("alice", "/d", &a)
	if a.IsAdmin || a.Admin != nil {
		t.Fatal("普通用户不能看到全局数据")
	}
	if a.Approval.Total != 7 || len(a.Approval.Items) != 5 || a.Approval.Items[0].ID < a.Approval.Items[1].ID || a.Approval.Items[0].Creator != "管理员" {
		t.Fatalf("待审批应返回真实总数和最新 5 条: %+v", a.Approval)
	}
	if a.Action.Total != 1 || a.Mine.Total != 2 || a.MineActive != 1 {
		t.Fatalf("工单统计不对: %+v %+v %d", a.Action, a.Mine, a.MineActive)
	}
	if len(a.ServiceStatus) != 1 || a.ServiceStatus["FAILURE"] != 1 || len(a.RecentBuilds) != 3 {
		t.Fatalf("只能看到有权限的服务: %+v %+v", a.ServiceStatus, a.RecentBuilds)
	}
	today, yesterday := a.Trend[6], a.Trend[5]
	if len(a.Trend) != 7 || today.Failure != 1 || today.Success != 0 || yesterday.Success != 1 || yesterday.Other != 1 {
		t.Fatalf("趋势应按本地日期统计: %+v", a.Trend)
	}

	var root DashboardOverviewResp
	get("root", "/d?days=30", &root)
	if !root.IsAdmin || root.Admin.AlertActive != 3 || root.Admin.AlertUnclaimed != 2 || len(root.Trend) != 30 || root.Trend[9].Success != 1 || root.ServiceStatus["NOT_BUILT"] != 1 {
		t.Fatalf("管理员数据不对: %+v %+v", root.Admin, root)
	}
	var none DashboardOverviewResp
	get("nobody", "/d", &none)
	if len(none.RecentBuilds) != 0 || len(none.ServiceStatus) != 0 {
		t.Fatal("没有授权的用户不能看到构建数据")
	}

	var items []DashboardBuildItem
	get("alice", "/d?view=builds&date="+today.Date, &items)
	if len(items) != 1 || items[0].BuildNumber != 9 || items[0].Name != "api" {
		t.Fatalf("按日期查看构建不对: %+v", items)
	}
	get("alice", "/d?view=services&result=SUCCESS", &items)
	if len(items) != 0 {
		t.Fatalf("不能看到无权限的服务: %+v", items)
	}
	get("root", "/d?view=services&result=NOT_BUILT", &items)
	if len(items) != 1 || items[0].Name != "idle" {
		t.Fatalf("未构建的服务不对: %+v", items)
	}
	if got := get("alice", "/d?view=builds&date=bad", nil); got.status != 400 {
		t.Fatalf("日期错误应提示: %+v", got)
	}

	for query, want := range map[string]int64{"": 5, "status=active": 3, "status=resolved": 1, "alertName=fir": 1} {
		v, _ := url.ParseQuery(query)
		_, total, err := models.GetMonitorAlertManagerEventPage(v.Get("alertName"), v.Get("status"), 10, 0)
		if err != nil || total != want {
			t.Fatalf("告警筛选 %q 得到 %d，应为 %d (%v)", query, total, want, err)
		}
	}

	if err := db.Exec("DROP TABLE jenkins_build_record").Error; err != nil {
		t.Fatal(err)
	}
	if got := get("alice", "/d", nil); got.status != 400 {
		t.Fatalf("查询失败时应报错，不能显示成 0: %+v", got)
	}
}
