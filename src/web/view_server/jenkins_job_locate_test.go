package view_server

import (
	"bigdevops/src/cache"
	"bigdevops/src/common"
	"bigdevops/src/models"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/bndr/gojenkins"
	"github.com/gin-gonic/gin"
)

// fakeJenkins 只保存任务路径，够用来检查请求落在哪个任务上
type fakeJenkins struct {
	mu      sync.Mutex
	jobs    map[string]bool // 完整名称
	broken  bool            // 所有查询返回 500
	config  string          // 替换默认的任务配置
	script  func(script string) string
	deleted []string
	builds  []string
	scripts []string
}

var groovyBase64 = regexp.MustCompile(`new String\("([^"]*)"\.decodeBase64\(\), "UTF-8"\)`)

func (f *fakeJenkins) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.Trim(strings.TrimSuffix(strings.TrimSuffix(q.URL.Path, "/"), "/api/json"), "/")
	action, path := "", p
	for _, a := range []string{"createItem", "doDelete", "build", "buildWithParameters", "config.xml"} {
		if rest, ok := strings.CutSuffix(p, "/"+a); ok {
			action, path = a, rest
		}
	}
	name := strings.TrimPrefix(strings.ReplaceAll("/"+path, "/job/", "/"), "/")
	switch {
	case p == "scriptText":
		body, _ := io.ReadAll(q.Body)
		form, _ := url.ParseQuery(string(body))
		s := groovyBase64.ReplaceAllStringFunc(form.Get("script"), func(m string) string {
			raw, _ := base64.StdEncoding.DecodeString(groovyBase64.FindStringSubmatch(m)[1])
			return "'" + string(raw) + "'"
		})
		f.scripts = append(f.scripts, s)
		out := f.script(s)
		if out == "HANG" {
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write([]byte(out))
	case p == "pipeline-model-converter/validate":
		_, _ = w.Write([]byte("Jenkinsfile successfully validated."))
	case strings.HasPrefix(p, "crumbIssuer"), strings.HasPrefix(p, "queue/"):
		_, _ = w.Write([]byte("{}"))
	case action == "createItem":
		_, _ = w.Write(nil)
	case action == "doDelete":
		f.deleted = append(f.deleted, name)
		delete(f.jobs, name)
		_, _ = w.Write([]byte("<html>"))
	case action == "build" || action == "buildWithParameters":
		f.builds = append(f.builds, name)
		w.Header().Set("Location", "/queue/item/9/")
		w.WriteHeader(201)
	case f.broken:
		http.Error(w, "<html>", 500)
	case !f.jobs[name]:
		http.Error(w, "<html>", 404)
	case action == "config.xml" && f.config != "":
		_, _ = w.Write([]byte(f.config))
	case action == "config.xml":
		_, _ = w.Write([]byte("<flow-definition><definition class=\"x\"><script>old</script></definition></flow-definition>"))
	default:
		_, _ = fmt.Fprintf(w, `{"name":%q,"_class":"org.jenkinsci.plugins.workflow.job.WorkflowJob"}`, name)
	}
}

func setupFakeJenkins(t *testing.T) (*fakeJenkins, *gojenkins.Jenkins, func(user, method, url, body string) (int, string)) {
	r, call := setupAccessTest(t)
	if err := models.Db.AutoMigrate(&models.JenkinsInstance{}, &models.JenkinsUserToken{}); err != nil {
		t.Fatal(err)
	}
	f := &fakeJenkins{jobs: map[string]bool{}, script: func(string) string { return "" }}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	jc := cache.NewJenkinsCache(nil)
	jc.JenkinsClientMap[1] = gojenkins.CreateJenkins(nil, srv.URL, "admin", "x")
	inst := &models.JenkinsInstance{Name: "j", URL: srv.URL, Username: "admin", ApiToken: "x"}
	inst.ID = 1
	models.Db.Create(inst)
	mount := func(h gin.HandlerFunc) gin.HandlerFunc {
		return func(c *gin.Context) { c.Set(common.GIN_CTX_JENKINS_CACHE, jc); h(c) }
	}
	r.GET("/job/logs", mount(wsBaselineRealtimeLogs))
	r.POST("/job/create", mount(createJenkinsJob))
	r.POST("/job/update", mount(updateJenkinsJob))
	r.POST("/job/lock", mount(toggleJenkinsJobDeleteLock))
	r.DELETE("/job/delete", mount(deleteJenkinsJob))
	r.POST("/job/trigger", mount(triggerJenkinsBuild))
	roleUser(t, "admin", addRole(t, "super"))
	return f, jc.JenkinsClientMap[1], call
}

func addJob(t *testing.T, name, folder, env string) *models.JenkinsJob {
	t.Helper()
	j := &models.JenkinsJob{InstanceID: 1, Name: name, ProjectName: folder, DeployEnv: env, EnableDelete: 1, Status: "SUCCESS"}
	if err := models.Db.Create(j).Error; err != nil {
		t.Fatal(err)
	}
	return j
}

func loadJob(id uint) (j models.JenkinsJob) { models.Db.First(&j, id); return }

func TestJenkinsJobLookupIsExact(t *testing.T) {
	f, client, _ := setupFakeJenkins(t)
	f.jobs["bank/api"] = true
	ctx := t.Context()
	for _, folder := range []string{"shop", ""} {
		if j, err := getJenkinsJobHelper(ctx, client, "api", folder); !errors.Is(err, errJenkinsJobNotFound) {
			t.Errorf("目录 %q 不应找到别的任务: %v %v", folder, j, err)
		}
	}
	if j, err := getJenkinsJobHelper(ctx, client, "bank/api"); err != nil || j.Base != "/job/bank/job/api" {
		t.Errorf("%v %v", j, err)
	}
	f.broken = true
	if _, err := getJenkinsJobHelper(ctx, client, "api", "bank"); err == nil || errors.Is(err, errJenkinsJobNotFound) {
		t.Errorf("Jenkins 出错不能当成不存在: %v", err)
	}
}

func TestDeleteAndLockOnlyTouchOneProject(t *testing.T) {
	f, _, call := setupFakeJenkins(t)
	f.jobs["bank/api"] = true
	shop, bank := addJob(t, "api", "shop", "test"), addJob(t, "api", "bank", "prod")

	call("admin", "POST", "/job/lock", `{"instanceId":1,"jobName":"api","folder":"shop","enable":2}`)
	if loadJob(shop.ID).EnableDelete != 2 || loadJob(bank.ID).EnableDelete != 1 {
		t.Error("删除锁改到了别的项目")
	}
	if _, b := call("admin", "DELETE", "/job/delete?instanceId=1&jobName=api&folder=shop", ""); !strings.Contains(b, "禁止删除") {
		t.Error(b)
	}
	models.Db.Model(shop).Update("enable_delete", 1)
	// Jenkins 出错时基线不能删
	f.broken = true
	call("admin", "DELETE", "/job/delete?instanceId=1&jobName=api&folder=shop", "")
	if loadJob(shop.ID).ID == 0 {
		t.Error("Jenkins 出错时删掉了基线")
	}
	f.broken = false
	_, b := call("admin", "DELETE", "/job/delete?instanceId=1&jobName=api&folder=shop", "")
	if len(f.deleted) > 0 || loadJob(shop.ID).ID != 0 || loadJob(bank.ID).ID == 0 {
		t.Errorf("删错了: %v %s", f.deleted, b)
	}
	call("admin", "DELETE", "/job/delete?instanceId=1&jobName=api&folder=bank", "")
	if fmt.Sprint(f.deleted) != "[bank/api]" || loadJob(bank.ID).ID != 0 {
		t.Errorf("没有正常删除: %v", f.deleted)
	}
}

func TestCreateJobNeedsProjectPermission(t *testing.T) {
	_, _, call := setupFakeJenkins(t)
	dev := addRole(t, "dev")
	roleUser(t, "dan", dev)
	models.Db.Create(&models.JenkinsJobPermission{RoleID: dev.ID, ProjectName: "shop", DeployEnv: "test", AllowBuild: 1})
	prod := addJob(t, "core", "shop", "prod")
	create := func(name, folder, env string) (int, string) {
		return call("dan", "POST", "/job/create", fmt.Sprintf(`{"instanceId":1,"jobName":%q,"folder":%q,"deployEnv":%q,"pipelineScript":"pipeline{}"}`, name, folder, env))
	}
	for _, x := range [][3]string{{"api", "bank", "test"}, {"api", "shop", "prod"}, {"bank/api", "", "test"}, {"core", "shop", "test"}} {
		if code, b := create(x[0], x[1], x[2]); code != 403 {
			t.Errorf("%v 应拒绝: %d %s", x, code, b)
		}
	}
	if loadJob(prod.ID).DeployEnv != "prod" {
		t.Error("生产基线被覆盖")
	}
	if code, b := create("api", "shop", "test"); code == 403 {
		t.Errorf("有权限却不能新建: %s", b)
	}
}

func TestRenameJobMovesInsteadOfCreating(t *testing.T) {
	f, _, call := setupFakeJenkins(t)
	f.jobs["shop/api"] = true
	job, other := addJob(t, "api", "shop", "test"), addJob(t, "used", "shop", "test")
	update := func(name, folder string) string {
		_, b := call("admin", "POST", "/job/update", fmt.Sprintf(`{"id":%d,"instanceId":1,"jobName":%q,"folder":%q,"deployEnv":"test","pipelineScript":"pipeline{}"}`, job.ID, name, folder))
		return b
	}
	if b := update("used", "shop"); !strings.Contains(b, "已经存在") || loadJob(other.ID).ID == 0 {
		t.Error(b)
	}
	f.script = func(string) string { return "ERROR:BUILDING\n" }
	if b := update("api2", "pay"); !strings.Contains(b, "正在构建") || loadJob(job.ID).Name != "api" {
		t.Errorf("Jenkins 没改成功时基线不能变: %s", b)
	}
	f.script = func(s string) string {
		if !strings.Contains(s, "'shop/api'") || !strings.Contains(s, "'pay'") || !strings.Contains(s, "'api2'") {
			return "ERROR:" + s
		}
		delete(f.jobs, "shop/api")
		f.jobs["pay/api2"] = true
		return "MOVE_OK\n"
	}
	b := update("api2", "pay")
	if j := loadJob(job.ID); j.Name != "api2" || j.ProjectName != "pay" || !strings.HasSuffix(j.URL, "/job/pay/job/api2/") {
		t.Errorf("%+v %s", j, b)
	}
	var n int64
	models.Db.Model(&models.JenkinsJob{}).Count(&n)
	if n != 2 {
		t.Errorf("多出了基线: %d", n)
	}
}

func TestTriggerNeverHitsOtherJob(t *testing.T) {
	f, _, call := setupFakeJenkins(t)
	f.jobs["bank/api"] = true
	addJob(t, "api", "shop", "test")
	bank := addJob(t, "api", "bank", "test")
	trigger := func(folder string) string {
		_, b := call("admin", "POST", "/job/trigger", fmt.Sprintf(`{"instanceId":1,"jobName":"api","folder":%q,"customParams":{"k":"v"}}`, folder))
		return b
	}
	trigger("shop")
	if len(f.builds)+len(f.scripts) > 0 {
		t.Errorf("构建了别的项目: %v %v", f.builds, f.scripts)
	}
	// 没收到响应时不能再触发一次
	f.script = func(string) string { return "HANG" }
	if b := trigger("bank"); !strings.Contains(b, "可能已经开始") || len(f.builds) > 0 || loadJob(bank.ID).Status != "SUCCESS" {
		t.Errorf("%s %v", b, f.builds)
	}
	// 明确失败时用普通接口触发
	f.script = func(string) string { return "ERROR:QUEUE_FAILED" }
	if b := trigger("bank"); fmt.Sprint(f.builds) != "[bank/api]" {
		t.Errorf("%s %v", b, f.builds)
	}
}

func TestAgentLogTarget(t *testing.T) {
	xml := `<x><parameterDefinitions><hudson.model.StringParameterDefinition><name>目标主机</name><defaultValue>10.0.0.12,10.0.0.13</defaultValue></hudson.model.StringParameterDefinition>
<hudson.model.StringParameterDefinition><name>容器名</name><defaultValue>api-web</defaultValue></hudson.model.StringParameterDefinition>
<hudson.model.PasswordParameterDefinition><name>密码</name><defaultValue>s3cret</defaultValue></hudson.model.PasswordParameterDefinition></parameterDefinitions></x>`
	for _, x := range []struct {
		kind, host, port, container string
		want                        bool
	}{{"bin", "10.0.0.12", "9091", "", true}, {"bin", "10.0.0.1", "9091", "", false}, {"bin", "10.0.0.99", "9091", "", false}, {"bin", "", "9091", "", false},
		{"bin", "10.0.0.12", "22", "", false}, {"docker", "10.0.0.13", "9091", "api", true}, {"docker", "10.0.0.13", "9091", "api-web", true},
		{"docker", "10.0.0.13", "9091", "mysql", false}, {"docker", "10.0.0.13", "9091", "", false}, {"docker", "10.0.0.99", "9091", "api", false}} {
		if r := checkAgentLogTarget(xml, "api", "shop", x.kind, x.host, x.port, x.container); (r == "") != x.want {
			t.Errorf("%+v 得到 %q", x, r)
		}
	}
	params := parseJenkinsXmlParams(xml)
	if p := params[len(params)-1]; p.Type != "password" || p.DefaultValue != "" {
		t.Errorf("密码默认值返回给了前端: %+v", p)
	}
}

func TestLogsOnlyFromOwnCluster(t *testing.T) {
	f, _, call := setupFakeJenkins(t)
	f.jobs["tt/va"] = true
	f.config = `<x><parameterDefinitions><hudson.model.ChoiceParameterDefinition><name>CLUSTER</name><choices class="java.util.Arrays$ArrayList"><a class="string-array"><string>test</string><string>dev</string></a></choices></hudson.model.ChoiceParameterDefinition>
<hudson.model.StringParameterDefinition><name>NAMESPACE</name><defaultValue>prod</defaultValue></hudson.model.StringParameterDefinition></parameterDefinitions></x>`
	if got := fmt.Sprint(jobClusters(f.config)); got != "[test dev test]" {
		t.Error(got)
	}
	dev := addRole(t, "dev")
	roleUser(t, "dan", dev)
	models.Db.Create(&models.JenkinsJobPermission{RoleID: dev.ID, ProjectName: "tt", DeployEnv: "dev", AllowBuild: 2})
	addJob(t, "va", "tt", "dev")
	if err := models.Db.AutoMigrate(&models.K8sCluster{}); err != nil {
		t.Fatal(err)
	}
	pods := func(user, cluster string) (int, string) {
		return call(user, "GET", "/job/logs?view=pods&instanceId=1&jobName=va&folder=tt&clusterName="+cluster, "")
	}
	// 平台里没有登记集群，通过检查后会停在连接集群这一步
	for _, x := range []struct {
		user, cluster string
		allow         bool
	}{{"dan", "dev", true}, {"dan", "test", true}, {"dan", "prod", false}, {"dan", "de", false}, {"admin", "prod", true}} {
		code, b := pods(x.user, x.cluster)
		if x.allow != (code != 403 && strings.Contains(b, "连接集群")) {
			t.Errorf("%+v 得到 %d %s", x, code, b)
		}
	}
	f.broken = true
	if code, b := pods("dan", "dev"); code != 403 {
		t.Errorf("读不到配置时不应放行: %d %s", code, b)
	}
}
