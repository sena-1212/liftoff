package logship

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

const (
	// rawTailBytes는 실패 분류에 쓰는 원문 끝부분의 크기다(로컬 빌더와 같다).
	rawTailBytes = 2000
	// killAfter는 시간 초과로 TERM을 보낸 뒤 KILL까지 기다리는 시간이다(build.sh의 timeout --kill-after=5s와 같다).
	// 명령이 끝난 뒤 남은 자식이 출력을 쥐고 있어도 이만큼만 기다린다(로컬 빌더의 WaitDelay와 같다).
	killAfter = 5 * time.Second
	// helloTimeout은 전송 프로세스에 붙는 데, doneTimeout은 명령이 끝난 뒤 남은 줄을 넘기는 데 기다리는 상한이다.
	// 넘으면 이 명령의 로그는 끝까지 넘기지 못한 것으로 보고 빌드 결과는 그대로 낸다.
	helloTimeout = time.Second
	doneTimeout  = time.Second
	// lineSlots는 전송 프로세스로 넘기기 전에 둘 수 있는 줄 수다. 넘치면 줄을 버리고 번호를 건너뛰게 한다.
	lineSlots = 256
	// logHeader는 명령 하나의 시작을 알리는 머리 줄의 앞부분이다(로컬 빌더와 같다).
	logHeader = "==> "
)

// Outcome은 명령 하나의 결과다.
type Outcome string

const (
	OutcomeOK      Outcome = "ok"
	OutcomeFailed  Outcome = "failed"
	OutcomeTimeout Outcome = "timeout"
)

// RunOptions는 명령 하나의 실행 설정이다.
type RunOptions struct {
	// Socket은 전송 프로세스(Serve)의 소켓이다. 비었거나 닿지 않으면 로그를 넘기지 않고 요약도 남기지 않는다(가릴 값을
	// 모른다). 분류와 결과는 그대로 낸다.
	Socket  string
	Stage   deploy.LogStage
	What    string
	Timeout time.Duration
	Args    []string
}

// RunResult는 명령 하나의 결과와 분류, 보일 수 있는 요약이다.
type RunResult struct {
	Outcome Outcome
	// Code는 실패 사유 코드다. docker build는 원문 끝 rawTailBytes로 분류하고(deploy.BuildError, 비어 있으면 Docker·빌드
	// 머신 문제), 저장소 받기는 브랜치가 없을 때 branch_missing이다.
	Code deploy.ReasonCode
	// Summary는 가린 출력의 끝 deploy.LogSummaryBytes다. 가릴 값을 몰랐으면 비어 있다.
	Summary string
	// Shipped는 이 명령의 로그를 전송 프로세스가 끝까지 받았다는 뜻이다. false면 빌드 스크립트는 남은 명령의 로그를 넘기지
	// 않는다.
	Shipped bool
}

// Run은 명령을 자식으로 실행해 종료값과 시간 초과를 직접 재고, 출력을 가려 전송 프로세스로 넘긴다. 넘기기는 명령을
// 막지 않는다. 네트워크는 쓰지 않는다. 명령을 시작하지 못하면 오류다.
func Run(ctx context.Context, opts RunOptions) (RunResult, error) {
	if len(opts.Args) == 0 || opts.Timeout <= 0 || !opts.Stage.Valid() {
		return RunResult{}, errors.New("invalid run options")
	}
	link := dial(opts.Socket)
	out := &output{link: link}
	if link != nil {
		out.stream = deploy.NewLogStream(link.secrets, out.emit)
		out.stream.SetInKey(link.inKey)
		// 머리 줄은 요약에 넣지 않으므로 LogStream을 거치지 않는다.
		out.emit(logHeader + link.secrets.Redact(opts.What))
		go link.send(opts.Stage)
	}

	cmd := exec.Command(opts.Args[0], opts.Args[1:]...) // #nosec G204 G702 -- 빌드 스크립트가 정한 명령을 셸 없이 실행한다.
	cmd.Stdin = os.Stdin
	// 출력은 파이프로 직접 넘겨 Wait가 명령이 끝난 때 돌아오게 한다(남은 자식이 출력을 쥐고 있어도 종료 시각과 결과는
	// 명령의 것이다).
	pr, pw, err := os.Pipe()
	if err != nil {
		if link != nil {
			link.abort()
		}
		return RunResult{}, err
	}
	defer pr.Close()
	cmd.Stdout, cmd.Stderr = pw, pw
	// 시간 초과면 명령과 그 자식을 함께 끝낸다(coreutils timeout과 같다).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = cmd.Start()
	_ = pw.Close()
	if err != nil {
		if link != nil {
			link.abort()
		}
		return RunResult{}, err
	}
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(out, pr)
		close(copied)
	}()
	timedOut := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		timer := time.NewTimer(opts.Timeout)
		defer timer.Stop()
		select {
		case <-exited:
			return
		case <-ctx.Done():
		case <-timer.C:
			close(timedOut)
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		kill := time.NewTimer(killAfter)
		defer kill.Stop()
		select {
		case <-exited:
		case <-kill.C:
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}()
	err = cmd.Wait()
	close(exited)
	// 남은 자식이 출력을 쥐고 있으면 killAfter만 기다린 뒤 정리한다. 그 뒤의 출력은 받지 않는다.
	select {
	case <-copied:
	case <-time.After(killAfter):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = pr.SetReadDeadline(time.Now())
		<-copied
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)

	res := RunResult{Outcome: OutcomeOK}
	select {
	case <-timedOut:
		// 명령이 제한 시간 안에 끝나지 않았다. 메모리 부족 등으로 먼저 죽었으면 여기에 오지 않는다.
		res.Outcome = OutcomeTimeout
	default:
		var exitErr *exec.ExitError
		switch {
		case err == nil:
		case errors.As(err, &exitErr):
			res.Outcome = OutcomeFailed
		default:
			if link != nil {
				link.abort()
			}
			return RunResult{}, err
		}
	}
	if ctx.Err() != nil {
		if link != nil {
			link.abort()
		}
		return RunResult{}, ctx.Err()
	}
	raw := out.raw.String()
	if res.Outcome == OutcomeFailed {
		switch {
		case opts.What == "docker build":
			res.Code = deploy.Secrets{}.BuildError(raw).Code
		case opts.What == "fetch repository" && strings.Contains(raw, "Remote branch ") && strings.Contains(raw, " not found"):
			res.Code = deploy.BranchMissing
		}
	}
	if link != nil {
		out.mu.Lock()
		res.Summary = out.stream.Summary() // 남은 미완성 줄도 내보낸다.
		inKey := out.stream.InKey()
		out.mu.Unlock()
		res.Shipped = link.finish(inKey)
	}
	return res, nil
}

// output은 명령의 표준 출력과 오류를 함께 받는다. exec가 Write를 한 번에 하나씩 부른다.
type output struct {
	raw    rawTail
	link   *link
	mu     sync.Mutex
	stream *deploy.LogStream
}

func (o *output) Write(p []byte) (int, error) {
	o.raw.add(p)
	if o.link != nil {
		o.mu.Lock()
		_, _ = o.stream.Write(p)
		o.mu.Unlock()
	}
	return len(p), nil
}

// emit은 가린 줄을 넘길 줄에 넣는다. 자리가 없으면 버리고 다음 줄 앞에 번호를 건너뛰게 한다. 기다리지 않는다.
func (o *output) emit(line string) {
	l := o.link
	select {
	case l.lines <- item{line: line, gap: l.dropped}:
		l.dropped = false
	default:
		l.dropped = true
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

func (r *rawTail) String() string { return string(r.buf[max(0, len(r.buf)-rawTailBytes):]) }

type item struct {
	line string
	// gap은 이 줄 앞에서 줄을 버렸다는 뜻이다.
	gap bool
}

// link는 명령 하나 동안 전송 프로세스와 잇는 연결이다.
type link struct {
	conn    net.Conn
	secrets deploy.Secrets
	inKey   bool
	lines   chan item
	dropped bool // emit만 쓴다(output.mu 아래)
	sent    chan bool
	once    sync.Once
}

// dial은 전송 프로세스에 붙어 가릴 값과 앞 명령의 개인 키 상태를 받는다. 닿지 않으면 nil이다.
func dial(socket string) *link {
	if socket == "" {
		return nil
	}
	conn, err := net.DialTimeout("unix", socket, helloTimeout)
	if err != nil {
		return nil
	}
	_ = conn.SetDeadline(time.Now().Add(helloTimeout))
	var hello message
	if json.NewEncoder(conn).Encode(message{Op: opRun}) != nil || json.NewDecoder(conn).Decode(&hello) != nil || !hello.OK {
		_ = conn.Close()
		return nil
	}
	_ = conn.SetDeadline(time.Time{})
	l := &link{conn: conn, secrets: hello.secrets(), inKey: hello.InKey, lines: make(chan item, lineSlots), sent: make(chan bool, 1)}
	return l
}

// secrets는 run 응답의 가릴 값이다. 토큰과 레지스트리도 가린다.
func (m message) secrets() deploy.Secrets {
	var s deploy.Secrets
	s.Add(string(m.Value))
	if m.Registry != "" {
		account, _, _ := strings.Cut(m.Registry, ".")
		s.AddRegistry(m.Registry, account)
	}
	for _, v := range m.Secrets {
		if len(v.User) > 0 {
			s.AddBasic(string(v.User), string(v.Value))
		} else {
			s.Add(string(v.Value))
		}
	}
	return s
}

// send는 넘길 줄을 모아 전송 프로세스로 보낸다. lines가 닫히면 끝난다. 쓰기가 doneTimeout 넘게 막히면 연결을 끊는다.
func (l *link) send(stage deploy.LogStage) {
	enc := json.NewEncoder(l.conn)
	ok := true
	for it := range l.lines {
		if !ok {
			continue
		}
		msg := message{Op: opLines, Stage: stage, Gap: it.gap, Lines: []string{it.line}}
	batch:
		for len(msg.Lines) < 64 {
			select {
			case next, more := <-l.lines:
				if !more {
					break batch
				}
				if next.gap {
					// 버린 줄 뒤의 줄은 다음 메시지에서 번호를 건너뛰고 보낸다.
					ok = l.write(enc, msg)
					msg = message{Op: opLines, Stage: stage, Gap: true}
				}
				msg.Lines = append(msg.Lines, next.line)
			default:
				break batch
			}
		}
		ok = ok && l.write(enc, msg)
	}
	l.sent <- ok
}

func (l *link) write(enc *json.Encoder, msg message) bool {
	_ = l.conn.SetWriteDeadline(time.Now().Add(doneTimeout))
	return enc.Encode(msg) == nil
}

// finish는 남은 줄과 끝 표시(개인 키 상태)를 넘기고 받았다는 답을 doneTimeout 동안 기다린다.
func (l *link) finish(inKey bool) bool {
	deadline := time.Now().Add(doneTimeout)
	gap := l.dropped
	close(l.lines)
	ok := false
	select {
	case ok = <-l.sent:
	case <-time.After(time.Until(deadline)):
	}
	defer l.conn.Close()
	if !ok {
		return false
	}
	_ = l.conn.SetDeadline(deadline)
	var ack message
	if json.NewEncoder(l.conn).Encode(message{Op: opDone, InKey: inKey, Gap: gap}) != nil {
		return false
	}
	return json.NewDecoder(l.conn).Decode(&ack) == nil && ack.OK
}

// abort는 명령을 끝까지 실행하지 못했을 때 연결을 끊는다. 전송 프로세스는 남은 로그를 받지 않는다.
func (l *link) abort() {
	l.once.Do(func() { _ = l.conn.Close() })
}
