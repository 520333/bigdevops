package view_server

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"
)

const (
	jenkinsJobSyncInterval = time.Minute     // 打开列表时自动同步的最短间隔
	jenkinsJobSyncTimeout  = 5 * time.Minute // 单次同步的最长时间
)

var jenkinsJobSync = &jobSyncGroup{running: map[uint]*jobSyncCall{}, finished: map[uint]time.Time{}}

// jobSyncGroup 保证同一个 Jenkins 实例同时只有一个同步在执行
type jobSyncGroup struct {
	mu       sync.Mutex
	running  map[uint]*jobSyncCall
	finished map[uint]time.Time
}

type jobSyncCall struct {
	done chan struct{}
	err  error
}

// start 在后台开始同步。已有同步在执行时返回那一个；距离上次结束不足 interval 时不执行，返回 nil
func (g *jobSyncGroup) start(instanceID uint, interval time.Duration, run func(ctx context.Context) error) *jobSyncCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	if call := g.running[instanceID]; call != nil {
		return call
	}
	if time.Since(g.finished[instanceID]) < interval {
		return nil
	}
	call := &jobSyncCall{done: make(chan struct{})}
	g.running[instanceID] = call
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), jenkinsJobSyncTimeout)
		defer cancel()
		defer func() {
			if r := recover(); r != nil {
				call.err = fmt.Errorf("同步异常中断: %v", r)
			}
			if call.err != nil {
				zap.L().Error("同步 Jenkins 任务失败", zap.Uint("instanceId", instanceID), zap.Error(call.err))
			}
			g.mu.Lock()
			delete(g.running, instanceID)
			g.finished[instanceID] = time.Now()
			g.mu.Unlock()
			close(call.done)
		}()
		call.err = run(ctx)
	}()
	return call
}

// wait 等待同步结束。请求取消时不再等待，同步仍会继续
func (c *jobSyncCall) wait(ctx context.Context) error {
	if c == nil {
		return nil
	}
	select {
	case <-c.done:
		return c.err
	case <-ctx.Done():
		return ctx.Err()
	}
}
