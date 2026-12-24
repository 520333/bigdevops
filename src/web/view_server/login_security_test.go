package view_server

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func setupLoginTest(t *testing.T, sc *config.ServerConfig) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open("file:"+url.QueryEscape(t.Name())+"?mode=memory&cache=shared"),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&models.SystemUser{}, &models.SystemRole{}, &models.SystemLoginLog{}, &models.SystemAuditLog{}); err != nil {
		t.Fatal(err)
	}
	models.Db = db
	passwordLoginLimiter = newLoginLimiter()

	sc.Logger = zap.NewNop()
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(common.GIN_CTX_CONFIG_CONFIG, sc) })
	r.POST("/login", UserLogin)
	r.GET("/auth/methods", GetLoginMethods)
	r.GET("/auth/oidc/login", GetOidcLoginUrl)
	r.POST("/auth/oidc/callback", OidcCallback)
	r.GET("/auth/dingtalk/login", GetDingTalkLoginUrl)
	r.POST("/auth/dingtalk/callback", DingTalkCallback)
	return r
}

func addRole(t *testing.T, value string) *models.SystemRole {
	t.Helper()
	role := &models.SystemRole{RoleName: value, RoleValue: value}
	if err := role.CreateOne(); err != nil {
		t.Fatal(err)
	}
	return role
}

func addUser(t *testing.T, u *models.SystemUser) *models.SystemUser {
	t.Helper()
	if err := u.CreateOne(); err != nil {
		t.Fatal(err)
	}
	return u
}

type apiResp struct {
	status  int
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Result  json.RawMessage `json:"result"`
	cookies []*http.Cookie
}

func call(t *testing.T, r http.Handler, method, path string, body interface{}, cookies []*http.Cookie) apiResp {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	resp := apiResp{status: w.Code, cookies: w.Result().Cookies()}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是 JSON: %s", w.Body.String())
	}
	return resp
}

func login(t *testing.T, r http.Handler, username, password string) apiResp {
	t.Helper()
	return call(t, r, "POST", "/login", gin.H{"username": username, "password": password}, nil)
}

func TestPasswordLogin(t *testing.T) {
	r := setupLoginTest(t, &config.ServerConfig{JWTC: testJWT()})
	addUser(t, &models.SystemUser{Username: "alice", Password: common.BcryptHash("right-pass")})
	addUser(t, &models.SystemUser{Username: "legacy", Password: common.BcryptHash(common.INITPWD)})

	wrong, missing := login(t, r, "alice", "wrong-pass"), login(t, r, "nobody", "wrong-pass")
	if wrong.status != 400 || wrong.status != missing.status || wrong.Message != missing.Message {
		t.Fatalf("账号不存在和密码错误的响应必须一致: %+v / %+v", wrong, missing)
	}
	if ok := login(t, r, "alice", "right-pass"); ok.status != 200 || ok.Code != common.SUCCESS {
		t.Fatalf("正确密码应能登录: %+v", ok)
	}
	if got := login(t, r, "legacy", common.INITPWD); got.status != 400 {
		t.Fatalf("统一初始密码应被拒绝: %+v", got)
	}

	for i := 0; i < loginLimitPerIP; i++ {
		login(t, r, "alice", "wrong-pass")
	}
	if got := login(t, r, "alice", "right-pass"); got.status != 400 || !strings.Contains(got.Message, "次数过多") {
		t.Fatalf("达到上限后应被限制: %+v", got)
	}
}

func TestLoginLimiter(t *testing.T) {
	now := time.Now()
	l := newLoginLimiter()
	l.now = func() time.Time { return now }

	// 不断更换 IP 也受账号总次数限制
	for i := 0; i < loginLimitPerAccount; i++ {
		if !l.begin("a", fmt.Sprint(i)) {
			t.Fatalf("第 %d 次不应被限制", i+1)
		}
	}
	if l.begin("a", "new-ip") {
		t.Fatal("更换 IP 不应绕过限制")
	}
	if !l.begin("b", "0") {
		t.Fatal("不应影响其他账号")
	}
	now = now.Add(loginLimitWindow)
	if !l.begin("a", "0") {
		t.Fatal("时间到后应恢复")
	}
	if len(l.attempts) != 2 {
		t.Fatalf("过期记录应被清理，剩余 %d", len(l.attempts))
	}

	// 正常登录不会累积次数
	for i := 0; i < loginLimitPerAccount*2; i++ {
		if !l.begin("c", "0") {
			t.Fatal("成功登录不应计入失败次数")
		}
		l.succeed("c", "0")
	}
}

func TestDingTalkState(t *testing.T) {
	r := setupLoginTest(t, &config.ServerConfig{DingTalkSSOC: &config.DingTalkSSOConfig{Enable: true, ClientID: "id"}})
	state := func() (string, []*http.Cookie) {
		resp := call(t, r, "GET", "/auth/dingtalk/login", nil, nil)
		return stateFromLogin(t, resp), resp.cookies
	}
	s1, cookies := state()
	s2, _ := state()
	if s1 == "" || s1 == s2 {
		t.Fatal("每次登录的 state 必须不同")
	}
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("Cookie 属性不正确: %+v", cookies)
	}
	for name, tc := range map[string]struct {
		state   string
		cookies []*http.Cookie
	}{"没有 Cookie": {s1, nil}, "state 不同": {s2, cookies}, "state 为空": {"", cookies}} {
		got := call(t, r, "POST", "/auth/dingtalk/callback", gin.H{"code": "x", "state": tc.state}, tc.cookies)
		if got.status != 400 || got.Message != ssoStateInvalidMsg {
			t.Errorf("%s: 应被拒绝，实际 %+v", name, got)
		}
	}
}

func TestFindUserByDingTalk(t *testing.T) {
	setupLoginTest(t, &config.ServerConfig{})
	addUser(t, &models.SystemUser{Username: "same-name", RealName: "张三"})
	bound := addUser(t, &models.SystemUser{Username: "bound", RealName: "张三", DingTalkUserId: "u1", DingTalkUnionId: "n1"})
	phone := addUser(t, &models.SystemUser{Username: "phone", Mobile: "13800000000"})

	for _, tc := range []struct {
		userId, unionId, mobile string
		want                    uint
	}{
		{"u1", "", "", bound.ID}, {"", "n1", "", bound.ID}, {"u1", "n1", "13800000000", bound.ID},
		{"u9", "n9", "13800000000", phone.ID}, {"u9", "n9", "13900000000", 0}, {"", "", "", 0},
	} {
		var got uint
		if u := findUserByDingTalk(tc.userId, tc.unionId, tc.mobile); u != nil {
			got = u.ID
		}
		if got != tc.want {
			t.Errorf("%+v: 得到 %d", tc, got)
		}
	}
}

func stateFromLogin(t *testing.T, resp apiResp) string {
	t.Helper()
	var result struct{ URL string }
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(result.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("state")
}

// fakeKeycloak 是一个最小的 OIDC 服务，claims 决定签发的用户信息
func fakeKeycloak(t *testing.T, claims map[string]interface{}) *config.KeycloakOIDC {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	reply := func(w http.ResponseWriter, v interface{}) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, gin.H{"issuer": srv.URL, "authorization_endpoint": srv.URL + "/auth", "token_endpoint": srv.URL + "/token",
			"jwks_uri": srv.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, gin.H{"keys": []gin.H{{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		payload := gin.H{"iss": srv.URL, "aud": "client", "sub": "s", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
		for k, v := range claims {
			payload[k] = v
		}
		raw, _ := json.Marshal(payload)
		signing := b64([]byte(`{"alg":"RS256","kid":"k"}`)) + "." + b64(raw)
		sum := sha256.Sum256([]byte(signing))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		reply(w, gin.H{"access_token": "at", "token_type": "Bearer", "id_token": signing + "." + b64(sig)})
	})
	return &config.KeycloakOIDC{Enable: true, Issuer: srv.URL, ClientID: "client", ClientSecret: "s", RedirectURL: "http://app/#/cb"}
}

func oidcLogin(t *testing.T, r http.Handler) apiResp {
	t.Helper()
	start := call(t, r, "GET", "/auth/oidc/login", nil, nil)
	return call(t, r, "POST", "/auth/oidc/callback", gin.H{"code": "c", "state": stateFromLogin(t, start)}, start.cookies)
}

func TestOidcCreatesSeparateUser(t *testing.T) {
	// 与已有账号同名、邮箱相同但未验证，都不能登录到已有账号
	r := setupLoginTest(t, &config.ServerConfig{JWTC: testJWT(), OIDC: fakeKeycloak(t, gin.H{
		"preferred_username": "new", "name": "张三", "email": "boss@example.com", "email_verified": false})})
	admin := addRole(t, "super")
	addRole(t, "user")
	addUser(t, &models.SystemUser{Username: "boss", RealName: "张三", Email: "boss@example.com", DingTalkUserId: "d1", Roles: []*models.SystemRole{admin}})

	if got := oidcLogin(t, r); got.status != 200 || got.Code != common.SUCCESS {
		t.Fatalf("登录失败: %+v", got)
	}
	if _, err := models.GetUserByUsername("boss"); err != nil {
		t.Fatal("已有账号不应被改名")
	}
	u, err := models.GetUserByUsername("new")
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Roles) != 1 || u.Roles[0].RoleValue != "user" {
		t.Fatalf("角色不正确: %+v", u.Roles)
	}
	if u.Password == "" || common.BcryptCheck(common.INITPWD, u.Password) {
		t.Fatal("新账号必须使用随机密码")
	}

	got := call(t, r, "POST", "/auth/oidc/callback", gin.H{"code": "c", "state": "random-state-string"}, nil)
	if got.status != 400 || got.Message != ssoStateInvalidMsg {
		t.Fatalf("没有有效 state 应被拒绝: %+v", got)
	}
}

func TestOidcVerifiedEmailLinksUser(t *testing.T) {
	r := setupLoginTest(t, &config.ServerConfig{JWTC: testJWT(), OIDC: fakeKeycloak(t, gin.H{
		"preferred_username": "formal", "email": "a@example.com", "email_verified": true})})
	addRole(t, "user")
	old := addUser(t, &models.SystemUser{Username: "temp", Email: "a@example.com"})
	if got := oidcLogin(t, r); got.status != 200 {
		t.Fatalf("登录失败: %+v", got)
	}
	if u, err := models.GetUserByUsername("formal"); err != nil || u.ID != old.ID {
		t.Fatalf("已验证邮箱应关联到原账号: %v %+v", err, u)
	}
}

func TestOidcRefusesWithoutDefaultRole(t *testing.T) {
	r := setupLoginTest(t, &config.ServerConfig{JWTC: testJWT(), OIDC: fakeKeycloak(t, gin.H{"preferred_username": "new"})})
	addRole(t, "super")
	if got := oidcLogin(t, r); got.status != 400 || got.Message != noRoleMsg {
		t.Fatalf("没有默认角色时应拒绝登录: %+v", got)
	}
	if u, err := models.GetUserByUsername("new"); err != nil || len(u.Roles) != 0 {
		t.Fatalf("不应分配其他角色: %v %+v", err, u)
	}
}

func TestOidcDisabled(t *testing.T) {
	r := setupLoginTest(t, &config.ServerConfig{})
	if got := call(t, r, "POST", "/auth/oidc/callback", gin.H{"code": "c"}, nil); got.status != 400 {
		t.Fatalf("未启用时应返回错误: %+v", got)
	}
}

func testJWT() *config.JWT {
	return &config.JWT{SigningKey: "test-key", Issuer: "test", ExpiresDuration: time.Hour}
}

func TestKeycloakSyncNeverMatchesByName(t *testing.T) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mux.HandleFunc("/realms/r/protocol/openid-connect/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"a.b.c"}`)
	})
	mux.HandleFunc("/admin/realms/r/users", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[
			{"username":"existing","enabled":true,"attributes":{"zh_name":["张三"],"mobile":["13800000001"]}},
			{"username":"fresh","enabled":true,"email":"x@example.com","attributes":{"zh_name":["李四"]}},
			{"username":"left","enabled":false},
			{"username":"left-new","enabled":false}]`)
	})
	r := setupLoginTest(t, &config.ServerConfig{OIDC: &config.KeycloakOIDC{Enable: true, Issuer: srv.URL + "/realms/r", ClientID: "c", ClientSecret: "s"}})
	r.POST("/sync", syncKeycloakUsers)
	addRole(t, "user")
	addUser(t, &models.SystemUser{Username: "existing", RealName: "张三"})
	addUser(t, &models.SystemUser{Username: "left", Enable: 1})
	addUser(t, &models.SystemUser{Username: "same-name", RealName: "张三", DingTalkUserId: "d1", Mobile: "13800000009"})
	addUser(t, &models.SystemUser{Username: "same-phone", RealName: "其他", DingTalkUserId: "d2", Mobile: "13800000001"})
	addUser(t, &models.SystemUser{Username: "other", RealName: "李四", DingTalkUserId: "d3", Email: "x@example.com"})

	if got := call(t, r, "POST", "/sync", nil, nil); got.status != 200 {
		t.Fatalf("同步失败: %+v", got)
	}
	for _, name := range []string{"same-name", "other", "fresh"} {
		if _, err := models.GetUserByUsername(name); err != nil {
			t.Errorf("账号 %s 应存在: %v", name, err)
		}
	}
	for _, name := range []string{"left", "left-new"} {
		if u, _ := models.GetUserByUsername(name); u == nil || u.Enable != 2 {
			t.Errorf("Keycloak 已禁用的账号 %s 应被冻结: %+v", name, u)
		}
	}
	if _, err := models.GetUserByUsername("same-phone"); err == nil {
		t.Error("手机号相同的钉钉临时账号应被合并")
	}
	if u, _ := models.GetUserByUsername("existing"); u == nil || u.DingTalkUserId != "d2" {
		t.Errorf("应合并手机号相同的账号: %+v", u)
	}
	if u, _ := models.GetUserByUsername("fresh"); u == nil || common.BcryptCheck(common.INITPWD, u.Password) || len(u.Roles) != 1 {
		t.Errorf("新账号不正确: %+v", u)
	}
}

func TestPasswordsAreNotLogged(t *testing.T) {
	sc := &config.ServerConfig{}
	r := setupLoginTest(t, sc)
	core, logs := observer.New(zapcore.DebugLevel)
	sc.Logger = zap.New(core)
	r.Use(func(c *gin.Context) { c.Set(common.GIN_CTX_JWT_USER_NAME, "alice") })
	r.POST("/changePassword", changePassword)
	r.POST("/updateAccount", updateAccount)
	addUser(t, &models.SystemUser{Username: "alice", Password: common.BcryptHash("right-pass")})

	call(t, r, "POST", "/changePassword", gin.H{"passwordOld": "secret-old", "passwordNew": "secret-new"}, nil)
	call(t, r, "POST", "/updateAccount", gin.H{"id": 999, "userName": "alice", "password": "secret-edit"}, nil)
	if logs.Len() < 2 {
		t.Fatalf("应有两条失败日志，实际 %d", logs.Len())
	}
	for _, e := range logs.All() {
		raw, _ := json.Marshal(e.ContextMap())
		if strings.Contains(string(raw), "secret-") {
			t.Errorf("日志中出现了密码: %s", e.Message)
		}
	}
}

func TestLoginMethods(t *testing.T) {
	r := setupLoginTest(t, &config.ServerConfig{OIDC: &config.KeycloakOIDC{Enable: true, ClientSecret: "s"}})
	if got := call(t, r, "GET", "/auth/methods", nil, nil); string(got.Result) != `{"dingtalk":false,"oidc":true}` {
		t.Fatalf("登录方式不正确: %s", got.Result)
	}
}
