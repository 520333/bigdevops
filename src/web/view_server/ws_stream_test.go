package view_server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
)

func wsPair(t *testing.T, serve func(conn *websocket.Conn)) *websocket.Conn {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		conn, err := podExecUpgrader.Upgrade(w, q, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		serve(conn)
	}))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	return conn
}

func TestWsTextIsAlwaysValidUTF8(t *testing.T) {
	const text = "日志abc中文😀end\n"
	for size := 1; size <= 5; size++ {
		conn := wsPair(t, func(conn *websocket.Conn) {
			w := &wsTextWriter{conn: conn}
			for b := []byte(text); len(b) > 0; {
				n := min(size, len(b))
				if got, err := w.Write(b[:n]); got != n || err != nil {
					t.Errorf("写入 %d %v", got, err)
				}
				b = b[n:]
			}
			_, _ = w.Write([]byte{0xff, 0x80, 'x'}) // 二进制内容
		})
		var all strings.Builder
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				break
			}
			if !utf8.Valid(msg) {
				t.Errorf("每次 %d 字节时发出了不合法的文本 %q", size, msg)
			}
			all.Write(msg)
		}
		if all.String() != text+"\uFFFDx" {
			t.Errorf("每次 %d 字节: %q", size, all.String())
		}
	}
}

func TestWsPingWhenIdle(t *testing.T) {
	old := wsPingInterval
	wsPingInterval = 20 * time.Millisecond
	defer func() { wsPingInterval = old }()
	stop := make(chan struct{})
	conn := wsPair(t, func(conn *websocket.Conn) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go keepWsAlive(ctx, conn)
		<-stop
	})
	pings := 0
	conn.SetPingHandler(func(string) error {
		if pings++; pings == 3 {
			close(stop)
		}
		return nil
	})
	_, _, _ = conn.ReadMessage()
	if pings < 3 {
		t.Errorf("空闲时只收到 %d 次心跳", pings)
	}
}

func TestTerminalStopsWhenBrowserLeaves(t *testing.T) {
	done := make(chan error, 1)
	conn := wsPair(t, func(conn *websocket.Conn) {
		ctx, cancel := context.WithCancel(context.Background())
		s := newTerminalSession(ctx, cancel, conn)
		next := make(chan *remotecommand.TerminalSize, 1)
		go func() { next <- s.Next() }()
		_, err := io.Copy(io.Discard, struct{ io.Reader }{s})
		<-ctx.Done()
		if size := <-next; size != nil {
			t.Errorf("应结束等待窗口大小: %v", size)
		}
		done <- err
	})
	conn.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Error("应返回连接断开的错误")
		}
	case <-time.After(3 * time.Second):
		t.Error("浏览器断开后终端没有结束")
	}
}

func TestIsShellExit(t *testing.T) {
	if !isShellExit(utilexec.CodeExitError{Err: io.EOF, Code: 130}) {
		t.Error("exit 带非 0 退出码应算正常结束")
	}
	if isShellExit(io.ErrUnexpectedEOF) {
		t.Error("连接中断不是正常结束")
	}
}

func TestTerminalScript(t *testing.T) {
	ran := false
	for _, name := range []string{"sh", "dash"} {
		sh, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		ran = true
		run := func(script string) string {
			cmd := exec.Command(sh, "-c", script)
			cmd.Stdin = strings.NewReader("echo ok-$TERM\n")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Errorf("%s: 终端没有启动: %v %s", name, err, out)
			}
			return string(out)
		}
		// 把 bash 换成不存在的名字，模拟只有 sh 的容器
		missing := func(shell string) string {
			return strings.NewReplacer("bash", "no-such-shell").Replace(terminalScript(shell))
		}
		for _, script := range []string{terminalScript(""), terminalScript("sh"), terminalScript("bash"), missing("")} {
			if out := run(script); strings.TrimSpace(out) != "ok-xterm-256color" {
				t.Errorf("%s: %q 输出 %q", name, script, out)
			}
		}
		if out := run(missing("bash")); !strings.Contains(out, "已改用 sh") || !strings.Contains(out, "ok-xterm-256color") {
			t.Errorf("%s: 指定的 Shell 不存在时应提示并改用 sh: %q", name, out)
		}
	}
	if !ran {
		t.Skip("本机没有 sh")
	}
	if s := terminalScript("x; rm -rf /"); s != terminalScript("") {
		t.Errorf("不认识的 Shell 应按自动探测处理: %s", s)
	}
}
