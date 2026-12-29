package app

import (
	"context"
	"sync"
	"time"
)

const defaultPlaybackGrace = 200 * time.Millisecond

// playbackGate 协调在线播放与后台下载的网络优先级：
// 只要有在线播放拉片活跃（含短暂缓冲宽限期），后台下载工作协程自动让出网络带宽，
// 播放拉片结束后立即广播唤醒后台下载。
type playbackGate struct {
	mu     sync.Mutex
	active int
	gen    uint64
	idleCh chan struct{}
	timer  *time.Timer
	grace  time.Duration
}

func newPlaybackGate(grace time.Duration) *playbackGate {
	if grace < 0 {
		grace = 0
	}
	ch := make(chan struct{})
	close(ch)
	return &playbackGate{
		idleCh: ch,
		grace:  grace,
	}
}

// Enter 标记一次高优先级播放拉片开始；返回的 release 函数幂等且必须在结束时调用。
func (g *playbackGate) Enter() func() {
	if g == nil {
		return func() {}
	}
	g.mu.Lock()
	g.gen++
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
	if g.active == 0 {
		select {
		case <-g.idleCh:
			g.idleCh = make(chan struct{})
		default:
		}
	}
	g.active++
	g.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.active > 0 {
				g.active--
			}
			if g.active > 0 {
				return
			}
			g.gen++
			if g.grace <= 0 {
				if g.timer != nil {
					g.timer.Stop()
					g.timer = nil
				}
				g.signalIdleLocked()
				return
			}
			if g.timer != nil {
				g.timer.Stop()
			}
			gen := g.gen
			g.timer = time.AfterFunc(g.grace, func() {
				g.mu.Lock()
				defer g.mu.Unlock()
				if g.gen != gen {
					return
				}
				g.timer = nil
				if g.active == 0 {
					g.signalIdleLocked()
				}
			})
		})
	}
}

func (g *playbackGate) signalIdleLocked() {
	select {
	case <-g.idleCh:
	default:
		close(g.idleCh)
	}
}

// Active 非阻塞返回当前是否处于在线播放高优先级窗口（含宽限期）。
func (g *playbackGate) Active() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	ch := g.idleCh
	g.mu.Unlock()
	select {
	case <-ch:
		return false
	default:
		return true
	}
}

// Wait 在播放活跃期间阻塞后台下载请求，直到播放空闲或 ctx 取消。
func (g *playbackGate) Wait(ctx context.Context) error {
	if g == nil {
		return ctx.Err()
	}
	for {
		g.mu.Lock()
		ch := g.idleCh
		g.mu.Unlock()
		select {
		case <-ch:
			return ctx.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Close 清理宽限计时器并唤醒所有等待者。
func (g *playbackGate) Close() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.gen++
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
	g.active = 0
	g.signalIdleLocked()
	g.mu.Unlock()
}
