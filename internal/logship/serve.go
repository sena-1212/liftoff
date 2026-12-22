package logship

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// 처리기 프로세스끼리는 로그 폴더의 유닉스 소켓(0600)으로 JSON 메시지를 주고받는다. 한 연결은 요청 하나(secret, flush)이거나
// 명령 하나의 실행(run → lines… → done)이다. 같은 빌드의 같은 처리기 바이너리끼리만 쓴다.
const (
	opSecret = "secret"
	opRun    = "run"
	opLines  = "lines"
	opDone   = "done"
	opFlush  = "flush"
)

const (
	// FlushTimeout은 post_build의 flush가 남은 조각과 끝 표시를 보내는 상한이다.
	FlushTimeout = 10 * time.Second
	// maxLife는 전송 프로세스가 사는 상한이다. 빌드 머신은 빌드가 끝나면 사라지지만 남는 경우를 막는다.
	maxLife = 24 * time.Hour
	// requestTimeout은 secret·flush 요청 하나를 주고받는 상한이다(flush는 보내는 시간을 더한다).
	requestTimeout = 2 * time.Second
)

// message는 소켓으로 오가는 요청과 응답이다.
type message struct {
	Op string `json:"op,omitempty"`
	OK bool   `json:"ok,omitempty"`
	// secret: 가릴 값 하나. run 응답: 이 빌드의 로그 토큰. 바이트 그대로 넘긴다(JSON 문자열은 잘못된 UTF-8을 바꾼다).
	User  []byte `json:"user,omitempty"`
	Value []byte `json:"value,omitempty"`
	// run 응답: 가릴 값, 앞 명령에서 이어진 개인 키 상태, 레지스트리 호스트
	Secrets  []secret `json:"secrets,omitempty"`
	InKey    bool     `json:"in_key,omitempty"`
	Registry string   `json:"registry,omitempty"`
	// RegistryAccount는 레지스트리 계정이다. 호스트 모양은 클라우드마다 달라 빌더가 따로 넘긴다.
	RegistryAccount string `json:"registry_account,omitempty"`
	// lines·done
	Stage deploy.LogStage `json:"stage,omitempty"`
	Lines []string        `json:"lines,omitempty"`
	Gap   bool            `json:"gap,omitempty"`
	// flush
	TimeoutMS int64 `json:"timeout_ms,omitempty"`
}

// secret은 가릴 값 하나다. User가 있으면 로그인 값(deploy.Secrets.AddBasic)이다.
type secret struct {
	User  []byte `json:"user,omitempty"`
	Value []byte `json:"value"`
}

// ServeOptions는 빌드마다 하나 뜨는 전송 프로세스의 설정이다.
type ServeOptions struct {
	// Socket은 듣는 유닉스 소켓 경로다. 이 경로가 없어지면(지우거나 이름을 바꿈) 더 받지 않고 남은 조각을 끝 표시 없이
	// 보낸 뒤 끝난다. 이름을 바꾼 소켓으로 flush하면 다 보내기를 기다린다.
	Socket string
	// URL은 로그 API 주소(https://<서버>/build/v1)이고 Token은 이 빌드 시도의 로그 토큰이다. 둘 중 하나라도 없으면 보내지
	// 않는다(가릴 값과 개인 키 상태는 그대로 맡아 명령의 요약을 가린다).
	URL, Token string
	// Registry는 빌더가 이미지를 올리는 레지스트리 호스트이고 RegistryAccount는 그 계정이다. 둘 다 가린다.
	Registry, RegistryAccount string
	Client                    *http.Client
	Log                       *slog.Logger
	// Ready는 소켓을 연 뒤 한 번 불린다.
	Ready func()
}

type server struct {
	opts    ServeOptions
	shipper *Shipper
	stop    context.CancelFunc

	// runMu는 명령을 하나씩 받는다. 앞 명령의 개인 키 상태가 정해진 뒤 다음 명령이 받는다.
	runMu   sync.Mutex
	mu      sync.Mutex
	secrets []secret
	inKey   bool
	closing sync.Once
}

// Serve는 소켓을 열고 명령들이 넘기는 가린 줄을 받아 보낸다. 명령 사이에도 계속 보낸다. flush를 마치거나, 소켓 파일이
// 지워진 뒤 남은 조각을 보내거나, ctx가 끝나면 돌아온다. 서버가 조각을 더 받지 않아도 끝나지 않는다(가릴 값과 개인 키
// 상태는 명령의 요약에 계속 쓴다).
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
	s := &server{opts: opts, stop: cancel,
		shipper: NewShipper(sender, Options{Retryable: httpRetryable, NotFound: httpNotFound, Log: opts.Log})}
	go s.shipper.Run(ctx)
	go func() {
		<-ctx.Done()
		_ = l.Close()
	}()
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

// watch는 소켓 경로가 없어지면(빌드 스크립트가 가림을 이어 갈 수 없다고 보았거나 로그 폴더를 지움) 더 받지 않고, 남은
// 조각을 끝 표시 없이 FlushTimeout까지 보낸 뒤 끝낸다.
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
			s.shipper.Halt()
			s.finish(ctx, FlushTimeout)
			s.stop()
			return
		}
	}
}

// finish는 남은 조각을 timeout 안에 보내고 전송 프로세스를 끝낸다. 여러 번 불러도 기한은 처음 것이다.
func (s *server) finish(ctx context.Context, timeout time.Duration) {
	s.closing.Do(func() { s.shipper.Close(time.Now().Add(timeout)) })
	select {
	case <-s.shipper.Done():
	case <-ctx.Done():
	}
}

func (s *server) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	dec, enc := json.NewDecoder(conn), json.NewEncoder(conn)
	_ = conn.SetReadDeadline(time.Now().Add(requestTimeout))
	var req message
	if err := dec.Decode(&req); err != nil {
		return
	}
	switch req.Op {
	case opSecret:
		s.mu.Lock()
		s.secrets = append(s.secrets, secret{User: req.User, Value: req.Value})
		s.mu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(requestTimeout))
		_ = enc.Encode(message{OK: true})
	case opRun:
		s.runMu.Lock()
		defer s.runMu.Unlock()
		_ = conn.SetDeadline(time.Time{})
		s.run(dec, enc)
	case opFlush:
		// 소켓 경로가 없으면(이름을 바꿈) watch가 알아채기 전이어도 끝 표시를 붙이지 않는다.
		if _, err := os.Stat(s.opts.Socket); err != nil {
			s.shipper.Halt()
		}
		s.finish(ctx, min(time.Duration(req.TimeoutMS)*time.Millisecond, FlushTimeout))
		_ = conn.SetWriteDeadline(time.Now().Add(requestTimeout))
		_ = enc.Encode(message{OK: true})
		s.stop()
	}
}

// run은 명령 하나의 줄을 받는다. done 없이 끊기면(처리기가 죽었거나 넘기기가 늦음) 개인 키 상태를 알 수 없으므로 이
// 빌드의 나머지는 받지 않고 끝 표시도 보내지 않는다(받지 못한 부분이 있다고 보인다).
func (s *server) run(dec *json.Decoder, enc *json.Encoder) {
	s.mu.Lock()
	hello := message{OK: true, Secrets: append([]secret(nil), s.secrets...), InKey: s.inKey, Registry: s.opts.Registry, RegistryAccount: s.opts.RegistryAccount,
		Value: []byte(s.opts.Token)}
	s.mu.Unlock()
	if err := enc.Encode(hello); err != nil {
		s.shipper.Halt()
		return
	}
	for {
		var m message
		if err := dec.Decode(&m); err != nil {
			s.shipper.Halt()
			return
		}
		if m.Stage.Valid() {
			s.shipper.Stage(m.Stage)
		}
		if m.Gap {
			s.shipper.Gap()
		}
		for _, line := range m.Lines {
			s.shipper.AddLine(line)
		}
		if m.Op == opDone {
			s.mu.Lock()
			s.inKey = m.InKey
			s.mu.Unlock()
			_ = enc.Encode(message{OK: true})
			return
		}
	}
}

// discard는 토큰이 없어 보내지 않는 빌드의 Sender다.
type discard struct{}

func (discard) Send(context.Context, protocol.LogChunk) (bool, error) { return true, nil }

// AddSecret은 전송 프로세스에 가릴 값을 더한다. 이 뒤에 시작하는 명령부터 가린다.
func AddSecret(socket string, user, value []byte) error {
	return request(socket, message{Op: opSecret, User: user, Value: value}, requestTimeout)
}

// Flush는 남은 조각과 끝 표시를 timeout(최대 FlushTimeout) 안에 보내게 하고 끝나기를 기다린다. 전송 프로세스는 그 뒤 끝난다.
func Flush(socket string, timeout time.Duration) error {
	timeout = min(timeout, FlushTimeout)
	return request(socket, message{Op: opFlush, TimeoutMS: timeout.Milliseconds()}, timeout+requestTimeout)
}

func request(socket string, req message, timeout time.Duration) error {
	conn, err := net.DialTimeout("unix", socket, requestTimeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return err
	}
	var resp message
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return err
	}
	if !resp.OK {
		return errors.New("build log server refused the request")
	}
	return nil
}
