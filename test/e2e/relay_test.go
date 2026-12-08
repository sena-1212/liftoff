//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// relay는 에이전트와 서버 사이에 두는 HTTP 중계기다. 연결을 끊거나, 특정 명령이 담긴 전달 응답을 붙잡거나,
// 붙잡은 응답을 나중 요청에 대신 돌려준다.
type relay struct {
	url string

	mu       sync.Mutex
	upstream string
	cut      bool
	capture  string // 이 종류의 명령이 담긴 전달(poll) 응답을 붙잡는다
	captured []byte // 붙잡은 응답 본문
	replay   bool   // 다음 전달 요청에 붙잡은 응답을 돌려준다
	held     chan struct{}
}

func newRelay(t *testing.T, upstream string) *relay {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &relay{url: "http://" + listener.Addr().String(), upstream: upstream, held: make(chan struct{})}
	srv := &http.Server{Handler: r}
	go srv.Serve(listener)
	t.Cleanup(func() {
		r.mu.Lock()
		select {
		case <-r.held:
		default:
			close(r.held)
		}
		r.mu.Unlock()
		srv.Close()
	})
	return r
}

func (r *relay) setUpstream(url string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.upstream = url
}

// disconnect는 에이전트와 서버의 연결을 끊는다. 그동안의 요청은 응답 없이 닫힌다.
func (r *relay) disconnect() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = true
}

func (r *relay) reconnect() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = false
}

// captureNext는 kind 명령이 담긴 다음 전달 응답을 붙잡게 한다. 붙잡힌 응답은 에이전트에 가지 않는다.
func (r *relay) captureNext(kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.capture, r.captured = kind, nil
}

// hasCaptured는 응답을 붙잡았는지다.
func (r *relay) hasCaptured() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.captured != nil
}

// replayNext는 다음 전달 요청에 붙잡은 응답을 돌려주게 한다.
func (r *relay) replayNext() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replay = true
}

func (r *relay) replayed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.replay
}

func drop(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			conn.Close()
		}
	}
}

func (r *relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	isPoll := strings.HasSuffix(req.URL.Path, "/poll")
	r.mu.Lock()
	cut, upstream := r.cut, r.upstream
	var replay []byte
	if isPoll && r.replay && r.captured != nil {
		replay, r.replay = r.captured, false
	}
	r.mu.Unlock()

	if cut {
		drop(w)
		return
	}
	if replay != nil {
		w.Header().Set("Content-Type", "application/json")
		w.Write(replay)
		return
	}
	body, _ := io.ReadAll(req.Body)
	out, err := http.NewRequestWithContext(req.Context(), req.Method, upstream+req.URL.Path, bytes.NewReader(body))
	if err != nil {
		drop(w)
		return
	}
	out.Header = req.Header.Clone()
	resp, err := http.DefaultClient.Do(out)
	if err != nil {
		drop(w)
		return
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)

	if isPoll && resp.StatusCode == http.StatusOK {
		var parsed struct {
			Commands []struct {
				Kind string `json:"kind"`
			} `json:"commands"`
		}
		json.Unmarshal(data, &parsed)
		r.mu.Lock()
		capture := false
		for _, c := range parsed.Commands {
			if r.capture != "" && c.Kind == r.capture {
				capture = true
			}
		}
		if capture {
			r.captured, r.capture = data, ""
		}
		held := r.held
		r.mu.Unlock()
		if capture {
			// 응답을 주지 않고 붙잡아 둔다. 에이전트가 끊거나 시험이 끝날 때까지다.
			select {
			case <-req.Context().Done():
			case <-held:
			}
			drop(w)
			return
		}
	}
	// 응답을 받은 뒤에 끊겼으면 돌려주지 않는다.
	r.mu.Lock()
	cut = r.cut
	r.mu.Unlock()
	if cut {
		drop(w)
		return
	}
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	w.Write(data)
}
