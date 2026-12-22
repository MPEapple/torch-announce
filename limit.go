package main

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// failLimiter 记录"令牌错了"的次数，超阈值就暂时拉黑来源。
// 令牌本身是 48 位十六进制，猜不中；但把猜的通道堵死比赌运气强，
// 也顺手挡住拿脚本刷 /admin/api/* 试探的请求。
type failLimiter struct {
	mu     sync.Mutex
	events map[string][]time.Time
	max    int
	window time.Duration
	now    func() time.Time
}

func newFailLimiter(max int, window time.Duration) *failLimiter {
	return &failLimiter{
		events: make(map[string][]time.Time),
		max:    max,
		window: window,
		now:    time.Now,
	}
}

// prune 丢掉窗口外的事件。窗口内没有事件时把 key 删掉，
// 否则被扫过的 IP 会永久留在 map 里，长时间跑下来就是内存泄漏。
func (l *failLimiter) prune(key string) []time.Time {
	cut := l.now().Add(-l.window)
	kept := l.events[key][:0]
	for _, t := range l.events[key] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.events, key)
		return nil
	}
	l.events[key] = kept
	return kept
}

func (l *failLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events[key] = append(l.prune(key), l.now())
}

func (l *failLimiter) blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.prune(key)) >= l.max
}

func (l *failLimiter) clear(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.events, key)
}

// clientIP 取来源地址。只有当直连方是自己人（回环/内网，也就是同机的 Nginx、
// 容器网络里的隧道）时才采用 X-Forwarded-For：服务直接暴露公网时任何人都能
// 伪造这个头，信它等于把限速关掉。
func clientIP(r *http.Request) string {
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		peer = host
	}
	if !trustedProxy(peer) {
		return peer
	}
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		if i := strings.IndexByte(fwd, ','); i >= 0 {
			fwd = fwd[:i]
		}
		if ip := strings.TrimSpace(fwd); ip != "" {
			return ip
		}
	}
	return peer
}

// trustedProxy 判断直连方是不是本机/内网的代理。
func trustedProxy(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// limiter 惰性初始化：测试里直接构造 Server 字面量时也不会因为少填字段而崩。
func (s *Server) limiter() *failLimiter {
	s.abuseOnce.Do(func() {
		if s.abuse == nil {
			s.abuse = newFailLimiter(maxAuthFails, authFailWindow)
		}
	})
	return s.abuse
}

const (
	maxAuthFails   = 10
	authFailWindow = 5 * time.Minute
)
