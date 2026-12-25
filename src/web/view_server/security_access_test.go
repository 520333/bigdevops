package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"bigdevops/src/web/middleware"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

func setupAccessTest(t *testing.T) (*gin.Engine, func(user, method, url, body string) (int, string)) {
	t.Helper()
	sc := &config.ServerConfig{SuperRoleName: "super"}
	setupLoginTest(t, sc)
	if err := models.Db.AutoMigrate(&models.WorkOrderInstance{}, &models.WorkOrderTemplate{}, &models.WorkOrderProcess{}, &models.WorkOrderFlowNode{},
		&models.WorkOrderFormDesign{}, &models.JenkinsJob{}, &models.JenkinsJobPermission{}); err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(common.GIN_CTX_CONFIG_CONFIG, sc)
		c.Set(common.GIN_CTX_JWT_USER_NAME, c.GetHeader("X-User"))
	})
	r.POST("/create", createWorkOrderInstance)
	r.POST("/approve/:id", approvalWorkOrderInstance)
	r.POST("/action/:id", actionWorkOrderInstance)
	r.POST("/comment/:id", commentWorkOrderInstance)
	r.POST("/update", updateWorkOrderInstance)
	r.DELETE("/delete/:id", deleteWorkOrderInstance)
	r.GET("/list", getWorkOrderInstanceList)
	r.POST("/trigger", triggerJenkinsBuild)
	r.POST("/stop", stopJenkinsBuild)
	return r, func(user, method, url, body string) (int, string) {
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("X-User", user)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
}

func roleUser(t *testing.T, name string, roles ...*models.SystemRole) *models.SystemUser {
	return addUser(t, &models.SystemUser{Username: name, RealName: name, Password: "x", Roles: roles})
}

func TestWorkOrderAccess(t *testing.T) {
	_, call := setupAccessTest(t)
	ops, super := addRole(t, "ops"), addRole(t, "super")
	roleUser(t, "alice")
	roleUser(t, "boss")
	roleUser(t, "olga", ops)
	roleUser(t, "root", super)
	process := &models.WorkOrderProcess{Name: "p", FlowNodes: []models.WorkOrderFlowNode{
		{Type: "起始节点", DefineUserOrGroup: "someone"}, {Type: "审批节点", DefineUserOrGroup: "boss"},
		{Type: "执行节点", DefineUserOrGroup: "组@ops"}, {Type: "结束节点"}}}
	if err := models.Db.Create(process).Error; err != nil {
		t.Fatal(err)
	}
	tpl := &models.WorkOrderTemplate{Name: "t", ProcessID: process.ID}
	models.Db.Create(tpl)
	create := func() (o models.WorkOrderInstance) {
		if _, b := call("alice", "POST", "/create", fmt.Sprintf(`{"title":"a","templateId":%d,"formValues":"{}"}`, tpl.ID)); !strings.Contains(b, "创建成功") {
			t.Fatal(b)
		}
		models.Db.Last(&o)
		return
	}
	read := func(id uint) (o models.WorkOrderInstance) { models.Db.First(&o, id); return }

	o := create()
	if o.Status != common.WORKORDER_INSTANCE_PENDINGAPPROVAL || o.CurrentFlowNode != "boss" {
		t.Fatalf("起始节点应自动完成: %s %s", o.Status, o.CurrentFlowNode)
	}
	id := fmt.Sprint(o.ID)
	for _, u := range []string{"alice", "olga", "root"} {
		if _, b := call(u, "POST", "/approve/"+id+"?approvalAction=pass", ""); !strings.Contains(b, "不由你处理") {
			t.Errorf("%s 不是审批人却能审批: %s", u, b)
		}
	}
	// 不能绕过审批直接执行，也不能通过修改接口改状态
	call("olga", "POST", "/action/"+id, `{"isSuccess":true,"output":"x"}`)
	call("alice", "POST", "/update", fmt.Sprintf(`{"ID":%s,"id":%s,"title":"新标题","status":"finished","currentFlowNode":"alice"}`, id, id))
	if n := read(o.ID); n.Status != o.Status || n.CurrentFlowNode != "boss" || n.Title != "新标题" {
		t.Errorf("状态被绕过: %s %s %s", n.Status, n.CurrentFlowNode, n.Title)
	}
	stale := read(o.ID)
	if _, b := call("boss", "POST", "/approve/"+id+"?approvalAction=pass", ""); !strings.Contains(b, "成功") {
		t.Fatal(b)
	}
	boss, _ := models.GetUserByUsername("boss")
	if err := stale.HandleCurrentNode(boss, common.WORKORDER_INSTANCE_PENDINGAPPROVAL, false, "晚到的拒绝"); err != models.ErrWorkOrderChanged {
		t.Errorf("同时审批时后提交的应失败: %v", err)
	}
	if n := read(o.ID); n.Status != common.WORKORDER_INSTANCE_PENDING_ACTION || n.CurrentFlowNode != "组@ops" {
		t.Errorf("审批后: %s %s", n.Status, n.CurrentFlowNode)
	}
	if _, b := call("alice", "POST", "/update", fmt.Sprintf(`{"id":%s,"title":"审批后改"}`, id)); !strings.Contains(b, "不能再修改") {
		t.Errorf("审批后还能改内容: %s", b)
	}
	call("alice", "POST", "/comment/"+id, `{"comment":"hi"}`)
	call("olga", "POST", "/action/"+id, `{"isSuccess":true,"output":"ok"}`)
	if n := read(o.ID); n.Status != common.WORKORDER_INSTANCE_FINISHED || n.CurrentFlowNode != "" || !strings.Contains(n.Comments, "hi") {
		t.Errorf("执行后: %+v", n)
	}

	mine := create()
	if _, b := call("olga", "GET", "/list?queryModel=all", ""); strings.Contains(b, `"canDelete":true`) {
		t.Errorf("别人的工单不应显示删除: %s", b)
	}
	if code, _ := call("olga", "DELETE", fmt.Sprintf("/delete/%d", mine.ID), ""); code != 403 || read(mine.ID).ID == 0 {
		t.Errorf("别人能删除工单: %d", code)
	}
	call("alice", "DELETE", fmt.Sprintf("/delete/%d", mine.ID), "")
	call("root", "DELETE", "/delete/"+id, "")
	if read(mine.ID).ID != 0 || read(o.ID).ID != 0 {
		t.Error("提交人和超级管理员应能删除")
	}
}

func TestJenkinsJobAccess(t *testing.T) {
	_, call := setupAccessTest(t)
	dev, super := addRole(t, "dev"), addRole(t, "super")
	user, root := roleUser(t, "dan", dev), roleUser(t, "root", super)
	models.Db.Create(&models.JenkinsJobPermission{RoleID: dev.ID, ProjectName: "shop", DeployEnv: "test", AllowBuild: 1})
	models.Db.Create(&models.JenkinsJobPermission{RoleID: dev.ID, ProjectName: "pay", DeployEnv: "test", AllowBuild: 2})
	for _, j := range []models.JenkinsJob{{Name: "api", ProjectName: "shop", DeployEnv: "test"}, {Name: "core", ProjectName: "shop", DeployEnv: "prod"},
		{Name: "pay-api", ProjectName: "pay", DeployEnv: "test"}, {Name: "dup", ProjectName: "shop", DeployEnv: "test"}, {Name: "dup", ProjectName: "bank", DeployEnv: "test"}} {
		j.InstanceID = 1
		if err := models.Db.Create(&j).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, x := range []struct {
		job, folder string
		build, want bool
	}{{"api", "shop", true, true}, {"shop/api", "", true, true}, {"api", "", false, true}, {"core", "shop", false, false}, {"pay-api", "pay", false, true},
		{"pay-api", "pay", true, false}, {"pay-api", "shop", false, false}, {"dup", "", false, false}, {"dup", "shop", true, true}, {"none", "shop", false, false}} {
		if got, err := canAccessJenkinsJob(user, "super", 1, x.job, x.folder, x.build); got != x.want || err != nil {
			t.Errorf("%+v 得到 %v %v", x, got, err)
		}
	}
	if ok, _ := canAccessJenkinsJob(root, "super", 1, "core", "shop", true); !ok {
		t.Error("超级管理员应有权限")
	}
	if ok, _ := canAccessJenkinsJob(user, "super", 2, "api", "shop", false); ok {
		t.Error("其他实例的同名服务不应放行")
	}
	// 请求里冒充有权限的项目
	for _, u := range []string{"/trigger", "/stop"} {
		if code, b := call("dan", "POST", u, `{"instanceId":1,"jobName":"core","folder":"shop","projectName":"shop","deployEnv":"test"}`); code != 403 {
			t.Errorf("%s 越权: %d %s", u, code, b)
		}
	}
	if r := checkBaselineLogAccess(user, "super", 1, "api", "shop", "bin", "/etc/shadow"); r == "" {
		t.Error("不应能读服务以外的文件")
	}
	if r := checkBaselineLogAccess(user, "super", 1, "api", "shop", "bin", "/data/logs/api/api.log"); r != "" {
		t.Error(r)
	}
	// K8s 日志只能看服务自己的 Pod
	for _, x := range []struct {
		workload, app string
		want          bool
	}{{"api", "", true}, {"api-v2", "", true}, {"backend", "api", true}, {"core", "", false}, {"core", "api", false}, {"kube-api", "", false}, {"apigw", "", false}, {"api-front", "api", false}} {
		if x.workload == "api-front" {
			if err := models.Db.Create(&models.JenkinsJob{InstanceID: 1, Name: "api-front", ProjectName: "shop"}).Error; err != nil {
				t.Fatal(err)
			}
		}
		p := testPod(x.workload+"-7d9c5b6f4-abcde", "ReplicaSet", x.workload+"-7d9c5b6f4", "7d9c5b6f4", x.app, "Running")
		if r := checkServicePodAccess(user, "super", "api", "shop", &p); (r == "") != x.want {
			t.Errorf("Pod %+v 得到 %q", x, r)
		}
		if r := checkServicePodAccess(root, "super", "api", "shop", &p); r != "" {
			t.Errorf("超级管理员应能查看: %s", r)
		}
	}
}

func TestServiceLogPath(t *testing.T) {
	for p, want := range map[string]bool{"/data/logs/api/api.log": true, "/data/logs/api/app.log.1": true, "/opt/x/run.log": true, "/opt/x/err.log": true,
		"/data/logs/api/../../../etc/passwd.log": false, "/etc/shadow": false, "api/a.log": false, "/data/logs/other/a.log": false, "/home/api/.ssh/id_rsa": false} {
		if got := isServiceLogPath(p, "/opt/x/run.log", "api"); got != want {
			t.Errorf("%s 得到 %v", p, got)
		}
	}
}

func TestGroovyStringCannotInject(t *testing.T) {
	v := `\"));println("x");//$` + "\n中文"
	got := groovyString(v)
	enc := strings.TrimSuffix(strings.TrimPrefix(got, `new String("`), `".decodeBase64(), "UTF-8")`)
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || string(raw) != v {
		t.Errorf("%s %v", got, err)
	}
}

func TestOnlineSessionHidesToken(t *testing.T) {
	b, _ := json.Marshal(models.OnlineSession{Username: "a", Token: "secret-token"})
	if strings.Contains(string(b), "secret-token") {
		t.Error(string(b))
	}
}

func TestConfigDownloadToken(t *testing.T) {
	for _, x := range []struct {
		set, sent string
		code      int
		body      string
	}{{"", "", 200, "cfg"}, {"k", "k", 200, "cfg"}, {"k", "", 403, ""}, {"k", "bad", 403, ""}} {
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(common.GIN_CTX_CONFIG_CONFIG, &config.ServerConfig{Logger: zap.NewNop(), ConfigDownloadToken: x.set})
		})
		r.GET("/", middleware.ConfigDownloadToken(), func(c *gin.Context) { c.String(http.StatusOK, "cfg") })
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("X-Download-Token", x.sent)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != x.code || w.Body.String() != x.body {
			t.Errorf("%+v 得到 %d %q", x, w.Code, w.Body.String())
		}
	}
}
