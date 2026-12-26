package logship

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

const (
	// 실패 분류에 쓰는 원문 끝부분의 크기.
	rawTailBytes = 2000
	// 시간 초과로 TERM을 보낸 뒤 KILL까지, 또는 명령이 끝난 뒤 남은 자식의 출력을 기다리는 시간.
	killAfter = 5 * time.Second
	// 명령의 시작을 알리는 표시. 로컬 빌더와 같다.
	logHeader = "==> "
)

// Outcome은 명령의 결과다.
type Outcome string

const (
	OutcomeOK      Outcome = "ok"
	OutcomeFailed  Outcome = "failed"
	OutcomeTimeout Outcome = "timeout"
)

// RunOptions는 명령 하나의 실행 설정이다.
type RunOptions struct {
	// serve의 소켓 경로. 그 폴더가 로그 폴더이며 소켓에는 연결하지 않는다.
	// 폴더의 파일을 읽지 못하면 가릴 값을 모르므로 로그와 요약을 남기지 않는다.
	Socket string
	Stage  deploy.LogStage
	// 머리 줄과 분류에 쓰는 이름. 비면 머리 줄을 쓰지 않고 분류하지 않는다.
	What string
	// 출력을 로그에 남기지 않는다. 요약과 원문의 끝부분만 돌려준다.
	Quiet   bool
	Timeout time.Duration
	Args    []string
}

// RunResult는 명령의 결과와 분류, 보일 수 있는 요약이다.
type RunResult struct {
	Outcome Outcome
	// 실패 사유 코드. docker build는 원문 끝으로 분류하고, 저장소 받기는 브랜치가 없을 때 branch_missing이다.
	Code deploy.ReasonCode
	// 가린 출력의 끝부분. 가릴 값을 몰랐으면 비어 있다.
	Summary string
	// 가리지 않은 출력의 끝부분. 분류에만 쓴다.
	Raw string
	// 로그를 스풀에 끝까지 쓰고 개인 키 상태를 다음 명령에 넘겼다는 뜻이다. false면 빌드 스크립트는 남은 명령의 로그를 넘기지 않는다.
	Shipped bool
}

// Run은 명령을 자식으로 실행하고, 출력을 가려 스풀에 덧붙인다. serve를 기다리지 않고 네트워크도 쓰지 않는다.
// 명령을 시작하지 못하면 오류다.
func Run(ctx context.Context, opts RunOptions) (RunResult, error) {
	if len(opts.Args) == 0 || opts.Timeout <= 0 || !opts.Stage.Valid() {
		return RunResult{}, errors.New("invalid run options")
	}
	link := open(opts.Socket)
	out := &output{link: link, stage: opts.Stage}
	if link != nil {
		emit := out.emit
		if opts.Quiet {
			emit = nil
		}
		out.stream = deploy.NewLogStream(link.secrets, emit)
		out.stream.SetInKey(link.inKey)
		if opts.What != "" {
			// 머리 줄은 요약에 넣지 않으므로 LogStream을 거치지 않는다.
			out.emit(logHeader + link.secrets.Redact(opts.What))
			out.spill()
		}
	}

	cmd := exec.Command(opts.Args[0], opts.Args[1:]...) // #nosec G204 G702 -- 빌드 스크립트가 정한 명령을 셸 없이 실행한다.
	cmd.Stdin = os.Stdin
	// 파이프로 직접 넘겨, 남은 자식이 출력을 쥐고 있어도 명령이 끝난 때 Wait가 돌아오게 한다.
	pr, pw, err := os.Pipe()
	if err != nil {
		if link != nil {
			link.abort()
		}
		return RunResult{}, err
	}
	defer pr.Close()
	cmd.Stdout, cmd.Stderr = pw, pw
	// 시간 초과면 명령과 그 자식을 함께 끝낸다.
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
	// 남은 자식이 출력을 쥐고 있으면 killAfter만 기다린 뒤 정리한다.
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
	res.Raw = raw
	if res.Outcome == OutcomeFailed {
		switch {
		case opts.What == "docker build":
			res.Code = deploy.Secrets{}.BuildError(raw).Code
		case opts.What == "fetch repository" && strings.Contains(raw, "Remote branch ") && strings.Contains(raw, " not found"):
			res.Code = deploy.BranchMissing
		}
	}
	if link != nil {
		// 복사가 끝나 stream을 함께 쓰는 고루틴이 없다.
		res.Summary = out.stream.Summary() // 남은 미완성 줄도 내보낸다.
		res.Shipped = link.finish(message{Op: opDone, Stage: opts.Stage, Lines: out.lines, InKey: out.stream.InKey()})
	}
	return res, nil
}

// WriteText는 글을 가려 스풀에 덧붙이고, 가린 끝부분과 끝까지 썼는지를 돌려준다. 가릴 값을 모르면 남기지 않는다.
func WriteText(socket string, stage deploy.LogStage, text string) (summary string, shipped bool) {
	link := open(socket)
	if link == nil {
		return "", false
	}
	out := &output{link: link, stage: stage}
	out.stream = deploy.NewLogStream(link.secrets, out.emit)
	out.stream.SetInKey(link.inKey)
	_, _ = out.Write([]byte(text))
	summary = out.stream.Summary()
	return summary, link.finish(message{Op: opDone, Stage: stage, Lines: out.lines, InKey: out.stream.InKey()})
}

// output은 명령의 표준 출력과 오류를 함께 받는다.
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

// link는 명령 하나가 쓰는 가릴 값, 개인 키 상태, 스풀이다.
type link struct {
	dir     string
	secrets deploy.Secrets
	inKey   bool
	spool   *spoolWriter
}

// open은 로그 폴더의 가릴 값과 상태를 읽는다. 하나라도 읽지 못하면 nil이고 출력은 어디에도 쓰지 않는다.
func open(socket string) *link {
	if socket == "" {
		return nil
	}
	dir := filepath.Dir(socket)
	secrets, err := readSecrets(dir)
	if err != nil {
		return nil
	}
	st, err := readState(dir)
	if err != nil {
		return nil
	}
	spool, err := newSpoolWriter(filepath.Join(dir, spoolDir), st.Segment)
	if err != nil {
		return nil
	}
	return &link{dir: dir, secrets: secrets, inKey: st.InKey, spool: spool}
}

// finish는 끝 기록을 쓰고 다음 명령에 상태를 넘긴다.
func (l *link) finish(done message) bool {
	l.spool.add(done)
	l.spool.close()
	if l.spool.err != nil {
		return false
	}
	return writeState(l.dir, runState{Segment: l.spool.next, InKey: done.InKey}) == nil
}

// abort는 끝 기록 없이 스풀을 닫는다. serve는 끝 표시를 보내지 않는다.
func (l *link) abort() { l.spool.close() }
