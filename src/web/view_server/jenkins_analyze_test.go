package view_server

import (
	"bigdevops/src/cache"
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bndr/gojenkins"
	"github.com/gin-gonic/gin"
)

// fakeAI 模拟外部模型，记录收到的请求
func fakeAI(t *testing.T, reply func(body map[string]any) (int, string)) (*httptest.Server, *[]map[string]any) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/v1/chat/completions" || q.Header.Get("Authorization") != "Bearer k-123" {
			w.WriteHeader(404)
			return
		}
		body := map[string]any{}
		_ = json.NewDecoder(q.Body).Decode(&body)
		got = append(got, body)
		code, text := reply(body)
		w.WriteHeader(code)
		_, _ = w.Write([]byte(text))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func aiReply(content string) string {
	b, _ := json.Marshal(gin.H{"choices": []gin.H{{"finish_reason": "stop", "message": gin.H{"content": content}}}})
	return string(b)
}

func aiConf(t *testing.T, base string) *config.AIConfig {
	temp := 0.0
	cfg, err := checkAIConfig(&config.AIConfig{Enable: true, BaseURL: base + "/v1/", APIKey: "k-123", Model: "m", Temperature: &temp, MaskDomains: []string{"corp.com"}})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestCheckAIConfig(t *testing.T) {
	ok := config.AIConfig{Enable: true, BaseURL: "https://x/v1", APIKey: "k", Model: "m"}
	got, err := checkAIConfig(&ok)
	if err != nil || got.TimeoutSeconds != 60 || got.MaxInputChars != 30000 || got.MaxTokens != 4096 || got.Temperature != nil || ok.MaxTokens != 0 {
		t.Errorf("默认值: %+v %v", got, err)
	}
	if _, err := checkAIConfig(nil); err == nil {
		t.Error("没有配置时应报错")
	}
	for _, change := range []func(*config.AIConfig){
		func(c *config.AIConfig) { c.Enable = false },
		func(c *config.AIConfig) { c.APIKey = "" },
		func(c *config.AIConfig) { c.BaseURL = "x.com/v1" },
		func(c *config.AIConfig) { c.Proxy = "ftp://u:pw@x:1" },
		func(c *config.AIConfig) { c.Proxy = "127.0.0.1:7890" },
	} {
		c := ok
		change(&c)
		if _, err := checkAIConfig(&c); err == nil || strings.Contains(err.Error(), "pw") {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestAskAI(t *testing.T) {
	code, text := 200, aiReply("hi")
	srv, got := fakeAI(t, func(body map[string]any) (int, string) {
		if _, old := body["max_tokens"]; old && code == 400 {
			return 400, "use max_completion_tokens instead"
		}
		if code == 400 {
			return 200, aiReply("hi")
		}
		return code, text
	})
	cfg := aiConf(t, srv.URL)
	ask := func() (string, error) { return askAI(context.Background(), cfg, "s", "u") }
	if s, err := ask(); s != "hi" || err != nil {
		t.Fatal(s, err)
	}
	if b := (*got)[0]; b["model"] != "m" || b["temperature"] != 0.0 || b["max_tokens"] != 4096.0 {
		t.Errorf("请求参数: %v", b)
	}
	cfg.Temperature = nil
	code = 400
	if s, err := ask(); s != "hi" || err != nil {
		t.Errorf("应改用 max_completion_tokens: %s %v", s, err)
	}
	if b := (*got)[len(*got)-1]; b["max_completion_tokens"] != 4096.0 || b["max_tokens"] != nil || b["temperature"] != nil {
		t.Errorf("请求参数: %v", b)
	}
	code, text = 401, "bad key k-123"
	if _, err := ask(); err == nil || !strings.Contains(err.Error(), "api_key") || strings.Contains(err.Error(), "k-123") {
		t.Errorf("401: %v", err)
	}
	code, text = 200, `{"choices":[{"finish_reason":"length","message":{"content":"{"}}]}`
	if _, err := ask(); err == nil || !strings.Contains(err.Error(), "max_tokens") {
		t.Errorf("截断: %v", err)
	}
}

func TestAskAITimeout(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
	defer srv.Close()
	defer close(stop)
	cfg := aiConf(t, srv.URL)
	cfg.TimeoutSeconds = 1
	if _, err := askAI(context.Background(), cfg, "s", "u"); err == nil || !strings.Contains(err.Error(), "超时") {
		t.Error(err)
	}
}

// 目标地址用不存在的域名，只有真的走了代理才能成功
func TestAskAIProxy(t *testing.T) {
	srv, _ := fakeAI(t, func(map[string]any) (int, string) { return 200, aiReply("hi") })
	target := strings.TrimPrefix(srv.URL, "http://")

	auth := ""
	httpProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		auth = q.Header.Get("Proxy-Authorization")
		q.URL.Host, q.RequestURI = target, ""
		resp, err := http.DefaultClient.Do(q)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer httpProxy.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	socksUser := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		read := func(n int) []byte { b := make([]byte, n); _, _ = io.ReadFull(r, b); return b }
		read(int(read(2)[1])) // 认证方式
		_, _ = c.Write([]byte{5, 2})
		user := read(int(read(2)[1]))
		pass := read(int(read(1)[0]))
		_, _ = c.Write([]byte{1, 0})
		read(4)
		host := read(int(read(1)[0]))
		read(2)
		_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		socksUser <- string(user) + ":" + string(pass) + "@" + string(host)
		up, err := net.Dial("tcp", target)
		if err != nil {
			return
		}
		defer up.Close()
		go func() { _, _ = io.Copy(up, r) }()
		_, _ = io.Copy(c, up)
	}()

	cfg := aiConf(t, "http://ai.invalid")
	cfg.Proxy = strings.Replace(httpProxy.URL, "://", "://u:p@", 1)
	if s, err := askAI(context.Background(), cfg, "s", "u"); s != "hi" || auth == "" {
		t.Errorf("http 代理: %s %v %q", s, err, auth)
	}
	cfg.Proxy = "socks5h://u:p@" + ln.Addr().String()
	if s, err := askAI(context.Background(), cfg, "s", "u"); s != "hi" {
		t.Errorf("socks5 代理: %s %v", s, err)
	} else if got := <-socksUser; got != "u:p@ai.invalid" {
		t.Errorf("socks5 认证或域名不对: %s", got)
	}
}

func TestAnalyzeBuildLog(t *testing.T) {
	reply := "<think>{想一想}</think>```json\n" + `{"category":"代码问题","reason":"缺少方法","owner":"提交人","suggestion":"补上","retry":"没用","lines":[107,999,101]}` + "\n```"
	srv, got := fakeAI(t, func(map[string]any) (int, string) { return 200, aiReply(reply) })
	cfg := aiConf(t, srv.URL)
	log := strings.Split(`[Pipeline] { (Clean)
old
[Pipeline] // stage
[Pipeline] { (Build)
password=S3CRET
pull from 192.168.1.5 git.corp.com
[ERROR] /w/A.java:[8,2] cannot find symbol
[Pipeline] // stage`+strings.Repeat("\nafter", 40), "\n")
	res, err := analyzeBuildLog(context.Background(), cfg, log, 101, "Build")
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != "缺少方法" || res.Stage != "Build" || res.Model != "m" || !res.Truncated {
		t.Errorf("%+v", res)
	}
	hits := []int{}
	for _, l := range res.Evidence {
		if l.Hit {
			hits = append(hits, l.No)
		}
	}
	if len(hits) != 2 || hits[0] != 101 || hits[1] != 107 {
		t.Errorf("不存在的行号应去掉: %+v", res.Evidence)
	}
	if !strings.Contains(res.Evidence[2].Text, "192.168.1.5") {
		t.Errorf("页面上应保留内网地址: %+v", res.Evidence)
	}
	sent := fmt.Sprint((*got)[0]["messages"])
	for _, bad := range []string{"S3CRET", "192.168.1.5", "corp.com", "139: after"} {
		if strings.Contains(sent, bad) {
			t.Errorf("不应发送 %s", bad)
		}
	}
	if !strings.Contains(sent, "107: [ERROR]") || !strings.Contains(sent, "137: after") {
		t.Error("应发送失败阶段和它后面的几行")
	}

	cfg.MaxInputChars = 60
	if _, err = analyzeBuildLog(context.Background(), cfg, []string{strings.Repeat("a", 50), strings.Repeat("中", 50)}, 1, ""); err != nil {
		t.Fatal(err)
	}
	if sent = fmt.Sprint((*got)[1]["messages"]); !strings.Contains(sent, "2: 中") || strings.Contains(sent, "aaaa") {
		t.Error("超出最大输入时应保留靠后的部分")
	}
	if _, err = analyzeBuildLog(context.Background(), cfg, nil, 1, ""); err == nil || len(*got) != 2 {
		t.Error("空日志不应调用模型")
	}
	for _, bad := range []string{"不知道", `{"reason":""}`, `{"reason":1}`} {
		if _, _, err := parseAIAnalysis(bad); err == nil {
			t.Errorf("应报错: %s", bad)
		}
	}
	if res, _, _ := parseAIAnalysis(`{"reason":"x","category":"别的"}`); res == nil || res.Category != "无法判断" {
		t.Errorf("未知分类: %+v", res)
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
	ai, _ := fakeAI(t, func(map[string]any) (int, string) {
		return 200, aiReply(`{"category":"代码问题","reason":"缺少方法","lines":[3]}`)
	})
	var aiCfg *config.AIConfig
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
	r.GET("/logs", func(c *gin.Context) {
		sc := *c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
		sc.AIC = aiCfg
		c.Set(common.GIN_CTX_CONFIG_CONFIG, &sc)
		c.Set(common.GIN_CTX_JENKINS_CACHE, jc)
		getJenkinsBuildLogs(c)
	})
	roleUser(t, "root", addRole(t, "super"))
	roleUser(t, "guest", addRole(t, "guest"))
	job := &models.JenkinsJob{Name: "api", ProjectName: "shop"}
	job.InstanceID = 1
	models.Db.Create(job)
	get := func(user, num string) string {
		_, b := call(user, "GET", "/logs?view=analysis&instanceId=1&jobName=api&folder=shop&buildNumber="+num, "")
		return b
	}
	if b := get("root", "5"); !strings.Contains(b, "没有开启") {
		t.Error(b)
	}
	aiCfg = aiConf(t, ai.URL)
	b := get("root", "5")
	for _, want := range []string{`"stage":"Build"`, "缺少方法", "token=***", `"no":3`} {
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
