package view_server

import (
	"strings"
	"testing"
)

func TestShellQuote(t *testing.T) {
	if got := shellQuote("/tmp/a'; rm -rf /; '"); got != `'/tmp/a'\''; rm -rf /; '\'''` {
		t.Errorf("转义不对: %s", got)
	}
}

func TestPodFileText(t *testing.T) {
	if s, truncated, binary := podFileText([]byte("你好\n")); s != "你好\n" || truncated || binary {
		t.Error("普通文本", s, truncated, binary)
	}
	if _, truncated, _ := podFileText(make([]byte, podFileReadLimit)); truncated {
		t.Error("刚好到上限的文件是完整的")
	}
	// 上限落在汉字中间
	s, truncated, binary := podFileText([]byte("a" + strings.Repeat("中", podFileReadLimit/3+1)))
	if !truncated || binary || !strings.HasSuffix(s, "中") {
		t.Error("超过上限", truncated, binary)
	}
	if _, _, binary := podFileText([]byte{0xff, 0xfe, 0x00}); !binary {
		t.Error("二进制文件没有识别出来")
	}
}

func TestMergeState(t *testing.T) {
	for _, c := range []struct {
		conflict     bool
		status, want string
	}{{true, "", "conflict"}, {false, "conflict", "conflict"}, {false, "mergeable", "ok"}, {false, "checking", "unknown"}, {false, "", "unknown"}} {
		if got := gitlabMergeState(c.conflict, c.status); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}
