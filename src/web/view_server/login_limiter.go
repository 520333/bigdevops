package view_server

import (
	"bigdevops/src/models"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	loginLimitWindow = 15 * time.Minute
	// 同一账号 + 同一 IP 的失败上限
	loginLimitPerIP = 5
	// 同一账号的总失败上限。IP 取自请求头，可以伪造，所以必须有这一层
	loginLimitPerAccount = 20
)

type loginAttempts struct {
	count   int
	resetAt time.Time
}

// loginLimiter 限制密码登录的失败次数。计数保存在内存中，重启后清零，多实例之间不共享
type loginLimiter struct {
	mu        sync.Mutex
	attempts  map[string]*loginAttempts
	nextSweep time.Time
	now       func() time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{attempts: map[string]*loginAttempts{}, now: time.Now}
}

var passwordLoginLimiter = newLoginLimiter()

// loginAccountKey 账号存在时用 ID，避免用大小写等不同写法的用户名绕过限制
func loginAccountKey(user *models.SystemUser, username string) string {
	if user != nil {
		return fmt.Sprintf("id:%d", user.ID)
	}
	return "name:" + strings.ToLower(strings.TrimSpace(username))
}

// begin 在校验密码之前先占用一次次数，避免并发请求同时通过检查。返回 false 表示已达上限
func (l *loginLimiter) begin(account, ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if now.After(l.nextSweep) {
		for k, a := range l.attempts {
			if !now.Before(a.resetAt) {
				delete(l.attempts, k)
			}
		}
		l.nextSweep = now.Add(time.Minute)
	}

	total, perIP := l.get(account, now), l.get(account+"|"+ip, now)
	if total.count >= loginLimitPerAccount || perIP.count >= loginLimitPerIP {
		return false
	}
	total.count++
	perIP.count++
	return true
}

// succeed 登录成功：清除该 IP 的失败次数，并退回本次占用的总次数
func (l *loginLimiter) succeed(account, ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, account+"|"+ip)
	if a := l.attempts[account]; a != nil && a.count > 0 {
		a.count--
	}
}

func (l *loginLimiter) get(key string, now time.Time) *loginAttempts {
	a := l.attempts[key]
	if a == nil || !now.Before(a.resetAt) {
		a = &loginAttempts{resetAt: now.Add(loginLimitWindow)}
		l.attempts[key] = a
	}
	return a
}
