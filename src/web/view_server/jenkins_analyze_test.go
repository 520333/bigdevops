package view_server

import (
	"bigdevops/src/cache"
	"bigdevops/src/common"
	"bigdevops/src/models"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bndr/gojenkins"
	"github.com/gin-gonic/gin"
)

func TestBuildLogRules(t *testing.T) {
	for line, want := range map[string]string{
		"write /app/x.jar: no space left on device":                                                  "构建机磁盘已满",
		"ERROR: script returned exit code 137":                                                       "内存不足，或进程被强制结束",
		"fatal: Authentication failed for 'https://git.x/a.git/'":                                    "Git 或 SSH 认证失败",
		"ERROR: Couldn't find any revision to build. Verify the repository and branch configuration": "分支或标签不存在",
		"pull access denied for a/b, may require 'docker login': denied: requested access is denied": "拉取镜像失败：镜像不存在或没有权限",
		"unauthorized: unauthorized to access repository: shop/api, action: push":                    "镜像仓库拒绝访问",
		"[ERROR] Failed to execute goal: Could not resolve dependencies for project a:b:jar:1":       "依赖下载或解析失败",
		"[ERROR] /w/src/OrderService.java:[88,20] cannot find symbol":                                "代码编译失败",
		"src/a.ts(3,5): error TS2304: Cannot find name 'x'.":                                         "代码编译失败",
		"[ERROR] Tests run: 12, Failures: 1, Errors: 0, Skipped: 0":                                  "单元测试没有通过",
		"error: deployment \"api\" exceeded its progress deadline":                                   "新版本 Pod 没有正常启动",
		"/bin/sh: mvn: command not found":                                                            "构建环境缺少命令",
		"dial tcp 10.0.0.1:443: connect: connection refused":                                         "网络连接失败",
		"+ echo no space left on device":                                                             "",
		"[WARNING] Could not transfer artifact a:b from central":                                     "",
		"[INFO] Tests run: 12, Failures: 0, Errors: 0, Skipped: 0":                                   "",
	} {
		if got := analyzeBuildLog([]string{line}, 1, ""); got.Title != want || got.Matched != (want != "") {
			t.Errorf("%s\n得到 %q，应为 %q", line, got.Title, want)
		}
	}
}

func TestAnalyzeBuildLog(t *testing.T) {
	log := strings.Split(`[Pipeline] { (Clean)
rm: old: No such file or directory
no space left on device
[Pipeline] // stage
[Pipeline] { (Build)
compiling
[ERROR] /w/A.java:[8,2] cannot find symbol
[ERROR] COMPILATION ERROR
[Pipeline] // stage
ERROR: script returned exit code 1`, "\n")
	got := analyzeBuildLog(log, 101, "Build")
	if got.Title != "代码编译失败" || got.Stage != "Build" || !got.Truncated {
		t.Fatalf("应只看失败阶段: %+v", got)
	}
	for _, l := range got.Evidence {
		if l.Hit != (l.No == 107) {
			t.Errorf("行号不对: %+v", got.Evidence)
		}
	}
	// 阶段名对不上时看全部日志，并用日志里的阶段
	if got = analyzeBuildLog(log, 1, ""); got.Title != "构建机磁盘已满" || got.Stage != "Clean" || got.Truncated {
		t.Errorf("%+v", got)
	}
	got = analyzeBuildLog([]string{"a", "custom check failed", "b", "[Pipeline] End of Pipeline"}, 1, "")
	if got.Matched || len(got.Evidence) != 3 {
		t.Errorf("没匹配到时应返回相关日志: %+v", got)
	}
	if got = analyzeBuildLog(nil, 1, "x"); got.Matched || len(got.Evidence) != 0 {
		t.Errorf("空日志: %+v", got)
	}
}

func TestReadLogTail(t *testing.T) {
	lines, first, err := readLogTail(strings.NewReader("1\n2\r\n3\n"+strings.Repeat("x", 200000)+"\n5"), 3, 1<<20)
	if err != nil || first != 3 || len(lines) != 3 || lines[0] != "3" || len(lines[1]) != analyzeMaxLineBytes || lines[2] != "5" {
		t.Errorf("%v %d %d", err, first, len(lines))
	}
	if lines, first, _ = readLogTail(strings.NewReader("aaaa\nbbbb\ncccc"), 10, 8); first != 2 || len(lines) != 2 {
		t.Errorf("按字节截取: %d %v", first, lines)
	}
}

func TestRedactLog(t *testing.T) {
	for _, line := range []string{
		"git clone https://bob:S3CRET@git.x/a.git",
		"Authorization: Bearer S3CRET",
		"DB_PASSWORD=S3CRET",
		`{"accessToken": "S3CRET x"}`,
		"tool --password S3CRET",
		"docker login -u a -p S3CRET harbor.x",
		"mysql -uroot -pS3CRET db",
		"curl -u bob:S3CRET http://x",
	} {
		r := logRedactor{}
		if got := r.redact(line); strings.Contains(got, "S3CRET") || !strings.Contains(got, "***") {
			t.Errorf("没有去掉: %s", got)
		}
	}
	r := logRedactor{}
	for _, line := range []string{"-----BEGIN RSA PRIVATE KEY-----", "MIIabc", "-----END RSA PRIVATE KEY-----"} {
		if got := r.redact(line); got != "***" {
			t.Errorf("私钥: %s", got)
		}
	}
	if got := r.redact("card 4111 1111 1111 1111 end"); got != "card *** end" {
		t.Error(got)
	}
	for _, line := range []string{"A.java:[88,20] cannot find symbol", "SyntaxError: Unexpected token '}'", "id 1234567890123456", "connect 192.168.1.2:443 refused"} {
		if got := r.redact(line); got != line {
			t.Errorf("误删: %s -> %s", line, got)
		}
	}
}

func TestAnalyzeJenkinsBuild(t *testing.T) {
	r, call := setupAccessTest(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		send := func(v interface{}) { _ = json.NewEncoder(w).Encode(v) }
		p := q.URL.Path
		build := func(n string) bool { return strings.Contains(p, "/job/api/"+n) }
		switch {
		case strings.HasSuffix(p, "/consoleText"):
			if user, pass, _ := q.BasicAuth(); user != "u" || pass != "p" {
				w.WriteHeader(401)
				return
			}
			_, _ = w.Write([]byte("[Pipeline] { (Build)\ntoken=abc\n[ERROR] /w/A.java:[8,2] cannot find symbol\n"))
		case strings.Contains(p, "/wfapi/describe"):
			send(gin.H{"stages": []gin.H{{"name": "Checkout", "status": "SUCCESS"}, {"name": "Build", "status": "FAILED"}, {"name": "Deploy", "status": "FAILED"}}})
		case build("5"):
			send(gin.H{"number": 5, "result": "FAILURE"})
		case build("6"):
			send(gin.H{"number": 6, "result": "SUCCESS"})
		case build("7"):
			send(gin.H{"number": 7, "building": true})
		case strings.Contains(p, "/job/api"):
			send(gin.H{"name": "api", "_class": "org.jenkinsci.plugins.workflow.job.WorkflowJob", "lastBuild": gin.H{"number": 7, "url": "/job/shop/job/api/7/"}})
		default:
			send(gin.H{})
		}
	}))
	defer srv.Close()
	jc := cache.NewJenkinsCache(nil)
	jc.JenkinsClientMap[1] = gojenkins.CreateJenkins(nil, srv.URL, "u", "p")
	r.GET("/logs", func(c *gin.Context) { c.Set(common.GIN_CTX_JENKINS_CACHE, jc); getJenkinsBuildLogs(c) })
	roleUser(t, "root", addRole(t, "super"))
	roleUser(t, "guest", addRole(t, "guest"))
	job := &models.JenkinsJob{Name: "api", ProjectName: "shop"}
	job.InstanceID = 1
	models.Db.Create(job)
	get := func(user, num string) string {
		_, b := call(user, "GET", "/logs?view=analysis&instanceId=1&jobName=api&folder=shop&buildNumber="+num, "")
		return b
	}
	b := get("root", "5")
	for _, want := range []string{`"matched":true`, `"stage":"Build"`, "代码编译失败", "token=***", `"no":3`} {
		if !strings.Contains(b, want) {
			t.Errorf("缺少 %s: %s", want, b)
		}
	}
	if b = get("root", "6"); !strings.Contains(b, "不需要分析") {
		t.Error(b)
	}
	if b = get("root", "7"); !strings.Contains(b, "还没有结束") {
		t.Error(b)
	}
	if b = get("guest", "5"); !strings.Contains(b, "没有查看服务") {
		t.Error(b)
	}
}
