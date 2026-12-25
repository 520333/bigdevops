package view_server

import (
	"regexp"
	"strings"
)

const redactedText = "***"

var (
	redactKeyBegin = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)
	redactKeyEnd   = regexp.MustCompile(`-----END [A-Z ]*PRIVATE KEY-----`)
	privateIP      = regexp.MustCompile(`\b(?:10\.\d{1,3}|192\.168|172\.(?:1[6-9]|2\d|3[01]))\.\d{1,3}\.\d{1,3}\b`)
	redactCard     = regexp.MustCompile(`\b\d(?:[ -]?\d){12,18}\b`)

	redactRules = []struct {
		re   *regexp.Regexp
		repl string
	}{
		// 地址里的账号密码：https://user:pass@host
		{regexp.MustCompile(`(://)[^/\s@]+@`), "${1}" + redactedText + "@"},
		{regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*["']?)(?:(?:bearer|basic|token)\s+)?[^\s"',]+`), "${1}" + redactedText},
		{regexp.MustCompile(`(?i)(\bbearer\s+)[\w.~+/=-]{8,}`), "${1}" + redactedText},
		// password=xxx、"token": "xxx"
		{regexp.MustCompile(`(?i)([\w.-]*(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key)[\w.-]*["']?\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\s,;&"']+)`), "${1}" + redactedText},
		// --password xxx
		{regexp.MustCompile(`(?i)(--?[\w-]*(?:password|passwd|secret|token|api-?key)\s+)(?:"[^"]*"|'[^']*'|[^\s"']+)`), "${1}" + redactedText},
		// docker login -p xxx、mysql -pxxx、sshpass -p xxx
		{regexp.MustCompile(`(\b(?:docker|podman|nerdctl|helm)\b.*\blogin\b.*\s-p[ =]?)(?:"[^"]*"|'[^']*'|[^\s"']+)`), "${1}" + redactedText},
		{regexp.MustCompile(`(\bmysql(?:dump|admin)?\b.*\s-p)(?:"[^"]*"|'[^']*'|[^\s"']+)`), "${1}" + redactedText},
		{regexp.MustCompile(`(\bsshpass\s+-p\s*)(?:"[^"]*"|'[^']*'|[^\s"']+)`), "${1}" + redactedText},
		{regexp.MustCompile(`(\bcurl\b.*\s(?:-u|--user)[ =]?)(?:"[^"]*"|'[^']*'|[^\s"']+)`), "${1}" + redactedText},
		// 有固定格式的令牌
		{regexp.MustCompile(`\beyJ[\w-]+\.[\w-]+\.[\w-]*|\b(?:AKIA|ASIA)[A-Z0-9]{16}\b|\bLTAI[A-Za-z0-9]{12,}\b|\bgh[pousr]_[A-Za-z0-9]{20,}|\bglpat-[\w-]{16,}|\bsk-[\w-]{20,}`), redactedText},
	}
)

// logRedactor 按行去掉日志里的密码、令牌、私钥和卡号。私钥跨多行，所以要记住状态
type logRedactor struct{ inKey bool }

func (r *logRedactor) redact(line string) string {
	if r.inKey {
		r.inKey = !redactKeyEnd.MatchString(line)
		return redactedText
	}
	if redactKeyBegin.MatchString(line) {
		r.inKey = !redactKeyEnd.MatchString(line)
		return redactedText
	}
	for _, rule := range redactRules {
		line = rule.re.ReplaceAllString(line, rule.repl)
	}
	return redactCard.ReplaceAllStringFunc(line, func(s string) string {
		if isCardNumber(s) {
			return redactedText
		}
		return s
	})
}

// isCardNumber 用 Luhn 校验区分卡号和普通长数字
func isCardNumber(s string) bool {
	s = strings.NewReplacer(" ", "", "-", "").Replace(s)
	sum := 0
	for i := range len(s) {
		n := int(s[len(s)-1-i] - '0')
		if i%2 == 1 {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
	}
	return sum > 0 && sum%10 == 0
}

// newInternalMasker 发给外部模型前，再隐藏内网 IP 和指定的内部域名。页面上显示的日志不做这一步，方便排查
func newInternalMasker(domains []string) func(string) string {
	var parts []string
	for _, d := range domains {
		if d = strings.Trim(strings.TrimSpace(d), "."); d != "" {
			parts = append(parts, regexp.QuoteMeta(d))
		}
	}
	var domainRe *regexp.Regexp
	if len(parts) > 0 {
		domainRe = regexp.MustCompile(`(?i)(?:[\w-]+\.)*(?:` + strings.Join(parts, "|") + `)\b`)
	}
	return func(s string) string {
		s = privateIP.ReplaceAllString(s, "[内网地址]")
		if domainRe != nil {
			s = domainRe.ReplaceAllString(s, "[内部域名]")
		}
		return s
	}
}
