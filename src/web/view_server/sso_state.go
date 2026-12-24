package view_server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	ssoProviderOidc     = "oidc"
	ssoProviderDingTalk = "dingtalk"

	// 从点击登录到回调的最长时间，留足输入密码和二次验证的时间
	ssoStateMaxAgeSeconds = 600

	ssoStateInvalidMsg = "登录状态已失效，请返回登录页重新登录"
)

func ssoStateCookieName(provider string) string {
	return "bigdevops_sso_state_" + provider
}

func setSsoStateCookie(c *gin.Context, provider, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     ssoStateCookieName(provider),
		Value:    value,
		Path:     "/", // 前端经 /basic-api 等前缀代理访问，后端不知道真实前缀
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https"),
		SameSite: http.SameSiteLaxMode,
	})
}

// newSsoState 生成本次登录专用的随机 state，并写入发起登录的浏览器的 Cookie
func newSsoState(c *gin.Context, provider string) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	state := base64.RawURLEncoding.EncodeToString(buf)
	setSsoStateCookie(c, provider, state, ssoStateMaxAgeSeconds)
	return state, nil
}

// checkSsoState 校验回调的 state 是否由当前浏览器发起。无论结果如何，Cookie 都只能用一次
func checkSsoState(c *gin.Context, provider, state string) bool {
	expected, err := c.Cookie(ssoStateCookieName(provider))
	setSsoStateCookie(c, provider, "", -1)
	if err != nil || expected == "" || state == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(state)) == 1
}
