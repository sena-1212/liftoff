//go:build e2e

package e2e

import (
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"
	"time"
)

// 로드 밸런서의 상태 확인. 두 번 이어서 실패하면 그 서버를 뺀다.
const (
	balancerCheckEvery = 100 * time.Millisecond
	balancerFailures   = 2
)

// balancer는 운영의 로드 밸런서처럼 /readyz가 200인 서버에 요청을 번갈아 보내고, 연결을 재사용하고, 보내지 못한 요청은 502로 답한다.
// 한 명령의 허락과 결과는 늘 서로 다른 서버로 보낸다.
type balancer struct {
	url   string
	proxy *httputil.ReverseProxy

	mu       sync.Mutex
	backends []*backend
	next     int
	commands map[string]string // 명령 ID → 그 명령의 앞 요청을 받은 서버
	routed   []routed
	failed   []string
}

type backend struct {
	url      string
	ready    bool
	failures int
}

// routed는 서버 하나가 받은 요청이다.
type routed struct {
	server, path string
	at           time.Time
}

func newBalancer(t *testing.T, servers []*server) *balancer {
	t.Helper()
	b := &balancer{commands: map[string]string{}}
	b.setServers(servers)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 50
	b.proxy = &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			to, _ := url.Parse(b.pick(r.In.URL.Path))
			r.SetURL(to)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			b.mu.Lock()
			b.failed = append(b.failed, r.Method+" "+r.URL.Path+": "+err.Error())
			b.mu.Unlock()
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b.url = "http://" + listener.Addr().String()
	srv := &http.Server{Handler: b.proxy}
	go srv.Serve(listener)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		for {
			b.check(client)
			select {
			case <-stop:
				return
			case <-time.After(balancerCheckEvery):
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
		srv.Close()
		transport.CloseIdleConnections()
	})
	return b
}

// balance는 시험의 요청과 에이전트의 연결을 서버 모두 앞에 둔 로드 밸런서로 보낸다.
func (s *system) balance() *balancer {
	s.t.Helper()
	b := newBalancer(s.t, s.servers)
	s.serverURL = b.url
	s.relay.setUpstream(b.url)
	return b
}

// setServers는 서버 목록을 바꾼다. 서버는 띄울 때 이미 답하는 것을 확인했으므로 받을 준비가 된 것으로 시작한다.
func (b *balancer) setServers(servers []*server) {
	b.mu.Lock()
	defer b.mu.Unlock()
	old := b.backends
	b.backends = nil
	for _, srv := range servers {
		at := &backend{url: srv.url, ready: true}
		for _, known := range old {
			if known.url == srv.url {
				at = known
			}
		}
		b.backends = append(b.backends, at)
	}
}

func (b *balancer) check(client *http.Client) {
	b.mu.Lock()
	backends := b.backends
	b.mu.Unlock()
	for _, at := range backends {
		resp, err := client.Get(at.url + "/readyz")
		if err == nil {
			resp.Body.Close()
		}
		b.mu.Lock()
		if err == nil && resp.StatusCode == http.StatusOK {
			at.ready, at.failures = true, 0
		} else if at.failures++; at.failures >= balancerFailures {
			at.ready = false
		}
		b.mu.Unlock()
	}
}

// pick은 요청을 받을 서버를 고른다. 준비된 서버가 없으면 GCP처럼 모두에 보낸다.
func (b *balancer) pick(path string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var ready []string
	for _, at := range b.backends {
		if at.ready {
			ready = append(ready, at.url)
		}
	}
	if len(ready) == 0 {
		for _, at := range b.backends {
			ready = append(ready, at.url)
		}
	}
	b.next++
	to := ready[b.next%len(ready)]
	if id, _ := commandRequest(path); id != "" {
		if to == b.commands[id] {
			to = ready[(b.next+1)%len(ready)]
		}
		b.commands[id] = to
	}
	b.routed = append(b.routed, routed{server: to, path: path, at: time.Now()})
	return to
}

// requests는 지금까지 보낸 요청의 사본이다.
func (b *balancer) requests() []routed {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]routed(nil), b.routed...)
}

// failures는 서버에 닿지 못했거나 답을 받지 못한 요청이다.
func (b *balancer) failures() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.failed...)
}
