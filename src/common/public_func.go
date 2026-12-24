package common

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/disk"
	"github.com/shirou/gopsutil/v3/host"
	"github.com/shirou/gopsutil/v3/mem"
	"k8s.io/client-go/kubernetes"
	restclient "k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	metricsClientSet "k8s.io/metrics/pkg/client/clientset/versioned"
)

// NodeInfo 自定义一个结构体，只保留你业务真正需要的字段
type NodeInfo struct {
	OSName    string // 操作系统名称 (如: ubuntu 22.04)
	MachineID string // 机器唯一UUID
	CPUCore   int32  // CPU 逻辑核数(线程数)
	MemTotal  uint64 // 物理内存总大小 (单位: Bytes)
	DiskTotal uint64 // 根目录磁盘总大小 (单位: Bytes)
}

func GetLocalIP() string {
	conn, err := net.Dial("udp", "8.8.8.8:53")
	if err != nil {
		fmt.Printf("get local addr err:%v\n", err)
		return ""
	} else {
		localIp := strings.Split(conn.LocalAddr().String(), ":")[0]
		_ = conn.Close()
		return localIp
	}
}

func GetHostName() string {
	nodeName := os.Getenv("MY_NODE_NAME")
	if nodeName == "" {
		nodeName, _ = os.Hostname()
	}
	return nodeName

}

func GetNodeInfo() *NodeInfo {
	info := &NodeInfo{}

	// 1. 获取主机信息 (OS名称, SN)
	if h, err := host.Info(); err == nil {
		info.OSName = h.Platform + " " + h.PlatformVersion
		info.MachineID = h.HostID
	}

	// 2. 获取 CPU 逻辑核数 (Threads)
	if cores, err := cpu.Counts(true); err == nil {
		info.CPUCore = int32(cores)
	}

	// 3. 获取物理内存总容量 (Bytes)
	if v, err := mem.VirtualMemory(); err == nil {
		info.MemTotal = v.Total
	}

	// 4. 获取磁盘总容量 (Bytes)
	// 优先尝试获取根目录 "/", 如果失败(例如在Windows下)则尝试 "C:"
	d, err := disk.Usage("/")
	if err != nil {
		d, _ = disk.Usage("C:")
	}
	if d != nil {
		info.DiskTotal = d.Total
	}

	return info
}

func WriteFileWithString(filePath string, content string) error {
	return os.WriteFile(filePath, []byte(content), 0644)
}

func ReadFile(path string) (string, error) {
	res, err := os.ReadFile(path)
	return string(res), err
}

func GetDayAgoDate(num int) string {
	return time.Now().Add(time.Duration(num) * time.Hour * 24).Format("2006-01-02")
}

func GenJsonString(str string) string {
	data, _ := json.Marshal(str)
	return string(data)
}

// ParseHttpURL 解析 http/https 地址，必须带主机名
func ParseHttpURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("地址要以 http:// 或 https:// 开头，并包含主机名")
	}
	return u, nil
}

func GenKvStringByMap(m map[string]string) string {
	res := ""
	for k, v := range m {
		res = fmt.Sprintf("%s %s=%s", res, k, v)
	}
	return res
}

func GenMapByKvString(kvs []string) map[string]string {
	m := map[string]string{}
	for _, kv := range kvs {
		// 只按第一个等号切分，值里可以再有等号
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		m[k] = v
	}
	return m
}

func GentStringArrayByMap(m map[string]string) []string {
	res := []string{}
	for k, v := range m {
		res = append(res, fmt.Sprintf("%s=%s", k, v))
	}
	return res
}

func GentStringArrayByChangeLine(text string) []string {
	res := []string{}
	lines := strings.Split(text, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		res = append(res, line)
	}

	return res
}

func TimeFormat(t time.Time) string {
	return t.Format("2006-01-02 15:04:05")
}

func TimeNowString() string {
	return TimeFormat(time.Now())
}

// GenTimeoutContext 超时控制
func GenTimeoutContext(tw int) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), time.Duration(tw)*time.Second)
}

func GenK8sClientSetByKubeconfigContent(c string, timeoutSeconds int) (*restclient.Config, *kubernetes.Clientset, *metricsClientSet.Clientset, error) {
	kConfig, err := clientcmd.RESTConfigFromKubeConfig([]byte(c))
	if err != nil {
		return nil, nil, nil, err
	}
	if timeoutSeconds > 0 {
		kConfig.Timeout = time.Duration(timeoutSeconds) * time.Second
	}
	clientSet, err := kubernetes.NewForConfig(kConfig)
	if err != nil {
		return nil, nil, nil, err
	}
	mClientSet, _ := metricsClientSet.NewForConfig(kConfig)
	return kConfig, clientSet, mClientSet, nil
}

// NormalizeIP 规范化 IP 展示格式（转本地 IPv6 回环为 127.0.0.1，去除 IPv6 映射 IPv4 的前缀 ::ffff:）
func NormalizeIP(ip string) string {
	ip = strings.TrimSpace(ip)
	if ip == "::1" || ip == "0:0:0:0:0:0:0:1" || ip == "[::1]" {
		return "127.0.0.1"
	}
	if strings.HasPrefix(ip, "::ffff:") {
		return strings.TrimPrefix(ip, "::ffff:")
	}
	return ip
}

// GetRealClientIP 获取客户端真实 IP
func GetRealClientIP(c *gin.Context) string {
	// 1. 优先获取反向代理/网关头 X-Forwarded-For
	xForwardedFor := c.Request.Header.Get("X-Forwarded-For")
	if xForwardedFor != "" {
		parts := strings.Split(xForwardedFor, ",")
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part != "" && part != "unknown" {
				return NormalizeIP(part)
			}
		}
	}

	// 2. 其次尝试 X-Real-IP
	xRealIP := c.Request.Header.Get("X-Real-IP")
	if xRealIP != "" && xRealIP != "unknown" {
		return NormalizeIP(xRealIP)
	}

	// 3. 再次获取 Gin 封装的 ClientIP
	clientIP := c.ClientIP()
	if clientIP != "" && clientIP != "unknown" {
		return NormalizeIP(clientIP)
	}

	// 4. 最后兜底 RemoteAddr
	remoteIP, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	if err == nil && remoteIP != "" {
		return NormalizeIP(remoteIP)
	}

	return NormalizeIP(c.Request.RemoteAddr)
}

// ParseUserAgent 解析 User-Agent 请求头，返回浏览器和操作系统
func ParseUserAgent(ua string) (browser string, os string) {
	if ua == "" {
		return "未知浏览器", "未知系统"
	}

	// 操作系统判断（注意：iPhone/iPad 的 UA 通常包含 "like Mac OS X"，因此 iOS 必须优先于 macOS 匹配！）
	if strings.Contains(ua, "iPhone") {
		os = "iOS (iPhone)"
	} else if strings.Contains(ua, "iPad") {
		os = "iOS (iPad)"
	} else if strings.Contains(ua, "Android") {
		os = "Android"
	} else if strings.Contains(ua, "Windows") {
		os = "Windows"
	} else if strings.Contains(ua, "Macintosh") || strings.Contains(ua, "Mac OS") {
		os = "macOS"
	} else if strings.Contains(ua, "Linux") {
		os = "Linux"
	} else {
		os = "其他系统"
	}

	// 浏览器判断（注意优先级：Edg 包含 Chrome，Chrome 包含 Safari）
	if strings.Contains(ua, "Edg/") || strings.Contains(ua, "Edge/") || strings.Contains(ua, "EdgiOS/") {
		browser = "Edge"
	} else if strings.Contains(ua, "MicroMessenger") {
		browser = "微信浏览器"
	} else if strings.Contains(ua, "CriOS/") || strings.Contains(ua, "Chrome/") {
		browser = "Chrome"
	} else if strings.Contains(ua, "FxiOS/") || strings.Contains(ua, "Firefox/") {
		browser = "Firefox"
	} else if strings.Contains(ua, "Safari/") || strings.Contains(ua, "Mobile/") {
		browser = "Safari"
	} else if strings.Contains(ua, "Postman") {
		browser = "Postman"
	} else if strings.Contains(ua, "curl") {
		browser = "cURL"
	} else {
		browser = "其他浏览器"
	}

	return browser, os
}
