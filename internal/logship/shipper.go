// Package logship은 가린 빌드 로그를 서버로 보내는 전송기와, 외부 빌더 안에서 도는 로그 처리기의 로직이다.
// 에이전트와 처리기(cmd/liftoff-buildlog)가 같은 전송기를 쓴다.
package logship

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

const (
	// 이만큼 모이거나 FlushInterval이 지나면 조각 하나를 만든다.
	ChunkBytes    = 256 << 10
	FlushInterval = 2 * time.Second
	// 보내지 못한 조각의 상한. 넘치면 오래된 것부터 버리고 번호를 건너뛰어 서버가 알게 한다.
	MaxQueued = 4 << 20
	// 이만큼 연달아 404면(로그 API가 없는 옛 서버) 전송을 끈다.
	notFoundLimit  = 5
	attemptTimeout = 10 * time.Second
)

// Sender는 조각 하나를 서버에 보낸다. accepted가 false면 서버가 더 받지 않는다.
type Sender interface {
	Send(ctx context.Context, c protocol.LogChunk) (accepted bool, err error)
}

// Options는 전송기의 설정이다.
type Options struct {
	// 다시 보내 볼 오류인지.
	Retryable func(error) bool
	// 로그 API가 없다는 응답인지.
	NotFound func(error) bool
	Log      *slog.Logger
}

// Shipper는 가린 줄을 조각으로 모아 Run에서 차례로 보낸다. 여러 고루틴이 함께 써도 된다.
// 전송이 느리거나 실패해도 AddLine은 기다리지 않는다.
type Shipper struct {
	sender Sender
	opts   Options

	mu         sync.Mutex
	stage      deploy.LogStage
	marker     bool // 단계가 바뀌었다. 서버가 경계 시각을 알게 출력이 없어도 조각을 보낸다.
	cur        []byte
	curStarted time.Time
	queue      []protocol.LogChunk
	queued     int
	nextSeq    int64
	halted     bool
	dropped    bool // 상한이나 Gap으로 버린 줄이 있다.
	unsent     bool // 서버가 받지 않았거나 보내지 못한 조각이 있다.
	closed     bool
	deadline   time.Time
	wake       chan struct{}
	done       chan struct{}
}

// NewShipper는 sender로 보내는 전송기를 만든다. 보내기는 Run이 한다.
func NewShipper(sender Sender, opts Options) *Shipper {
	if opts.Retryable == nil {
		opts.Retryable = func(error) bool { return false }
	}
	if opts.NotFound == nil {
		opts.NotFound = func(error) bool { return false }
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	return &Shipper{sender: sender, opts: opts, stage: deploy.LogStageSource, nextSeq: 1,
		wake: make(chan struct{}, 1), done: make(chan struct{})}
}

// Stage는 이어서 받을 줄의 단계를 정한다. 그때까지의 줄은 앞 단계 조각이 된다.
func (s *Shipper) Stage(stage deploy.LogStage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if stage == s.stage || s.closed {
		return
	}
	s.seal()
	s.stage, s.marker = stage, true
}

// AddLine은 가린 줄 하나를 받는다.
func (s *Shipper) AddLine(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.halted {
		return
	}
	if len(s.cur) == 0 {
		s.curStarted = time.Now()
	}
	s.cur = append(s.cur, line...)
	s.cur = append(s.cur, '\n')
	if len(s.cur) >= ChunkBytes {
		s.seal()
	}
}

// Gap은 받지 못한 줄이 있다는 표시다. 번호를 하나 건너뛴다.
func (s *Shipper) Gap() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.halted {
		return
	}
	s.seal()
	s.nextSeq++
	s.dropped = true
}

// Halt는 이 뒤의 줄을 받지 않는다. 받은 조각은 보내고 끝 표시는 보내지 않는다.
func (s *Shipper) Halt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.halted {
		return
	}
	s.seal()
	s.halted = true
}

// Close는 남은 줄을 조각으로 끊고 끝 표시를 붙인다. 기다리지 않으며, Run이 deadline까지 보낸다.
func (s *Shipper) Close(deadline time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.seal()
	if !s.halted {
		if len(s.queue) > 0 {
			s.queue[len(s.queue)-1].End = true
		} else {
			s.enqueue(protocol.LogChunk{Stage: s.stage, End: true})
		}
	}
	s.closed, s.deadline = true, deadline
	s.signal()
}

// Done은 Run이 끝나면 닫힌다.
func (s *Shipper) Done() <-chan struct{} { return s.done }

// Cut은 서버가 받지 못한 부분이 있으면 그 까닭이다. 다 보냈으면 빈 값이다. Run이 끝난 뒤 부른다.
func (s *Shipper) Cut() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.halted:
		return "halted"
	case s.dropped:
		return "dropped"
	case s.unsent || len(s.queue) > 0 || len(s.cur) > 0:
		return "unsent"
	}
	return ""
}

// seal은 모은 줄을 조각으로 만든다. mu를 잡은 채 부른다.
func (s *Shipper) seal() {
	if len(s.cur) == 0 && !s.marker {
		return
	}
	s.enqueue(protocol.LogChunk{Stage: s.stage, Body: s.cur})
	s.cur, s.marker = nil, false
}

func (s *Shipper) enqueue(c protocol.LogChunk) {
	c.Seq = s.nextSeq
	s.nextSeq++
	s.queue = append(s.queue, c)
	s.queued += len(c.Body)
	for s.queued > MaxQueued && len(s.queue) > 1 {
		s.queued -= len(s.queue[0].Body)
		s.queue = s.queue[1:]
		s.dropped = true
	}
	s.signal()
}

func (s *Shipper) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// next는 보낼 조각을 꺼낸다. 끝났으면 done이 true다.
func (s *Shipper) next() (c protocol.LogChunk, ok, done bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed && len(s.cur) > 0 && time.Since(s.curStarted) >= FlushInterval {
		s.seal()
	}
	if s.closed && !time.Now().Before(s.deadline) {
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

// Run은 다 보내거나, 기한이 지나거나, 서버가 더 받지 않거나, ctx가 끝날 때까지 조각을 보낸다.
func (s *Shipper) Run(ctx context.Context) {
	defer close(s.done)
	ticker := time.NewTicker(FlushInterval / 4)
	defer ticker.Stop()
	notFound := 0
	for {
		c, ok, done := s.next()
		if done {
			return
		}
		if !ok {
			var expire <-chan time.Time
			s.mu.Lock()
			if s.closed {
				expire = time.After(time.Until(s.deadline))
			}
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			case <-ticker.C:
			case <-expire:
			}
			continue
		}
		switch err := s.send(ctx, c); {
		case err == nil:
			notFound = 0
		case errors.Is(err, errRejected):
			// 무효가 됐거나 늦어서 뒤의 조각도 받지 않는다.
			s.markUnsent()
			return
		case s.opts.NotFound(err):
			s.markUnsent()
			notFound++
			if notFound >= notFoundLimit {
				s.opts.Log.Info("server does not take build logs; not sending the rest")
				return
			}
		case ctx.Err() != nil:
			s.markUnsent()
			return
		default:
			s.markUnsent()
			s.opts.Log.Warn("dropping a build log chunk", "seq", c.Seq, "error", err)
		}
	}
}

func (s *Shipper) markUnsent() {
	s.mu.Lock()
	s.unsent = true
	s.mu.Unlock()
}

var errRejected = errors.New("build log not accepted")

// send는 조각 하나를 보낸다. 일시적 오류면 Close 전에는 계속, 뒤에는 기한까지 다시 보낸다.
func (s *Shipper) send(ctx context.Context, c protocol.LogChunk) error {
	backoff := time.Second
	for {
		s.mu.Lock()
		closed, deadline := s.closed, s.deadline
		s.mu.Unlock()
		until := time.Now().Add(attemptTimeout)
		if closed && deadline.Before(until) {
			until = deadline
		}
		attempt, cancel := context.WithDeadline(ctx, until)
		accepted, err := s.sender.Send(attempt, c)
		cancel()
		if err == nil {
			if !accepted {
				return errRejected
			}
			return nil
		}
		if !s.opts.Retryable(err) || ctx.Err() != nil {
			return err
		}
		s.mu.Lock()
		expired := s.closed && !time.Now().Before(s.deadline)
		s.mu.Unlock()
		if expired {
			return err
		}
		wait := backoff/2 + rand.N(backoff/2) // #nosec G404 -- 재시도 지터에는 암호학적 난수가 필요 없다.
		if closed {
			wait = min(wait, time.Until(deadline))
		}
		sleep(ctx, wait)
		backoff = min(2*backoff, 8*time.Second)
	}
}

func sleep(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
