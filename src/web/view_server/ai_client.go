package view_server

import (
	"bigdevops/src/config"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	aiDefaultTimeout   = 60
	aiMaxTimeout       = 300
	aiDefaultMaxInput  = 30000
	aiDefaultMaxTokens = 4096
)

// aiError 可以直接显示给用户的错误，detail 只写日志
type aiError struct{ msg, detail string }

func (e *aiError) Error() string { return e.msg + " " + e.detail }

// checkAIConfig 检查配置并补上默认值，返回新的一份，不改原配置
func checkAIConfig(c *config.AIConfig) (*config.AIConfig, error) {
	if c == nil || !c.Enable {
		return nil, &aiError{msg: "AI 分析没有开启，请联系管理员在 server.yml 的 ai 中配置"}
	}
	cfg := *c
	if cfg.BaseURL == "" || cfg.APIKey == "" || cfg.Model == "" {
		return nil, &aiError{msg: "AI 配置不完整：base_url、api_key、model 都要填写"}
	}
	if u, err := url.Parse(cfg.BaseURL); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, &aiError{msg: "AI 配置有误：base_url 要以 http:// 或 https:// 开头"}
	}
	if _, err := aiProxy(cfg.Proxy); err != nil {
		return nil, err
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = aiDefaultTimeout
	}
	cfg.TimeoutSeconds = min(cfg.TimeoutSeconds, aiMaxTimeout)
	if cfg.MaxInputChars <= 0 {
		cfg.MaxInputChars = aiDefaultMaxInput
	}
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = aiDefaultMaxTokens
	}
	return &cfg, nil
}

// aiProxy 解析代理地址，不填时返回 nil，表示直连
func aiProxy(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err == nil && u.Host != "" {
		switch u.Scheme {
		case "http", "https", "socks5", "socks5h":
			return u, nil
		}
	}
	// 不带上原始错误，里面可能有代理密码
	return nil, &aiError{msg: "AI 配置有误：proxy 要以 http://、https://、socks5:// 或 socks5h:// 开头"}
}

// askAI 调用兼容 OpenAI 格式的接口，返回模型回复的文本。cfg 要先经过 checkAIConfig
func askAI(ctx context.Context, cfg *config.AIConfig, system, user string) (string, error) {
	proxy, err := aiProxy(cfg.Proxy)
	if err != nil {
		return "", err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if proxy != nil {
		transport.Proxy = http.ProxyURL(proxy)
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	body := map[string]any{
		"model":      cfg.Model,
		"max_tokens": cfg.MaxTokens,
		"messages":   []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}},
	}
	if cfg.Temperature != nil {
		body["temperature"] = *cfg.Temperature
	}
	status, data, err := postAI(ctx, client, cfg, body)
	// 有些新模型只认 max_completion_tokens
	if err == nil && status == http.StatusBadRequest && bytes.Contains(data, []byte("max_completion_tokens")) {
		delete(body, "max_tokens")
		body["max_completion_tokens"] = cfg.MaxTokens
		status, data, err = postAI(ctx, client, cfg, body)
	}
	if err != nil {
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
			return "", &aiError{"AI 接口超时，请稍后重试，或调大 timeout_seconds", err.Error()}
		}
		return "", &aiError{"连接 AI 接口失败，请检查 base_url 和代理配置", err.Error()}
	}
	if status != http.StatusOK {
		msg := fmt.Sprintf("AI 接口返回错误（HTTP %d）", status)
		switch status {
		case http.StatusUnauthorized, http.StatusForbidden:
			msg += "，请检查 api_key 是否有效、有没有该模型的权限"
		case http.StatusNotFound:
			msg += "，请检查 base_url 和 model"
		case http.StatusTooManyRequests:
			msg += "，请求太频繁或额度已用完"
		case http.StatusBadRequest:
			msg += "，请检查 model、temperature、max_tokens 是否被该模型支持"
		}
		detail := strings.ReplaceAll(string(data[:min(len(data), 1000)]), cfg.APIKey, redactedText)
		return "", &aiError{msg, detail}
	}
	var resp struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &resp); err != nil || len(resp.Choices) == 0 {
		return "", &aiError{"AI 接口返回的格式不对，请确认它兼容 OpenAI 的 /chat/completions", fmt.Sprint(err)}
	}
	if resp.Choices[0].FinishReason == "length" {
		return "", &aiError{msg: "AI 的回复被截断，请调大 max_tokens"}
	}
	return resp.Choices[0].Message.Content, nil
}

func postAI(ctx context.Context, client *http.Client, cfg *config.AIConfig, body any) (int, []byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	endpoint := strings.TrimRight(cfg.BaseURL, "/")
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, data, err
}
