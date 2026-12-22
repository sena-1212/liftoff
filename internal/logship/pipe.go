package logship

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// logHeader는 명령 하나의 시작을 알리는 머리 줄의 앞부분이다(로컬 빌더와 같다).
const logHeader = "==> "

// pipe는 명령 하나의 출력을 가려 조각으로 모은다.
type pipe struct {
	s     *shipper
	stage deploy.LogStage

	mu         sync.Mutex
	stream     *deploy.LogStream
	cur        []byte
	curStarted time.Time
}

// Pipe는 명령 하나의 출력(in)을 끝까지 읽어 가린 줄을 보내고, 실패 분류와 가린 요약을 돌려준다.
// 전송이 느리거나 실패해도 in은 계속 읽는다(보내지 못한 조각은 MaxQueued까지 두고 오래된 것부터 버린다). 가리는 쪽이
// opts.Stall 동안 입력을 받지 못하면(디스크 멈춤 등) 남은 출력은 로그에 넣지 않고 읽기만 해 명령을 막지 않는다.
// 입력이 끝나면 기다리지 않고 못 보낸 조각을 스풀에 둔다(다음 명령이나 flush가 보낸다).
// 로그 폴더를 읽지 못하거나 가릴 값을 읽지 못하면 아무것도 읽지 않고 오류를 돌려준다.
func Pipe(ctx context.Context, dir string, stage deploy.LogStage, what string, in io.Reader, opts Options) (Result, error) {
	if !stage.Valid() {
		return Result{}, errors.New("invalid stage")
	}
	opts = opts.withDefaults()
	s, err := open(dir, opts)
	if err != nil {
		return Result{}, err
	}
	secrets, err := readSecrets(dir, s.token)
	if err != nil {
		return Result{}, err
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	go s.run(run)

	p := &pipe{s: s, stage: stage}
	p.stream = deploy.NewLogStream(secrets, p.addLine)
	p.stream.SetInKey(s.st.InKey)
	p.mu.Lock()
	// 머리 줄은 요약에 넣지 않으므로 LogStream을 거치지 않는다.
	p.addLine(logHeader + secrets.Redact(what))
	p.mu.Unlock()

	tick := time.NewTicker(FlushInterval / 4)
	defer tick.Stop()
	go func() {
		for {
			select {
			case <-run.Done():
				return
			case <-tick.C:
			}
			p.mu.Lock()
			if len(p.cur) > 0 && time.Since(p.curStarted) >= FlushInterval {
				p.seal()
			}
			p.mu.Unlock()
		}
	}()

	// 입력은 이 고루틴이 받고, 가리기는 따로 한다.
	work := make(chan []byte, handOffSlots)
	processed := make(chan struct{})
	go func() {
		defer close(processed)
		for b := range work {
			p.mu.Lock()
			_, _ = p.stream.Write(b)
			p.mu.Unlock()
		}
	}()
	var raw rawTail
	stalled := false
	for {
		buf := make([]byte, readBytes)
		n, err := in.Read(buf)
		if n > 0 {
			raw.add(buf[:n])
			if !stalled {
				stalled = !handOff(work, buf[:n], opts.Stall)
			}
		}
		if err != nil {
			break
		}
	}
	close(work)
	// 분류는 로컬 빌더처럼 원문의 끝 rawTailBytes로 한다.
	result := Result{Code: deploy.Secrets{}.BuildError(raw.String()).Code}
	if !within(processed, opts.Stall) {
		// 가리는 쪽이 아직 멈춰 있다. 기다리지 않고, 다음 명령이 번호를 하나 건너뛰어 빠진 부분을 서버가 알게 한다.
		// 요약은 남기지 않는다.
		_ = writeFile(filepath.Join(dir, "gap"), nil)
		return result, nil
	}
	p.mu.Lock()
	if stalled {
		// 넘기지 못한 출력은 로그에 없다. 끝난 줄만 보내고(미완성 줄은 비밀값의 앞부분일 수 있어 버린다) 번호를 하나
		// 건너뛴다. 요약은 출력의 끝이 아니므로 남기지 않는다.
		p.seal()
		p.skip()
	} else {
		result.Summary = p.stream.Summary()
		p.seal()
	}
	p.mu.Unlock()
	cancel()
	s.spool()
	return result, nil
}

// handOff는 받은 출력을 가리는 쪽에 넘긴다. limit 안에 넘기지 못하면 false다.
func handOff(work chan<- []byte, b []byte, limit time.Duration) bool {
	select {
	case work <- b:
		return true
	default:
	}
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case work <- b:
		return true
	case <-t.C:
		return false
	}
}

// within은 done이 d 안에 닫히는지다.
func within(done <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// rawTail은 원문의 끝 rawTailBytes만 남긴다.
type rawTail struct{ buf []byte }

func (r *rawTail) add(b []byte) {
	r.buf = append(r.buf, b...)
	if len(r.buf) > 2*rawTailBytes {
		r.buf = append(r.buf[:0], r.buf[len(r.buf)-rawTailBytes:]...)
	}
}

func (r *rawTail) String() string {
	return string(r.buf[max(0, len(r.buf)-rawTailBytes):])
}

// addLine은 가린 줄을 받는다. p.mu를 잡은 채 불린다.
func (p *pipe) addLine(line string) {
	if len(p.cur) == 0 {
		p.curStarted = time.Now()
	}
	p.cur = append(p.cur, line...)
	p.cur = append(p.cur, '\n')
	if len(p.cur) >= ChunkBytes {
		p.seal()
	}
}

// seal은 모은 줄을 조각으로 만들어 번호를 매긴다. 번호와 개인 키 상태는 보내기 전에 파일에 적어, 이 처리기가 죽어도
// 다음 명령이 같은 번호를 다시 쓰지 않는다. 적지 못하면 이 명령의 로그는 더 보내지 않는다. p.mu를 잡은 채 부른다.
func (p *pipe) seal() {
	if len(p.cur) == 0 {
		return
	}
	s := p.s
	s.mu.Lock()
	defer s.mu.Unlock()
	c := protocol.LogChunk{Seq: s.st.NextSeq, Stage: p.stage, Body: p.cur}
	p.cur = nil
	next := s.st
	next.NextSeq++
	next.InKey, next.Stage = p.stream.InKey(), p.stage
	if !s.advance(next) {
		return
	}
	if !s.st.Stopped {
		s.push(chunk{LogChunk: c})
	}
}

// skip은 번호 하나를 건너뛰어 서버가 빠진 부분을 알게 한다. p.mu를 잡은 채 부른다.
func (p *pipe) skip() {
	s := p.s
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.st
	next.NextSeq++
	s.advance(next)
}

// Flush는 post_build에서 스풀에 남은 조각과 끝 표시를 opts.Flush 안에 보낸다. 시간 안에 못 보낸 조각은 버린다(서버는
// 빠진 번호로 안다). 마지막 몇 초는 끝 표시에 남긴다.
func Flush(ctx context.Context, dir string, opts Options) error {
	opts = opts.withDefaults()
	s, err := open(dir, opts)
	if err != nil {
		return err
	}
	if s.st.Stopped {
		return nil
	}
	deadline := time.Now().Add(opts.Flush)
	data, cancel := context.WithDeadline(ctx, deadline.Add(-min(2*time.Second, opts.Flush/4)))
	go s.run(data)
	s.waitIdle(data)
	cancel()

	s.mu.Lock()
	stopped := s.st.Stopped
	end := protocol.LogChunk{Seq: s.st.NextSeq, Stage: s.st.Stage, End: true}
	s.st.NextSeq++
	_ = s.saveState()
	s.mu.Unlock()
	if stopped {
		return nil
	}
	last, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for {
		status, err := s.send(last, end)
		if errors.Is(err, errRejected) || (err == nil && status >= 200 && status < 500 && status != 408 && status != 429) {
			return nil
		}
		sleep(last, 200*time.Millisecond)
		if last.Err() != nil {
			return last.Err()
		}
	}
}
