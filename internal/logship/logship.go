// Package logship은 외부 빌더(CodeBuild) 안에서 도는 빌드 로그 처리기(cmd/liftoff-buildlog)다. 빌드 스크립트가 명령마다
// 출력을 넘기면 에이전트와 같은 deploy.LogStream으로 가려 서버로 보내고, 실패 분류와 가린 실패 요약을 만든다.
// 가리기 전 출력은 빌더 밖으로 나가지 않는다.
//
// 명령마다 프로세스가 새로 뜨고 build·post_build 단계가 다른 셸일 수 있으므로, 명령 사이에 이어야 하는 상태는 모두
// 로그 폴더의 파일에 둔다.
//
//	url      로그 API 주소(https://<서버>/build/v1). 조각은 url+"/logs"로 보낸다.
//	token    이 빌드 시도의 로그 토큰(0600).
//	secrets  가릴 값(0600). 빌드 스크립트가 로그인할 때마다 덧붙인다. NUL로 끝나는 필드의 레코드:
//	         "basic" 사용자 비밀번호, "registry" 호스트
//	state    다음 조각 번호, 개인 키 상태, 마지막 단계, 전송 중단 여부(JSON)
//	gap      앞 명령의 로그 가지가 비정상으로 끝났다는 표시. 다음 번호를 하나 건너뛰어 서버가 빠진 부분을 안다.
//	spool/   보내지 못한 조각(가린 뒤). 메모리 큐와 합쳐 MaxQueued를 넘으면 오래된 것부터 버린다.
package logship

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

const (
	// ChunkBytes만큼 모이거나 FlushInterval이 지나면 조각 하나를 만든다(에이전트와 같다).
	ChunkBytes    = 256 << 10
	FlushInterval = 2 * time.Second
	// MaxQueued는 보내지 못한 조각을 메모리와 스풀에 두는 상한이다. 넘치면 오래된 조각부터 버린다(번호를 건너뛴다).
	MaxQueued = 4 << 20
	// notFoundLimit번 연달아 404면(로그 API가 없는 서버) 그 빌드의 전송을 끈다.
	notFoundLimit  = 5
	attemptTimeout = 10 * time.Second
	// rawTailBytes는 실패 분류에 쓰는 원문 끝부분의 크기다(로컬 빌더와 같다).
	rawTailBytes = 2000
	// 가리는 쪽이 stallLimit 동안 입력을 받지 못하면 멈춘 것으로 본다. 그동안 받아 둘 수 있는 입력은 handOffSlots×readBytes다.
	stallLimit   = 5 * time.Second
	handOffSlots = 16
	readBytes    = 64 << 10
)

// Options는 처리기의 설정이다. 0이면 기본값을 쓴다. 시험만 시간을 줄인다.
type Options struct {
	Client *http.Client
	// Stall은 가리는 쪽이 입력을 받지 못하면 멈춘 것으로 보는 시간이다(기본 stallLimit).
	Stall time.Duration
	// Flush는 post_build의 flush가 쓰는 전체 시간이다. 마지막 몇 초는 끝 표시에 남긴다.
	Flush time.Duration
}

func (o Options) withDefaults() Options {
	if o.Client == nil {
		o.Client = &http.Client{}
	}
	if o.Stall == 0 {
		o.Stall = stallLimit
	}
	if o.Flush == 0 {
		o.Flush = 10 * time.Second
	}
	return o
}

// Result는 명령 하나의 실패 분류와 보일 수 있는 요약이다.
type Result struct {
	// Code는 docker build 실패일 때의 사유 코드다. Docker·빌드 머신·레지스트리 문제면 비어 있다(deploy.BuildError).
	Code deploy.ReasonCode
	// Summary는 가린 출력의 끝 deploy.LogSummaryBytes다.
	Summary string
}

type state struct {
	NextSeq int64           `json:"next_seq"`
	InKey   bool            `json:"in_key"`
	Stage   deploy.LogStage `json:"stage"`
	// Stopped는 서버가 이 시도의 조각을 더 받지 않는다는 뜻이다(토큰 만료·무효, 로그 API 없음).
	Stopped bool `json:"stopped"`
}

type chunk struct {
	protocol.LogChunk
	// spooled는 스풀 파일에 이미 있다는 뜻이다.
	spooled bool
}

// shipper는 조각을 차례로 보낸다. 앞 조각을 보내기 전에는 뒤 조각을 보내지 않는다(서버는 건너뛴 번호를 빠진 것으로 본다).
type shipper struct {
	dir, url, token string
	client          *http.Client

	mu       sync.Mutex
	st       state
	queue    []chunk
	queued   int
	notFound int
	wake     chan struct{}
	// broken은 상태 파일을 적지 못해 이 프로세스에서는 더 보내지 않는다는 뜻이다(번호를 다시 쓸 수 있다).
	broken bool
}

func open(dir string, opts Options) (*shipper, error) {
	rawURL, err := os.ReadFile(filepath.Join(dir, "url")) // #nosec G304 -- 빌드 스크립트가 만든 로그 폴더의 고정 파일이다.
	if err != nil {
		return nil, err
	}
	token, err := os.ReadFile(filepath.Join(dir, "token")) // #nosec G304 -- 빌드 스크립트가 만든 로그 폴더의 고정 파일이다.
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimSpace(string(rawURL)))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(token) == 0 {
		return nil, errors.New("invalid log URL or token")
	}
	s := &shipper{dir: dir, url: strings.TrimSuffix(u.String(), "/") + "/logs", token: string(token), client: opts.Client,
		wake: make(chan struct{}, 1)}
	s.st = state{NextSeq: 1, Stage: deploy.LogStageSource}
	if raw, err := os.ReadFile(filepath.Join(dir, "state")); err == nil { // #nosec G304 -- 로그 폴더의 고정 파일이다.
		if err := json.Unmarshal(raw, &s.st); err != nil || s.st.NextSeq < 1 {
			return nil, errors.New("invalid log state")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	// 앞 명령의 처리기가 비정상으로 끝났다. 그 명령의 남은 출력은 없으므로 번호를 하나 건너뛴다.
	if err := os.Remove(filepath.Join(dir, "gap")); err == nil {
		s.st.NextSeq++
	}
	if err := os.MkdirAll(filepath.Join(dir, "spool"), 0o700); err != nil {
		return nil, err
	}
	if err := s.loadSpool(); err != nil {
		return nil, err
	}
	return s, s.saveState()
}

// readSecrets는 가릴 값을 읽는다. 읽지 못하거나 형식이 틀리면 가리지 못하므로 오류다.
func readSecrets(dir, token string) (deploy.Secrets, error) {
	var secrets deploy.Secrets
	secrets.Add(token)
	raw, err := os.ReadFile(filepath.Join(dir, "secrets")) // #nosec G304 -- 빌드 스크립트가 만든 로그 폴더의 고정 파일이다.
	if err != nil {
		return secrets, err
	}
	fields := strings.Split(string(raw), "\x00")
	if fields[len(fields)-1] != "" {
		return secrets, errors.New("secrets file is truncated")
	}
	fields = fields[:len(fields)-1]
	for len(fields) > 0 {
		switch {
		case fields[0] == "basic" && len(fields) >= 3:
			secrets.AddBasic(fields[1], fields[2])
			fields = fields[3:]
		case fields[0] == "registry" && len(fields) >= 2:
			host := fields[1]
			account, _, _ := strings.Cut(host, ".")
			secrets.AddRegistry(host, account)
			fields = fields[2:]
		default:
			return secrets, errors.New("invalid secrets file")
		}
	}
	return secrets, nil
}

func (s *shipper) saveState() error {
	raw, _ := json.Marshal(s.st)
	return writeFile(filepath.Join(s.dir, "state"), raw)
}

// advance는 상태를 next로 바꾸고 파일에 적는다. 적지 못하면 상태를 그대로 두고 이 프로세스의 전송을 멈춘다. 보내지 못한
// 조각의 스풀 파일은 다음 명령이 보내도록 남기고, 다음 명령이 번호를 하나 건너뛰게 한다(적을 수 있으면). mu를 잡은 채 부른다.
func (s *shipper) advance(next state) bool {
	if s.broken {
		return false
	}
	raw, _ := json.Marshal(next)
	if err := writeFile(filepath.Join(s.dir, "state"), raw); err != nil {
		s.broken = true
		s.queue, s.queued = nil, 0
		_ = writeFile(filepath.Join(s.dir, "gap"), nil)
		return false
	}
	s.st = next
	return true
}

// writeFile은 파일을 통째로 바꾼다. 도중에 죽어도 앞 내용이나 새 내용 둘 중 하나다.
func writeFile(path string, data []byte) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func spoolName(c protocol.LogChunk) string {
	return fmt.Sprintf("%012d-%s", c.Seq, c.Stage)
}

func (s *shipper) loadSpool() error {
	entries, err := os.ReadDir(filepath.Join(s.dir, "spool"))
	if err != nil {
		return err
	}
	for _, e := range entries { // 이름순 = 번호순
		seq, stage, ok := strings.Cut(e.Name(), "-")
		n, err := strconv.ParseInt(seq, 10, 64)
		if !ok || err != nil || !deploy.LogStage(stage).Valid() || n >= s.st.NextSeq {
			_ = os.Remove(filepath.Join(s.dir, "spool", e.Name()))
			continue
		}
		body, err := os.ReadFile(filepath.Join(s.dir, "spool", e.Name()))
		if err != nil {
			continue
		}
		s.push(chunk{LogChunk: protocol.LogChunk{Seq: n, Stage: deploy.LogStage(stage), Body: body}, spooled: true})
	}
	return nil
}

// push는 조각을 큐 끝에 넣고, 상한을 넘으면 앞 조각을 버린다. mu를 잡은 채 부른다.
func (s *shipper) push(c chunk) {
	s.queue = append(s.queue, c)
	s.queued += len(c.Body)
	for s.queued > MaxQueued && len(s.queue) > 1 {
		s.drop(0)
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *shipper) drop(i int) {
	c := s.queue[i]
	s.queued -= len(c.Body)
	s.queue = slices.Delete(s.queue, i, i+1)
	if c.spooled {
		_ = os.Remove(filepath.Join(s.dir, "spool", spoolName(c.LogChunk)))
	}
}

// remove는 보낸(또는 버릴) 조각을 큐에서 뺀다. 그사이 상한 때문에 이미 버렸으면 그대로 둔다.
func (s *shipper) remove(seq int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.queue, func(c chunk) bool { return c.Seq == seq }); i >= 0 {
		s.drop(i)
	}
}

// stop은 이 시도의 전송을 끈다. 남은 조각과 스풀을 버린다.
func (s *shipper) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Stopped = true
	for len(s.queue) > 0 {
		s.drop(0)
	}
	_ = s.saveState()
}

// run은 ctx가 끝날 때까지 큐의 앞 조각부터 보낸다. 일시적 오류는 같은 번호·같은 내용으로 다시 보낸다.
func (s *shipper) run(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		s.mu.Lock()
		if s.st.Stopped || len(s.queue) == 0 {
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			}
			continue
		}
		c := s.queue[0].LogChunk
		s.mu.Unlock()
		switch status, err := s.send(ctx, c); {
		case err == nil && status == http.StatusOK:
			backoff = time.Second
			s.notFound = 0
			s.remove(c.Seq)
		case errors.Is(err, errRejected) || status == http.StatusUnauthorized:
			s.stop()
		case status == http.StatusNotFound:
			if s.notFound++; s.notFound >= notFoundLimit {
				s.stop()
			} else {
				s.remove(c.Seq)
			}
		case status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests:
			s.remove(c.Seq) // 이 조각은 다시 보내도 받지 않는다.
		default:
			sleep(ctx, backoff/2+rand.N(backoff/2)) // #nosec G404 -- 재시도 지터에는 암호학적 난수가 필요 없다.
			backoff = min(2*backoff, 8*time.Second)
		}
	}
}

var errRejected = errors.New("build log not accepted")

// send는 조각 하나를 보내고 응답 상태를 돌려준다. 서버가 이 시도의 조각을 더 받지 않으면 errRejected다.
func (s *shipper) send(ctx context.Context, c protocol.LogChunk) (int, error) {
	call, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	q := url.Values{"stage": {string(c.Stage)}, "seq": {strconv.FormatInt(c.Seq, 10)}, "end": {strconv.FormatBool(c.End)}}
	req, err := http.NewRequestWithContext(call, http.MethodPost, s.url+"?"+q.Encode(), bytes.NewReader(c.Body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return resp.StatusCode, nil
	}
	var out protocol.LogResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&out); err != nil {
		return 0, err
	}
	if !out.Accepted {
		return resp.StatusCode, errRejected
	}
	return resp.StatusCode, nil
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// waitIdle은 큐가 비거나 전송이 꺼지거나 ctx가 끝날 때까지 기다린다.
func (s *shipper) waitIdle(ctx context.Context) {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		s.mu.Lock()
		done := len(s.queue) == 0 || s.st.Stopped
		s.mu.Unlock()
		if done {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// spool은 보내지 못한 조각을 스풀 파일에 쓴다. 도중에 끊겨도 잘린 조각이 남지 않게 통째로 바꾼다. 쓰지 못한 조각은
// 버린다(번호가 건너뛰어 서버가 안다).
func (s *shipper) spool() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.queue {
		c := &s.queue[i]
		if !c.spooled && writeFile(filepath.Join(s.dir, "spool", spoolName(c.LogChunk)), c.Body) == nil {
			c.spooled = true
		}
	}
}
