//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path"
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
	// 아래는 시험이 판정에 쓰는 기록이다: 서버가 전달 응답에 담아 보낸 명령과, 그 명령의 허락·결과 요청에 서버가 한 답.
	commands   []*relayed
	byID       map[string]*relayed
	capturedID string      // 붙잡은 응답에 담긴 capture 종류 명령의 ID
	polls      map[int]int // 전달 요청에 서버가 답한 상태 코드 → 횟수
	seq        int
}

// relayed는 중계기를 지난 명령 한 건이다.
type relayed struct {
	ID      string
	Kind    string
	Payload json.RawMessage
	App     string
	// Deployment는 내용에 배포 ID가 있는 명령(build, start, switch)의 배포 기록이다. 없으면 0이다.
	Deployment int64
	// Granted는 허락 요청에 서버가 한 답이다. 아직 답이 없으면 nil이다.
	Granted *bool
	// Outcome, Reason, Result는 에이전트가 보낸 결과다. ResultStatus는 그 요청에 서버가 답한 상태 코드다(답이 없으면 0).
	// Accepted는 서버가 성공으로 답하면서 그 결과를 받아들였다고 했는지다.
	Outcome      string
	Reason       string
	Result       json.RawMessage
	ResultStatus int
	Accepted     bool
	// deliveredAt은 전달 응답이 돌아온 순서, acceptedAt은 서버가 결과를 받아들였다고 답한 순서다(0이면 아직 없다).
	deliveredAt, acceptedAt int
}

func (c relayed) granted() bool { return c.Granted != nil && *c.Granted }
func (c relayed) refused() bool { return c.Granted != nil && !*c.Granted }

// answered는 결과 요청에 서버가 성공으로 답했는지다. 받아들였는지는 Accepted로 본다.
func (c relayed) answered() bool { return c.ResultStatus == http.StatusOK }

func newRelay(t *testing.T, upstream string) *relay {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &relay{url: "http://" + listener.Addr().String(), upstream: upstream, held: make(chan struct{}),
		byID: map[string]*relayed{}, polls: map[int]int{}}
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

// capturedCommand는 붙잡은 응답에 담긴, captureNext로 고른 종류의 명령이다.
func (r *relay) capturedCommand() relayed {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c := r.byID[r.capturedID]; c != nil {
		return *c
	}
	return relayed{}
}

// sent는 서버가 전달 응답에 담아 보낸 명령 가운데 match가 고른 것을 보낸 순서대로 돌려준다. match가 nil이면 전부다.
// 서버가 만들었지만 에이전트가 가져가지 않은 명령은 여기 없다.
func (r *relay) sent(match func(relayed) bool) []relayed {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []relayed
	for _, c := range r.commands {
		if match == nil || match(*c) {
			out = append(out, *c)
		}
	}
	return out
}

// pollsAnswered는 전달 요청에 서버가 status로 답한 횟수다.
func (r *relay) pollsAnswered(status int) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.polls[status]
}

// buildResultAnswered는 그 배포의 빌드 결과를 에이전트가 보냈고 서버가 답했는지다. 답한 상태 코드는 보지 않는다.
func (r *relay) buildResultAnswered(deploymentID int64) bool {
	return len(r.sent(func(c relayed) bool {
		return c.Kind == "build" && c.Deployment == deploymentID && c.ResultStatus != 0
	})) > 0
}

// commandRequest는 허락·결과 요청의 경로에서 명령 ID와 요청 종류(grant, result)를 읽는다. 다른 경로면 빈 값이다.
func commandRequest(urlPath string) (id, action string) {
	action = path.Base(urlPath)
	if action != "grant" && action != "result" {
		return "", ""
	}
	return path.Base(path.Dir(urlPath)), action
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
	commandID, action := commandRequest(req.URL.Path)
	if action == "result" {
		var sent struct {
			Outcome string          `json:"outcome"`
			Reason  string          `json:"reason"`
			Result  json.RawMessage `json:"result"`
		}
		json.Unmarshal(body, &sent)
		r.mu.Lock()
		if c := r.byID[commandID]; c != nil && c.Outcome == "" {
			c.Outcome, c.Reason, c.Result = sent.Outcome, sent.Reason, sent.Result
		}
		r.mu.Unlock()
	}
	out, err := http.NewRequestWithContext(req.Context(), req.Method, upstream+req.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		drop(w)
		return
	}
	out.Header = req.Header.Clone()
	resp, err := appClient.Do(out)
	if err != nil {
		drop(w)
		return
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	r.mu.Lock()
	if c := r.byID[commandID]; c != nil {
		switch action {
		case "grant":
			var answer struct {
				Granted bool `json:"granted"`
			}
			if resp.StatusCode == http.StatusOK && json.Unmarshal(data, &answer) == nil {
				c.Granted = &answer.Granted
			}
		case "result":
			c.ResultStatus = resp.StatusCode
			var answer struct {
				Accepted bool `json:"accepted"`
			}
			if resp.StatusCode == http.StatusOK && json.Unmarshal(data, &answer) == nil && answer.Accepted && !c.Accepted {
				r.seq++
				c.Accepted, c.acceptedAt = true, r.seq
			}
		}
	}
	if isPoll {
		r.polls[resp.StatusCode]++
	}
	r.mu.Unlock()

	if isPoll && resp.StatusCode == http.StatusOK {
		var parsed struct {
			Commands []struct {
				ID      string          `json:"id"`
				Kind    string          `json:"kind"`
				Payload json.RawMessage `json:"payload"`
			} `json:"commands"`
		}
		json.Unmarshal(data, &parsed)
		r.mu.Lock()
		capture := false
		for _, c := range parsed.Commands {
			// 응답이 유실돼 서버가 같은 명령을 다시 넘기면 처음 것만 남긴다.
			if r.byID[c.ID] == nil {
				// 내용의 필드 이름은 명령마다 다르다: build·start·switch는 Go 필드 이름 그대로, 나머지는 app_name이다.
				var named struct {
					DeploymentID int64
					AppName      string
					Snake        string `json:"app_name"`
				}
				json.Unmarshal(c.Payload, &named)
				r.seq++
				sent := &relayed{ID: c.ID, Kind: c.Kind, Payload: c.Payload, App: named.AppName + named.Snake,
					Deployment: named.DeploymentID, deliveredAt: r.seq}
				r.commands = append(r.commands, sent)
				r.byID[c.ID] = sent
			}
			if r.capture != "" && c.Kind == r.capture {
				capture = true
				r.capturedID = c.ID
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
