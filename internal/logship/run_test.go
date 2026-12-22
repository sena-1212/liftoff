package logship

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

func runShell(t *testing.T, opts RunOptions, script string) RunResult {
	t.Helper()
	opts.Args = []string{"sh", "-c", script}
	if opts.Stage == "" {
		opts.Stage = deploy.LogStageBuild
	}
	if opts.Timeout == 0 {
		opts.Timeout = time.Minute
	}
	res, err := Run(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// docker build 실패는 원문의 끝 정확히 2000바이트로 분류한다(로컬 빌더와 같다). 그 밖의 플랫폼 문제 표시는 보지 않는다.
func TestRunClassifiesLastRawBytes(t *testing.T) {
	const platform = "connection refused"
	for _, tc := range []struct {
		name  string
		after int // 플랫폼 문제 표시 뒤의 바이트 수
		code  deploy.ReasonCode
	}{
		{"inside the last 2000 bytes", rawTailBytes - len(platform), ""},
		{"one byte outside", rawTailBytes - len(platform) + 1, deploy.BuildFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 표시 뒤에 줄바꿈 없는 x를 after바이트 낸다.
			script := "printf '%s' '" + platform + "'; head -c " + strconv.Itoa(tc.after) + " /dev/zero | tr '\\0' x; exit 1"
			res := runShell(t, RunOptions{What: "docker build"}, script)
			if res.Outcome != OutcomeFailed || res.Code != tc.code {
				t.Fatalf("result = %+v, want failed with code %q", res, tc.code)
			}
		})
	}
}

// 시간 초과는 명령이 제한 시간 안에 끝나지 않은 경우뿐이다. 제한 시간 전에 KILL로 끝난 명령(메모리 부족 등)은 실패다.
// 시간 초과면 명령의 자식도 함께 끝낸다.
func TestRunTimeoutAndKilled(t *testing.T) {
	start := time.Now()
	res := runShell(t, RunOptions{What: "docker build", Timeout: 500 * time.Millisecond}, "sleep 30 & wait")
	// 자식(sleep)도 함께 TERM을 받아 곧 끝난다. 자식이 출력을 쥔 채 남으면 killAfter(5초)를 기다린다.
	if res.Outcome != OutcomeTimeout || time.Since(start) > 3*time.Second {
		t.Fatalf("result = %+v after %s, want a timeout", res, time.Since(start))
	}
	res = runShell(t, RunOptions{What: "docker build", Timeout: 10 * time.Second}, "echo started; kill -KILL $$")
	if res.Outcome != OutcomeFailed || res.Code != deploy.BuildFailed {
		t.Fatalf("result = %+v, want a failure before the limit", res)
	}
	res = runShell(t, RunOptions{What: "docker build"}, "echo done")
	if res.Outcome != OutcomeOK || res.Code != "" {
		t.Fatalf("result = %+v, want ok", res)
	}
}

// 명령이 제한 시간 전에 끝났으면 남은 자식이 출력을 쥐고 있어도 결과는 명령의 것이다. 남은 자식은 정리한다.
func TestRunResultIsTheCommandsWhenChildrenLinger(t *testing.T) {
	start := time.Now()
	res := runShell(t, RunOptions{What: "docker build", Timeout: 2 * time.Second}, "echo 'ERROR: exit code: 2'; sleep 30 & exit 1")
	if res.Outcome != OutcomeFailed || res.Code != deploy.BuildFailed || time.Since(start) > killAfter+3*time.Second {
		t.Fatalf("result = %+v after %s, want the command's failure", res, time.Since(start))
	}
}

// 브랜치가 없다는 원문은 저장소 받기에서만 branch_missing이다.
func TestRunBranchMissing(t *testing.T) {
	script := "echo 'warning: Could not find remote branch x to clone.'; echo 'fatal: Remote branch x not found in upstream origin'; exit 128"
	if res := runShell(t, RunOptions{Stage: deploy.LogStageSource, What: "fetch repository"}, script); res.Code != deploy.BranchMissing {
		t.Fatalf("fetch repository = %+v, want branch_missing", res)
	}
	if res := runShell(t, RunOptions{Stage: deploy.LogStageSource, What: "check out commit abc"}, script); res.Code != "" {
		t.Fatalf("check out = %+v, want no code", res)
	}
}

// 전송 프로세스가 없으면 가릴 값을 모르므로 요약을 남기지 않고 로그도 넘기지 않는다. 결과와 분류는 그대로다.
func TestRunWithoutServer(t *testing.T) {
	for _, socket := range []string{"", t.TempDir() + "/missing"} {
		res := runShell(t, RunOptions{Socket: socket, What: "docker build"}, "echo 'token=abcdef'; echo 'ERROR: exit code: 2'; exit 1")
		if res.Outcome != OutcomeFailed || res.Code != deploy.BuildFailed || res.Summary != "" || res.Shipped {
			t.Fatalf("socket %q: result = %+v, want a classified failure without a summary", socket, res)
		}
	}
}

// 명령을 시작하지 못하면 결과를 낼 수 없다(빌더 쪽 실패).
func TestRunCannotStart(t *testing.T) {
	_, err := Run(t.Context(), RunOptions{Stage: deploy.LogStageBuild, What: "docker build", Timeout: time.Second,
		Args: []string{"/nonexistent/docker"}})
	if err == nil || strings.Contains(err.Error(), "token") {
		t.Fatalf("Run = %v, want an error", err)
	}
}
