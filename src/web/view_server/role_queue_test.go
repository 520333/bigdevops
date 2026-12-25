package view_server

import (
	"context"
	"bigdevops/src/cache"
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"bigdevops/src/web/middleware"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bndr/gojenkins"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"go.uber.org/zap"
)

func TestRolePermissions(t *testing.T) {
	r, call := setupAccessTest(t)
	if err := models.Db.AutoMigrate(&models.SystemApi{}, &models.SystemMenu{}); err != nil {
		t.Fatal(err)
	}
	if err := models.InitCasBin(&config.ServerConfig{Logger: zap.NewNop()}); err != nil {
		t.Fatal(err)
	}
	r.POST("/createRole", createRole)
	r.POST("/updateRole", updateRole)
	r.POST("/setRoleStatus", setRoleStatus)
	r.DELETE("/deleteRole/:id", deleteRole)
	r.POST("/updateApi", updateApi)
	r.GET("/guard", middleware.CasBinRbacMiddleware(), func(c *gin.Context) { c.String(200, "进来了") })
	super := addRole(t, "super")

	top := &models.SystemMenu{Name: "top", Title: "上级", Path: "/top"}
	models.Db.Create(top)
	mid := &models.SystemMenu{Name: "mid", Title: "中间", Path: "mid", Pid: int(top.ID)}
	models.Db.Create(mid)
	leaf := &models.SystemMenu{Name: "leaf", Title: "页面", Path: "leaf", Pid: int(mid.ID)}
	models.Db.Create(leaf)
	apis := []*models.SystemApi{{Path: "/guard", Method: "GET", Title: "a"}, {Path: "/guard", Method: "GET", Title: "重复"}}
	for _, a := range apis {
		if err := models.Db.Create(a).Error; err != nil {
			t.Fatal(err)
		}
	}
	ids := fmt.Sprintf(`"menuIds":[%d],"apiIds":[%d,%d]`, leaf.ID, apis[0].ID, apis[1].ID)
	if _, b := call("x", "POST", "/createRole", `{"roleName":"开发","roleValue":"dev","status":"1",`+ids+`}`); !strings.Contains(b, "创建成功") {
		t.Fatal(b)
	}
	dev, err := models.GetRoleByRoleValue("dev")
	if err != nil || len(dev.Menus) != 3 {
		t.Fatalf("应补上各级父菜单: %v %d", err, len(dev.Menus))
	}
	roleUser(t, "dan", dev)
	can := func() bool { _, b := call("dan", "GET", "/guard", ""); return b == "进来了" }
	if !can() {
		t.Fatal("新建角色的接口权限没有生效")
	}

	status := func(id uint, s string) string {
		_, b := call("x", "POST", "/setRoleStatus", fmt.Sprintf(`{"id":%d,"status":"%s"}`, id, s))
		return b
	}
	if b := status(dev.ID, "0"); !strings.Contains(b, "更新成功") || can() {
		t.Errorf("停用后应马上失去权限: %s", b)
	}
	if status(dev.ID, "1"); !can() {
		t.Error("启用后应恢复权限")
	}
	if b := status(dev.ID, "9"); !strings.Contains(b, "不正确") {
		t.Error(b)
	}
	if b := status(super.ID, "0"); !strings.Contains(b, "不能停用") {
		t.Error(b)
	}

	// 改角色值后，旧值的权限要清掉，新值要生效
	if _, b := call("x", "POST", "/updateRole", fmt.Sprintf(`{"id":%d,"roleName":"开发","roleValue":"dev2","status":"1",%s}`, dev.ID, ids)); !strings.Contains(b, "更新成功") {
		t.Fatal(b)
	}
	if old, _ := models.CasbinEnforcer.GetFilteredPolicy(0, "dev"); len(old) != 0 || !can() {
		t.Errorf("改名后权限不对: %v %v", old, can())
	}
	// 改接口路径时，所有角色一起改
	call("x", "POST", "/updateApi", fmt.Sprintf(`{"id":%d,"path":"/other","method":"GET","title":"a","type":"1"}`, apis[0].ID))
	if p, _ := models.CasbinEnforcer.GetFilteredPolicy(0, "dev2"); len(p) != 1 || p[0][1] != "/other" {
		t.Errorf("接口改路径后: %v", p)
	}
	call("x", "DELETE", fmt.Sprintf("/deleteRole/%d", dev.ID), "")
	if p, _ := models.CasbinEnforcer.GetFilteredPolicy(0, "dev2"); len(p) != 0 {
		t.Errorf("删除角色后还有权限: %v", p)
	}
	if _, b := call("x", "DELETE", fmt.Sprintf("/deleteRole/%d", super.ID), ""); !strings.Contains(b, "不能删除") {
		t.Error(b)
	}
}

func TestJenkinsQueue(t *testing.T) {
	r, call := setupAccessTest(t)
	queue := map[string]interface{}{}
	queueCode, cancelled := 200, ""
	var stopped []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		send := func(v interface{}) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
		}
		p := q.URL.Path
		switch {
		case strings.Contains(p, "/queue/cancelItem"):
			cancelled = q.URL.Query().Get("id")
			queue["cancelled"] = true
			w.WriteHeader(404)
		case strings.Contains(p, "/queue/item/"):
			if queueCode != 200 {
				w.WriteHeader(queueCode)
				return
			}
			send(queue)
		case strings.HasSuffix(p, "/stop"):
			stopped = append(stopped, p)
		case strings.Contains(p, "logText/progressiveText"):
			w.Header().Set("X-Text-Size", "5")
			_, _ = w.Write([]byte("log of " + p))
		case strings.Contains(p, "/job/api/5"), strings.Contains(p, "/job/api/6"):
			n := 5
			if strings.Contains(p, "/6") {
				n = 6
			}
			send(gin.H{"number": n, "result": map[int]string{5: "FAILURE", 6: "SUCCESS"}[n], "building": false})
		case strings.Contains(p, "/job/api"):
			send(gin.H{"name": "api", "_class": "org.jenkinsci.plugins.workflow.job.WorkflowJob", "lastBuild": gin.H{"number": 6, "url": "/job/shop/job/api/6/"}})
		default:
			send(gin.H{})
		}
	}))
	defer srv.Close()
	jc := cache.NewJenkinsCache(nil)
	jc.JenkinsClientMap[1] = gojenkins.CreateJenkins(nil, srv.URL)
	mount := func(h gin.HandlerFunc) gin.HandlerFunc {
		return func(c *gin.Context) { c.Set(common.GIN_CTX_JENKINS_CACHE, jc); h(c) }
	}
	r.GET("/logs", mount(getJenkinsBuildLogs))
	r.POST("/stop2", mount(stopJenkinsBuild))
	roleUser(t, "root", addRole(t, "super"))
	job := &models.JenkinsJob{Name: "api", ProjectName: "shop", Status: "SUCCESS", Count: 6}
	job.InstanceID = 1
	other := &models.JenkinsJob{Name: "api", ProjectName: "bank", Status: "SUCCESS", Count: 1}
	other.InstanceID = 1
	models.Db.Create(job)
	models.Db.Create(other)
	state := func(id uint) string {
		var j models.JenkinsJob
		models.Db.First(&j, id)
		return fmt.Sprint(j.Status, j.Count)
	}
	logs := func(q string) string {
		_, b := call("root", "GET", "/logs?instanceId=1&jobName=api&folder=shop&"+q, "")
		return b
	}

	if b := logs("buildNumber=5"); !strings.Contains(b, `"buildNumber":5`) || state(job.ID) != "SUCCESS6" {
		t.Errorf("看旧日志改了当前状态: %s %s", state(job.ID), b)
	}
	queue["task"] = gin.H{"url": srv.URL + "/job/shop/job/api/"}
	if b := logs("queueId=77"); !strings.Contains(b, "QUEUEING") || strings.Contains(b, "log of") {
		t.Errorf("排队时不应返回旧日志: %s", b)
	}
	queue["executable"] = gin.H{"number": 6}
	if b := logs("queueId=77"); !strings.Contains(b, `"buildNumber":6`) || state(other.ID) != "SUCCESS1" {
		t.Errorf("开始执行后: %s %s", b, state(other.ID))
	}
	delete(queue, "executable")
	queueCode = 404
	if b := logs("queueId=77"); !strings.Contains(b, "NOT_BUILT") {
		t.Errorf("排队记录没了: %s", b)
	}
	queueCode = 500
	if b := logs("queueId=77"); !strings.Contains(b, "查询排队状态失败") {
		t.Errorf("Jenkins 出错: %s", b)
	}
	queueCode = 200
	stop := func() string {
		_, b := call("root", "POST", "/stop2", `{"instanceId":1,"jobName":"api","folder":"shop","projectName":"shop","queueId":77}`)
		return b
	}
	queue["task"] = gin.H{"url": srv.URL + "/job/bank/job/api/"}
	if b := stop(); !strings.Contains(b, "没有找到") || cancelled != "" {
		t.Errorf("取消了别的服务: %s", b)
	}
	queue["task"] = gin.H{"url": srv.URL + "/job/shop/job/api/"}
	if b := stop(); !strings.Contains(b, "已取消排队") || cancelled != "77" || len(stopped) > 0 {
		t.Errorf("取消排队: %s %s %v", b, cancelled, stopped)
	}
	if state(job.ID) != "ABORTED6" || state(other.ID) != "SUCCESS1" {
		t.Errorf("取消后状态: %s %s", state(job.ID), state(other.ID))
	}
}

func TestTerminalPaste(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		conn, err := podExecUpgrader.Upgrade(w, q, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s := newTerminalSession(ctx, cancel, conn)
		var all strings.Builder
		buf := make([]byte, 100)
		for {
			n, err := s.Read(buf)
			all.Write(buf[:n])
			if err != nil {
				break
			}
		}
		got <- all.String()
	}))
	defer srv.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	paste := strings.Repeat("0123456789中文", 500)
	_ = conn.WriteJSON(TerminalMessage{Op: "resize", Rows: 10, Cols: 10})
	_ = conn.WriteJSON(TerminalMessage{Op: "stdin", Data: paste})
	_ = conn.WriteJSON(TerminalMessage{Op: "stdin", Data: "\n"})
	conn.Close()
	if s := <-got; s != paste+"\n" {
		t.Errorf("粘贴内容丢失: 收到 %d，应为 %d", len(s), len(paste)+1)
	}
}
