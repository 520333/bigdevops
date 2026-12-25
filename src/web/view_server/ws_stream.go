package view_server

import (
	"bytes"
	"context"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

// 网关默认 60 秒没有数据就会断开连接，要比它短
var wsPingInterval = 20 * time.Second

// keepWsAlive 定时发心跳，浏览器会自动回复，终端或日志长时间没有内容时也不会被网关断开
func keepWsAlive(ctx context.Context, conn *websocket.Conn) {
	ticker := time.NewTicker(wsPingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// 失败不用处理：连接断开时读取的一方会收到错误并退出
			_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
		}
	}
}

// wsTextWriter 把字节流写成 WebSocket 文本。文本里有不合法的 UTF-8 时浏览器会直接断开连接，
// 所以被截断的中文留到下一次再发，其他不合法的字节（例如 cat 二进制文件）换成占位符
type wsTextWriter struct {
	conn *websocket.Conn
	rest []byte
}

func (w *wsTextWriter) Write(p []byte) (int, error) {
	data := append(w.rest, p...)
	keep := incompleteRune(data)
	w.rest = append([]byte(nil), data[len(data)-keep:]...)
	if data = data[:len(data)-keep]; len(data) == 0 {
		return len(p), nil
	}
	if err := w.conn.WriteMessage(websocket.TextMessage, bytes.ToValidUTF8(data, []byte("\uFFFD"))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// incompleteRune 末尾没有接收完整的字符占几个字节
func incompleteRune(b []byte) int {
	for i := 1; i < utf8.UTFMax && i <= len(b); i++ {
		if tail := b[len(b)-i:]; utf8.RuneStart(tail[0]) {
			if !utf8.FullRune(tail) {
				return i
			}
			return 0
		}
	}
	return 0
}
