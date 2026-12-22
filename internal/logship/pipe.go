package logship

import (
	"context"
	"errors"
	"io"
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
	raw        []byte // 분류용 원문 끝부분
}

// Pipe는 명령 하나의 출력(in)을 끝까지 읽어 가린 줄을 보내고, 실패 분류와 가린 요약을 돌려준다.
// 전송이 느리거나 실패해도 in은 계속 읽는다(보내지 못한 조각은 MaxQueued까지 두고 오래된 것부터 버린다).
// 입력이 끝나면 opts.Drain 동안 남은 조각을 보내 보고, 못 보낸 것은 스풀에 둔다.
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

	buf := make([]byte, 64<<10)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			p.mu.Lock()
			p.keepRaw(buf[:n])
			_, _ = p.stream.Write(buf[:n])
			p.mu.Unlock()
		}
		if err != nil {
			break
		}
	}
	p.mu.Lock()
	result := Result{Summary: p.stream.Summary(), Code: deploy.Secrets{}.BuildError(string(p.raw)).Code}
	p.seal()
	p.mu.Unlock()

	drain, done := context.WithTimeout(ctx, opts.Drain)
	s.waitIdle(drain)
	done()
	cancel()
	s.spool()
	return result, nil
}

// keepRaw는 원문의 끝 rawTailBytes만 남긴다. p.mu를 잡은 채 부른다.
func (p *pipe) keepRaw(b []byte) {
	p.raw = append(p.raw, b...)
	if len(p.raw) > 2*rawTailBytes {
		p.raw = append(p.raw[:0], p.raw[len(p.raw)-rawTailBytes:]...)
	}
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

// seal은 모은 줄을 조각으로 만들어 번호를 매긴다. 번호와 개인 키 상태는 바로 파일에 적어, 이 처리기가 죽어도 다음
// 명령이 같은 번호를 다시 쓰지 않는다. p.mu를 잡은 채 부른다.
func (p *pipe) seal() {
	if len(p.cur) == 0 {
		return
	}
	s := p.s
	s.mu.Lock()
	defer s.mu.Unlock()
	c := protocol.LogChunk{Seq: s.st.NextSeq, Stage: p.stage, Body: p.cur}
	s.st.NextSeq++
	s.st.InKey, s.st.Stage = p.stream.InKey(), p.stage
	p.cur = nil
	_ = s.saveState()
	if !s.st.Stopped {
		s.push(chunk{LogChunk: c})
	}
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
