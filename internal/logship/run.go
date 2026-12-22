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
	// helloTimeout은 명령을 시작하기 전에 전송 프로세스에 붙어 가릴 값을 받는 상한이다. 넘으면 이 명령의 로그는 넘기지 않고
	// 빌드 결과는 그대로 낸다. 그 뒤로는 전송 프로세스를 기다리지 않는다(줄은 스풀에 쓴다).
	helloTimeout = requestTimeout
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
	// Shipped는 이 명령의 로그를 끝 표시(개인 키 상태)까지 스풀에 다 썼다는 뜻이다. 전송 프로세스가 멈춰 있어도 그렇다.
	// false면 빌드 스크립트는 남은 명령의 로그를 넘기지 않는다.
	Shipped bool
}

// Run은 명령을 자식으로 실행해 종료값과 시간 초과를 직접 재고, 출력을 가려 전송 프로세스의 스풀에 덧붙인다. 명령을
// 시작한 뒤에는 전송 프로세스를 기다리지 않는다. 네트워크는 쓰지 않는다. 명령을 시작하지 못하면 오류다.
func Run(ctx context.Context, opts RunOptions) (RunResult, error) {
	if len(opts.Args) == 0 || opts.Timeout <= 0 || !opts.Stage.Valid() {
		return RunResult{}, errors.New("invalid run options")
	}
	link := dial(opts.Socket, opts.Stage)
	out := &output{link: link, stage: opts.Stage}
	if link != nil {
		out.stream = deploy.NewLogStream(link.secrets, out.emit)
		out.stream.SetInKey(link.inKey)
		// 머리 줄은 요약에 넣지 않으므로 LogStream을 거치지 않는다.
		out.emit(logHeader + link.secrets.Redact(opts.What))
		out.spill()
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
		// 복사가 끝났으므로(copied) stream을 함께 쓰는 고루틴이 없다.
		res.Summary = out.stream.Summary() // 남은 미완성 줄도 내보낸다.
		res.Shipped = link.finish(message{Op: opDone, Stage: opts.Stage, Lines: out.lines, InKey: out.stream.InKey()})
	}
	return res, nil
}

// output은 명령의 표준 출력과 오류를 함께 받는다. io.Copy 고루틴 하나만 Write를 부른다.
type output struct {
	raw    rawTail
	link   *link
	stage  deploy.LogStage
	stream *deploy.LogStream
	lines  []string // 스풀에 아직 쓰지 않은 가린 줄
}

func (o *output) Write(p []byte) (int, error) {
	o.raw.add(p)
	if o.link != nil {
		_, _ = o.stream.Write(p)
		o.spill()
	}
	return len(p), nil
}

// emit은 가린 줄을 모은다.
func (o *output) emit(line string) { o.lines = append(o.lines, line) }

// spill은 모은 줄을 기록 하나로 스풀에 덧붙인다.
func (o *output) spill() {
	if len(o.lines) == 0 {
		return
	}
	o.link.spool.add(message{Op: opLines, Stage: o.stage, Lines: o.lines})
	o.lines = o.lines[:0]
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

// link는 명령 하나 동안 전송 프로세스와 잇는 연결과 스풀이다. 연결은 명령이 끝날 때까지 열어 두어 전송 프로세스가 명령이
// 끝났거나 죽었음을 안다.
type link struct {
	conn    net.Conn
	secrets deploy.Secrets
	inKey   bool
	spool   spoolWriter
	once    sync.Once
}

// dial은 전송 프로세스에 명령의 단계를 알리고 가릴 값, 앞 명령의 개인 키 상태, 스풀 폴더를 받는다. 닿지 않으면 nil이다.
func dial(socket string, stage deploy.LogStage) *link {
	if socket == "" {
		return nil
	}
	deadline := time.Now().Add(helloTimeout)
	conn, err := net.DialTimeout("unix", socket, helloTimeout)
	if err != nil {
		return nil
	}
	_ = conn.SetDeadline(deadline)
	var hello message
	if json.NewEncoder(conn).Encode(message{Op: opRun, Stage: stage}) != nil || json.NewDecoder(conn).Decode(&hello) != nil || !hello.OK || hello.Spool == "" {
		_ = conn.Close()
		return nil
	}
	_ = conn.SetDeadline(time.Time{})
	return &link{conn: conn, secrets: hello.secrets(), inKey: hello.InKey, spool: spoolWriter{dir: hello.Spool}}
}

// secrets는 run 응답의 가릴 값이다. 토큰과 레지스트리도 가린다.
func (m message) secrets() deploy.Secrets {
	var s deploy.Secrets
	s.Add(string(m.Value))
	if m.Registry != "" {
		s.AddRegistry(m.Registry, m.RegistryAccount)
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

// finish는 끝 기록(남은 줄과 개인 키 상태)을 스풀에 쓰고 연결을 닫는다. 전송 프로세스를 기다리지 않는다.
func (l *link) finish(done message) bool {
	l.spool.add(done)
	l.spool.close()
	l.abort()
	return l.spool.err == nil
}

// abort는 연결을 닫는다. 끝 기록 없이 닫으면 전송 프로세스는 남은 로그를 받지 않는다.
func (l *link) abort() {
	l.once.Do(func() {
		_ = l.conn.Close()
		l.spool.close()
	})
}
