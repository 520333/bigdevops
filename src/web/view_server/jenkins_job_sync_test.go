package view_server

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestJobSyncGroup(t *testing.T) {
	g := &jobSyncGroup{running: map[uint]*jobSyncCall{}, finished: map[uint]time.Time{}}
	var runs atomic.Int32
	release := make(chan struct{})
	slow := func(context.Context) error { runs.Add(1); <-release; return errors.New("失败") }

	first := g.start(1, time.Minute, slow)
	for i := 0; i < 20; i++ {
		if g.start(1, 0, slow) != first {
			t.Fatal("同步未结束时应复用同一个")
		}
	}
	other := g.start(2, time.Minute, func(context.Context) error { return nil })
	if other == first || other.wait(context.Background()) != nil {
		t.Fatal("不同实例应各自同步")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if !errors.Is(first.wait(canceled), context.Canceled) {
		t.Fatal("请求取消后应立即返回")
	}
	close(release)
	if err := first.wait(context.Background()); err == nil || err.Error() != "失败" {
		t.Fatalf("应返回同步错误，得到 %v", err)
	}
	if runs.Load() != 1 {
		t.Fatalf("应只执行 1 次，实际 %d", runs.Load())
	}
	if call := g.start(1, time.Minute, slow); call != nil || call.wait(context.Background()) != nil {
		t.Fatal("间隔内不应再次自动同步")
	}
	if g.start(1, 0, func(context.Context) error { panic("x") }).wait(context.Background()) == nil {
		t.Fatal("手动同步不受间隔限制，异常应转为错误")
	}
	if g.start(1, 0, func(context.Context) error { return nil }).wait(context.Background()) != nil {
		t.Fatal("异常后应能再次同步")
	}
}
