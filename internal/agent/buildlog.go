package agent

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// LogServer는 빌드 로그 조각을 받는 서버다. 이 API를 구현하지 않은 Server면 빌드 로그를 보내지 않는다.
type LogServer interface {
	BuildLog(ctx context.Context, commandID string, chunk protocol.LogChunk) (accepted bool, err error)
}

const (
	// logChunkBytes만큼 모이거나 logFlushInterval이 지나면 조각 하나를 보낸다. 화면이 몇 초 안에 새 줄을 본다.
	logChunkBytes    = 256 << 10
	logFlushInterval = 2 * time.Second
	// logBufferBytes는 보내지 못한 조각을 두는 상한이다. 넘치면 오래된 조각부터 버린다(번호를 건너뛰어 서버가 안다).
	logBufferBytes = 4 << 20
	// logDrainTimeout은 빌드가 끝난 뒤 남은 조각과 끝 표시를 보내는 시간이다. 결과 보고와 따로 보낸다.
	logDrainTimeout = time.Minute
	// logNotFoundLimit번 연달아 404면(로그 API가 없는 이전 서버) 그 빌드의 전송을 끈다.
	logNotFoundLimit  = 5
	logAttemptTimeout = 10 * time.Second
)

// buildLogShipper는 빌드 출력을 가려 조각으로 모으고 따로 도는 고루틴에서 서버로 보낸다. deploy.BuildLog를 구현한다.
// 전송이 느리거나 실패해도 Write는 기다리지 않고, 빌드 결과는 이 전송과 상관없이 보고한다.
type buildLogShipper struct {
	server    LogServer
	commandID string
	log       *slog.Logger

	mu         sync.Mutex
	stream     *deploy.LogStream
	stage      deploy.LogStage
	marker     bool // 단계가 바뀌었다. 출력이 없어도 다음 조각을 보내 서버가 경계 시각을 안다.
	cur        []byte
	curStarted time.Time
	queue      []protocol.LogChunk
	queued     int
	nextSeq    int64
	closed     bool
	deadline   time.Time
	wake       chan struct{}
}

var _ deploy.BuildLog = (*buildLogShipper)(nil)

// shipBuildLog는 빌드 명령의 로그 전송을 시작한다. 전송 고루틴은 Close 뒤 logDrainTimeout이 지나거나 ctx가 끝나면 멈춘다.
func (a *Agent) shipBuildLog(server LogServer, commandID string) *buildLogShipper {
	s := &buildLogShipper{
		server: server, commandID: commandID, log: a.Log.With("command", commandID),
		stage: deploy.LogStageSource, nextSeq: 1, wake: make(chan struct{}, 1),
	}
	s.stream = deploy.NewLogStream(a.BuildSecrets, s.addLine)
	ctx := a.logCtx
	if ctx == nil {
		ctx = context.Background()
	}
	a.logs.Go(func() { s.run(ctx) })
	return s
}

func (s *buildLogShipper) Stage(stage deploy.LogStage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stream.Flush()
	if stage == s.stage {
		return
	}
	s.seal()
	s.stage, s.marker = stage, true
}

func (s *buildLogShipper) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		_, _ = s.stream.Write(p)
	}
	return len(p), nil
}

// Close는 남은 출력을 조각으로 끊고 끝 표시를 붙인다. 보내기는 기다리지 않는다.
func (s *buildLogShipper) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.stream.Flush()
	s.seal()
	if len(s.queue) > 0 {
		s.queue[len(s.queue)-1].End = true
	} else {
		s.enqueue(protocol.LogChunk{Stage: s.stage, End: true})
	}
	s.closed, s.deadline = true, time.Now().Add(logDrainTimeout)
	s.signal()
}

// addLine은 LogStream이 가린 줄을 받는다. mu를 잡은 채 불린다.
func (s *buildLogShipper) addLine(line string) {
	if len(s.cur) == 0 {
		s.curStarted = time.Now()
	}
	s.cur = append(s.cur, line...)
	s.cur = append(s.cur, '\n')
	if len(s.cur) >= logChunkBytes {
		s.seal()
	}
}

// seal은 모은 줄을 조각으로 만든다. mu를 잡은 채 부른다.
func (s *buildLogShipper) seal() {
	if len(s.cur) == 0 && !s.marker {
		return
	}
	s.enqueue(protocol.LogChunk{Stage: s.stage, Body: s.cur})
	s.cur, s.marker = nil, false
}

func (s *buildLogShipper) enqueue(c protocol.LogChunk) {
	c.Seq = s.nextSeq
	s.nextSeq++
	s.queue = append(s.queue, c)
	s.queued += len(c.Body)
	for s.queued > logBufferBytes && len(s.queue) > 1 {
		s.queued -= len(s.queue[0].Body)
		s.queue = s.queue[1:]
	}
	s.signal()
}

func (s *buildLogShipper) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// next는 보낼 조각을 꺼낸다. 끝났으면 done이 true다.
func (s *buildLogShipper) next() (c protocol.LogChunk, ok, done bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed && len(s.cur) > 0 && time.Since(s.curStarted) >= logFlushInterval {
		s.seal()
	}
	if s.closed && time.Now().After(s.deadline) {
		return c, false, true
	}
	if len(s.queue) == 0 {
		return c, false, s.closed
	}
	c = s.queue[0]
	s.queue = s.queue[1:]
	s.queued -= len(c.Body)
	return c, true, false
}

func (s *buildLogShipper) run(ctx context.Context) {
	ticker := time.NewTicker(logFlushInterval / 4)
	defer ticker.Stop()
	notFound := 0
	for {
		c, ok, done := s.next()
		if done {
			return
		}
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			case <-ticker.C:
			}
			continue
		}
		switch err := s.send(ctx, c); {
		case err == nil:
			notFound = 0
		case errors.Is(err, errLogRejected):
			// 무효가 된 명령이거나 늦었다. 뒤의 조각도 받지 않는다.
			return
		case statusOf(err) == http.StatusNotFound:
			notFound++
			if notFound >= logNotFoundLimit {
				s.log.Info("server does not take build logs; not sending the rest")
				return
			}
		case ctx.Err() != nil:
			return
		default:
			s.log.Warn("dropping a build log chunk", "seq", c.Seq, "error", err)
		}
	}
}

var errLogRejected = errors.New("build log not accepted")

// send는 조각 하나를 보낸다. 일시적 오류면 빌드가 도는 동안, 끝난 뒤에는 기한까지 다시 보낸다.
func (s *buildLogShipper) send(ctx context.Context, c protocol.LogChunk) error {
	backoff := time.Second
	for {
		attempt, cancel := context.WithTimeout(ctx, logAttemptTimeout)
		accepted, err := s.server.BuildLog(attempt, s.commandID, c)
		cancel()
		if err == nil {
			if !accepted {
				return errLogRejected
			}
			return nil
		}
		if !retryable(err) || ctx.Err() != nil {
			return err
		}
		s.mu.Lock()
		expired := s.closed && time.Now().After(s.deadline)
		s.mu.Unlock()
		if expired {
			return err
		}
		sleep(ctx, backoff/2+rand.N(backoff/2)) // #nosec G404 -- 재시도 지터에는 암호학적 난수가 필요 없다.
		backoff = min(2*backoff, 8*time.Second)
	}
}

func statusOf(err error) int {
	var response *responseError
	if errors.As(err, &response) {
		return response.status
	}
	return 0
}
