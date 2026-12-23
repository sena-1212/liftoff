package logship

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// 소켓(0600)은 post_build의 flush 요청만 받는다. 소켓 경로가 없어지면 serve는 더 받지 않는다.
const (
	opLines = "lines"
	opDone  = "done"
	opFlush = "flush"
)

const (
	// post_build의 flush가 남은 조각과 끝 표시를 보내는 상한.
	FlushTimeout = 10 * time.Second
	// serve가 사는 상한. 빌드가 끝난 뒤 남는 경우를 막는다.
	maxLife = 24 * time.Hour
	// flush 요청과 응답에 더하는 여유.
	requestTimeout = 2 * time.Second
)

// 로그가 서버에 다 가지 못한 까닭. 빌더는 이 단어만 서버에 넘긴다.
const (
	// 로그 토큰을 받지 못했다. 빌드 스크립트가 정한다.
	CutTokenMissing = "token_missing"
	// serve의 소켓이 없다. 빌드 스크립트가 정한다.
	CutServeMissing = "serve_missing"
	// 소켓은 있지만 serve가 죽었다.
	CutServeDead = "serve_dead"
	// serve가 flush에 제때 답하지 않았다.
	CutServeUnresponsive = "serve_unresponsive"
	// 끝 기록 없이 끝난 명령이 있거나 빌드 스크립트가 로그를 끊었다.
	CutHalted = "log_halted"
	// 상한을 넘어 오래된 줄을 버렸다.
	CutDropped = "log_dropped"
	// 서버가 받지 않았거나 기한 안에 보내지 못했다.
	CutUnsent = "log_unsent"
)

// CutReasons는 위 단어 모두다.
var CutReasons = []string{CutTokenMissing, CutServeMissing, CutServeDead, CutServeUnresponsive, CutHalted, CutDropped, CutUnsent}

// message는 스풀 기록과 소켓으로 오가는 flush 요청·응답이다.
type message struct {
	Op string `json:"op,omitempty"`
	OK bool   `json:"ok,omitempty"`
	// 스풀 기록. done의 InKey는 명령이 끝날 때의 개인 키 상태다.
	Stage deploy.LogStage `json:"stage,omitempty"`
	Lines []string        `json:"lines,omitempty"`
	Gap   bool            `json:"gap,omitempty"`
	InKey bool            `json:"in_key,omitempty"`
	// flush 요청의 기한과 응답의 까닭. 다 보냈으면 비어 있다.
	TimeoutMS int64  `json:"timeout_ms,omitempty"`
	Cut       string `json:"cut,omitempty"`
}

// ServeOptions는 빌드마다 하나 뜨는 전송 프로세스의 설정이다.
type ServeOptions struct {
	// 듣는 유닉스 소켓 경로. 없어지면 남은 조각을 끝 표시 없이 보내고 끝난다.
	Socket string
	// 로그 API 주소와 이 빌드 시도의 토큰. 하나라도 없으면 보내지 않는다. 요약은 그대로 가린다.
	URL, Token string
	// 이미지를 올리는 레지스트리 호스트와 계정. 둘 다 가린다.
	Registry, RegistryAccount string
	Client                    *http.Client
	Log                       *slog.Logger
	// 소켓을 연 뒤 한 번 불린다.
	Ready func()
}

type server struct {
	opts    ServeOptions
	shipper *Shipper
	stop    context.CancelFunc
	spool   string

	// finishing은 남은 기록을 읽고 끝내라는 요청이다(값은 끝 표시를 붙이지 않을지). 끝나면 followed가 닫힌다.
	finishing chan bool
	followed  chan struct{}
	// 마지막 명령의 끝 기록을 아직 읽지 않았다. follow만 쓴다.
	pending bool
	closing sync.Once
}

// Serve는 로그 폴더를 만들고 소켓을 연 뒤, 명령들이 스풀에 쓴 줄을 따라 읽어 보낸다.
// flush를 마치거나, 소켓 파일이 없어졌거나, ctx가 끝나면 돌아온다.
func Serve(ctx context.Context, opts ServeOptions) error {
	if opts.Client == nil {
		opts.Client = &http.Client{}
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	var sender Sender = discard{}
	if opts.URL != "" && opts.Token != "" {
		sender = httpSender{url: strings.TrimSuffix(opts.URL, "/"), token: opts.Token, client: opts.Client}
	}
	dir := filepath.Dir(opts.Socket)
	initial := []secretRecord{{Value: []byte(opts.Token)}}
	if opts.Registry != "" {
		initial = append(initial, secretRecord{Registry: opts.Registry, RegistryAccount: opts.RegistryAccount})
	}
	if err := initFolder(dir, initial); err != nil {
		return err
	}
	spool := filepath.Join(dir, spoolDir)
	defer os.RemoveAll(spool)
	_ = os.Remove(opts.Socket)
	l, err := net.Listen("unix", opts.Socket)
	if err != nil {
		return err
	}
	defer l.Close()
	if err := os.Chmod(opts.Socket, 0o600); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, maxLife)
	defer cancel()
	s := &server{opts: opts, stop: cancel, spool: spool, finishing: make(chan bool, 1), followed: make(chan struct{}),
		shipper: NewShipper(sender, Options{Retryable: httpRetryable, NotFound: httpNotFound, Log: opts.Log})}
	go s.shipper.Run(ctx)
	go func() {
		<-ctx.Done()
		_ = l.Close()
	}()
	go s.follow(ctx)
	go s.watch(ctx)
	if opts.Ready != nil {
		opts.Ready()
	}
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.handle(ctx, conn)
	}
}

// watch는 소켓 경로가 없어지면 더 받지 않고, 이미 쓴 줄을 끝 표시 없이 FlushTimeout까지 보낸다.
func (s *server) watch(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if _, err := os.Stat(s.opts.Socket); errors.Is(err, os.ErrNotExist) {
			s.finish(ctx, time.Now().Add(FlushTimeout), true)
			s.stop()
			return
		}
	}
}

// 스풀을 읽는 간격.
const tailInterval = 200 * time.Millisecond

// follow는 스풀을 따라 읽어 전송기에 넣는다. 끝 기록이 없는 명령이 있으면 끝 표시 없이 끝낸다.
// 스풀을 읽지 못하면 이 빌드의 나머지는 받지 않는다.
func (s *server) follow(ctx context.Context) {
	defer close(s.followed)
	tick := time.NewTicker(tailInterval)
	defer tick.Stop()
	r := &spoolReader{dir: s.spool}
	for {
		var halt, finishing bool
		select {
		case <-ctx.Done():
			return
		case halt = <-s.finishing:
			finishing = true
		case <-tick.C:
		}
		if err := r.read(s.apply); err != nil {
			s.shipper.Halt()
			return
		}
		if finishing {
			if halt || s.pending || len(r.part) > 0 {
				s.shipper.Halt()
			}
			return
		}
	}
}

// finish는 남은 기록을 읽고 deadline까지 보낸다. halt거나 끝나지 않은 명령이 있으면 끝 표시를 붙이지 않는다.
// 여러 번 불러도 기한은 처음 것이다.
func (s *server) finish(ctx context.Context, deadline time.Time, halt bool) {
	select {
	case s.finishing <- halt:
	default: // 이미 요청했다.
	}
	wait := time.NewTimer(time.Until(deadline))
	defer wait.Stop()
	select {
	case <-s.followed:
	case <-wait.C:
		s.shipper.Halt()
	case <-ctx.Done():
		return
	}
	s.closing.Do(func() { s.shipper.Close(deadline) })
	select {
	case <-s.shipper.Done():
	case <-ctx.Done():
	}
}

func (s *server) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(requestTimeout))
	var req message
	if err := json.NewDecoder(conn).Decode(&req); err != nil || req.Op != opFlush {
		return
	}
	// watch가 알아채기 전이어도 소켓 경로가 없으면 끝 표시를 붙이지 않는다.
	_, err := os.Stat(s.opts.Socket)
	s.finish(ctx, time.Now().Add(min(time.Duration(req.TimeoutMS)*time.Millisecond, FlushTimeout)), err != nil)
	cut := ""
	if c := s.shipper.Cut(); c != "" {
		cut = "log_" + c
	}
	_ = conn.SetWriteDeadline(time.Now().Add(requestTimeout))
	_ = json.NewEncoder(conn).Encode(message{OK: true, Cut: cut})
	s.stop()
}

// apply는 스풀 기록 하나를 전송기에 넣는다.
func (s *server) apply(m message) {
	if m.Stage.Valid() {
		s.shipper.Stage(m.Stage)
	}
	if m.Gap {
		s.shipper.Gap()
	}
	for _, line := range m.Lines {
		s.shipper.AddLine(line)
	}
	switch m.Op {
	case opDone:
		s.pending = false
	case opLines:
		s.pending = true
	}
}

// discard는 토큰이 없어 보내지 않는 빌드의 Sender다.
type discard struct{}

func (discard) Send(context.Context, protocol.LogChunk) (bool, error) { return true, nil }

// AddSecret은 로그 폴더에 가릴 값을 덧붙인다. 이 뒤에 시작하는 명령부터 가린다.
func AddSecret(socket string, user, value []byte) error {
	return appendSecret(filepath.Dir(socket), secretRecord{User: user, Value: value})
}

// Flush는 남은 조각과 끝 표시를 timeout(최대 FlushTimeout) 안에 보내게 하고 기다린다. serve는 그 뒤 끝난다.
func Flush(socket string, timeout time.Duration) error {
	_, err := flush(socket, timeout)
	return err
}

// Finish는 Flush와 같고, 로그가 다 가지 못했으면 그 까닭(Cut…)을 돌려준다. 다 보냈으면 빈 값이다.
func Finish(socket string, timeout time.Duration) string {
	cut, err := flush(socket, timeout)
	switch {
	case err == nil:
		return cut
	case errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist):
		return CutServeDead
	}
	return CutServeUnresponsive
}

func flush(socket string, timeout time.Duration) (string, error) {
	timeout = min(timeout, FlushTimeout)
	conn, err := net.DialTimeout("unix", socket, requestTimeout)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout + requestTimeout))
	if err := json.NewEncoder(conn).Encode(message{Op: opFlush, TimeoutMS: timeout.Milliseconds()}); err != nil {
		return "", err
	}
	var resp message
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return "", err
	}
	if !resp.OK {
		return "", errors.New("build log server refused the request")
	}
	if resp.Cut != "" && !slices.Contains(CutReasons, resp.Cut) {
		return CutUnsent, nil
	}
	return resp.Cut, nil
}
