package zonewrite

import (
	"context"
	"sync"
)

// contentReadGuard 让打包中的单文件读取与 GC 互斥。等待支持取消，已等待的
// GC 优先于后来读取；正常上传不获取此锁。零值可用，所有状态由 mu 保护。
type contentReadGuard struct {
	mu      sync.Mutex
	readers int
	waiting int
	writer  bool
	changed chan struct{}
}

func (g *contentReadGuard) notify() {
	if g.changed != nil {
		close(g.changed)
	}
	g.changed = make(chan struct{})
}

func (g *contentReadGuard) acquire(ctx context.Context, exclusive bool) (func(), error) {
	g.mu.Lock()
	if g.changed == nil {
		g.changed = make(chan struct{})
	}
	if exclusive {
		g.waiting++
	}
	for {
		if err := ctx.Err(); err != nil {
			if exclusive {
				g.waiting--
				g.notify()
			}
			g.mu.Unlock()
			return nil, err
		}
		if !g.writer && (exclusive && g.readers == 0 || !exclusive && g.waiting == 0) {
			if exclusive {
				g.waiting--
				g.writer = true
			} else {
				g.readers++
			}
			g.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					g.mu.Lock()
					defer g.mu.Unlock()
					if exclusive {
						g.writer = false
					} else {
						g.readers--
					}
					g.notify()
				})
			}, nil
		}
		changed := g.changed
		g.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-changed:
		}
		g.mu.Lock()
	}
}

// AcquireContentRead 保护一次内容定位与读取。调用方必须在此保护内重新解析
// 分段并在读取结束或失败时释放，不得跨文件复用旧位置或持有文件树/写入锁。
func (s *Service) AcquireContentRead(ctx context.Context) (release func(), err error) {
	return s.contentReads.acquire(ctx, false)
}
