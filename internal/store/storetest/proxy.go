package storetest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sena-1212/liftoff/internal/store"
)

// Proxy는 Store와 DB 사이의 TCP 프록시다. 이 프록시를 거친 연결만 끊거나 멈추게 한다.
type Proxy struct {
	upstream string

	mu       sync.Mutex
	state    proxyState
	resume   <-chan struct{}
	conns    map[net.Conn]struct{}
	rejected chan struct{}
	// loseIn은 응답을 버릴 커밋까지 남은 커밋 수다. 0이면 버리지 않는다.
	loseIn int
	lost   chan struct{}

	transactions atomic.Int64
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
	proxied, p := NewProxy(t, dsn)
	s, err := store.Open(context.Background(), proxied)
	if err != nil {
		t.Fatal(err)
	}
	// 멈춘 연결이 남아 있으면 풀을 닫는 데 오래 걸리므로 먼저 끊는다.
	t.Cleanup(func() { p.Cut(); s.Close() })
	return s, p
}

// NewProxy는 dsn의 DB 앞에 프록시를 두고, 그 프록시를 거치는 연결 문자열을 돌려준다.
func NewProxy(t *testing.T, dsn string) (string, *Proxy) {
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
	return u.String(), p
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

// LoseCommit은 지금부터 n번째 커밋이 DB에 반영된 뒤 그 응답만 버리고 연결을 끊는다. 응답을 버리면 돌려준 채널이 닫힌다.
func (p *Proxy) LoseCommit(n int) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loseIn, p.lost = n, make(chan struct{})
	return p.lost
}

// Transactions는 지금까지 끝난 트랜잭션 수다. 트랜잭션 밖의 문장 하나와 연결 하나도 하나로 센다.
func (p *Proxy) Transactions() int64 { return p.transactions.Load() }

// Connections는 지금 열린 연결 수다.
func (p *Proxy) Connections() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.conns) / 2
}

// idleMessage는 DB가 트랜잭션 밖에서 다음 요청을 기다린다고 알리는 메시지(ReadyForQuery)다.
var idleMessage = []byte("Z\x00\x00\x00\x05I")

// commitMessage는 pgx가 트랜잭션을 커밋할 때 보내는 메시지다.
var commitMessage = []byte("Q\x00\x00\x00\x0bcommit\x00")

// losesReply는 보낸 것이 응답을 버릴 커밋인지 본다.
func (p *Proxy) losesReply(sent []byte) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loseIn == 0 || !bytes.Contains(sent, commitMessage) {
		return false
	}
	p.loseIn--
	return p.loseIn == 0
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
	var dropReply atomic.Bool
	go func() {
		_, _ = io.Copy(commitWatcher{stallWriter{p, up}, &dropReply}, down)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(&replyWriter{stallWriter: stallWriter{p, down}, dropReply: &dropReply}, up)
		done <- struct{}{}
	}()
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

// commitWatcher는 DB로 보내는 것 가운데 응답을 버릴 커밋을 찾는다.
type commitWatcher struct {
	stallWriter
	dropReply *atomic.Bool
}

func (w commitWatcher) Write(b []byte) (int, error) {
	if w.p.losesReply(b) {
		w.dropReply.Store(true)
	}
	return w.stallWriter.Write(b)
}

// replyWriter는 끝난 트랜잭션을 세고, 버릴 응답이 오면 전달하지 않고 연결을 끝낸다. DB는 커밋한 뒤에 응답하므로 그 커밋은 반영돼 있다.
type replyWriter struct {
	stallWriter
	dropReply *atomic.Bool
	tail      []byte // 메시지가 나뉘어 올 때를 위해 남긴 앞부분
}

func (w *replyWriter) Write(b []byte) (int, error) {
	seen := append(w.tail, b...)
	w.p.transactions.Add(int64(bytes.Count(seen, idleMessage)))
	w.tail = bytes.Clone(seen[max(0, len(seen)-len(idleMessage)+1):])
	if w.dropReply.Load() {
		w.p.mu.Lock()
		defer w.p.mu.Unlock()
		close(w.p.lost)
		return 0, errors.New("the reply to the commit is lost")
	}
	return w.stallWriter.Write(b)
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
