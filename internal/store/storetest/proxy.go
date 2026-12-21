package storetest

import (
	"context"
	"io"
	"net"
	"net/url"
	"sync"
	"testing"

	"github.com/sena-1212/liftoff/internal/store"
)

// Proxy는 Store와 DB 사이의 TCP 프록시다. 이 Store의 연결만 끊거나 멈추게 한다.
type Proxy struct {
	upstream string

	mu       sync.Mutex
	state    proxyState
	resume   <-chan struct{}
	conns    map[net.Conn]struct{}
	rejected chan struct{}
}

type proxyState int

const (
	proxyForward proxyState = iota
	proxyCut
	proxyStalled
)

// OpenProxied는 dsn의 DB에 프록시를 거쳐 연결한 Store를 연다. 스키마는 New가 만든 것을 쓴다.
func OpenProxied(t *testing.T, dsn string) (*store.Store, *Proxy) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	p := &Proxy{upstream: u.Host, conns: map[net.Conn]struct{}{}}
	go p.serve(ln)
	u.Host = ln.Addr().String()
	s, err := store.Open(context.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	// 멈춘 연결이 남아 있으면 풀을 닫는 데 오래 걸리므로 먼저 끊는다.
	t.Cleanup(func() { p.Cut(); s.Close() })
	return s, p
}

// Cut은 열린 연결을 끊고 새 연결도 받자마자 끊는다.
func (p *Proxy) Cut() { p.set(proxyCut, true) }

// Rejected는 Cut 뒤 첫 새 연결을 거절하면 닫힌다.
func (p *Proxy) Rejected() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rejected
}

// Stall은 연결을 열어 둔 채 아무것도 전달하지 않는다. 새 연결도 같다.
func (p *Proxy) Stall() { p.set(proxyStalled, false) }

// PauseUntil은 resume이 닫힐 때까지 양방향 전송을 보류한다. Stall과 달리 받은 내용을 그대로 이어 보낸다.
func (p *Proxy) PauseUntil(resume <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resume = resume
}

// Restore는 새 연결을 다시 전달한다. 멈췄던 연결은 내용을 잃었으므로 끊는다.
func (p *Proxy) Restore() { p.set(proxyForward, true) }

func (p *Proxy) set(state proxyState, closeOpen bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state = state
	p.resume = nil
	if state == proxyCut {
		p.rejected = make(chan struct{})
	}
	if closeOpen {
		for c := range p.conns {
			_ = c.Close()
		}
		clear(p.conns)
	}
}

func (p *Proxy) serve(ln net.Listener) {
	for {
		down, err := ln.Accept()
		if err != nil {
			return
		}
		go p.handle(down)
	}
}

func (p *Proxy) handle(down net.Conn) {
	defer down.Close()
	up, err := net.Dial("tcp", p.upstream)
	if err != nil {
		return
	}
	defer up.Close()
	if !p.add(down, up) {
		return
	}
	done := make(chan struct{}, 2)
	for _, pair := range [][2]net.Conn{{up, down}, {down, up}} {
		go func() {
			_, _ = io.Copy(stallWriter{p, pair[0]}, pair[1])
			done <- struct{}{}
		}()
	}
	<-done // 한쪽이 끝나면 둘 다 닫는다
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.conns, down)
	delete(p.conns, up)
}

func (p *Proxy) add(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == proxyCut {
		select {
		case <-p.rejected:
		default:
			close(p.rejected)
		}
		return false
	}
	for _, c := range conns {
		p.conns[c] = struct{}{}
	}
	return true
}

// stallWriter는 Stall 동안에는 받은 것을 버리고, PauseUntil 동안에는 전송을 기다린다.
type stallWriter struct {
	p   *Proxy
	dst net.Conn
}

func (w stallWriter) Write(b []byte) (int, error) {
	w.p.mu.Lock()
	stalled := w.p.state == proxyStalled
	resume := w.p.resume
	w.p.mu.Unlock()
	if stalled {
		return len(b), nil
	}
	if resume != nil {
		<-resume
	}
	return w.dst.Write(b)
}
