package dockerrt

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// recordedLog는 단계와 함께 받은 원문을 모은다.
type recordedLog struct {
	mu     sync.Mutex
	stage  deploy.LogStage
	stages []deploy.LogStage
	text   map[deploy.LogStage]*strings.Builder
}

func (l *recordedLog) Stage(s deploy.LogStage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stage = s
	l.stages = append(l.stages, s)
}

func (l *recordedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.text == nil {
		l.text = map[deploy.LogStage]*strings.Builder{}
	}
	if l.text[l.stage] == nil {
		l.text[l.stage] = &strings.Builder{}
	}
	l.text[l.stage].Write(p)
	return len(p), nil
}

// String은 모든 단계에서 받은 원문이다.
func (l *recordedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var all strings.Builder
	for _, text := range l.text {
		all.WriteString(text.String())
	}
	return all.String()
}

// 빌드 출력은 단계별로 로그에 가고, 실패 이유에는 줄 단위로 가린 끝부분이 남는다(deploy-history-2 완료 기준 1, 4, 10).
func TestBuildWritesOutputToLogByStage(t *testing.T) {
	isolateGit(t)
	repo, sha := dockerfileRepo(t)
	const value = "fake-agent-value"
	stubCommands(t, map[string]string{"docker": "echo 'step 1/2'\nprintf 'login " + value + "\\nno newline at end'\nexit 1"})
	log := &recordedLog{}
	b := Builder{WorkDir: t.TempDir(), SecretEnv: map[string]string{"LIFTOFF_AGENT_TOKEN": value}}
	_, err := b.Build(t.Context(), deploy.BuildRequest{RepoURL: repo, Branch: "main", CommitSHA: sha, Log: log})
	var f *deploy.Failure
	if !errors.As(err, &f) || f.Code != deploy.BuildFailed || f.Detail == nil {
		t.Fatalf("build error = %v", err)
	}
	if f.Detail.Output != "step 1/2\nlogin [redacted]\nno newline at end" || strings.Contains(f.Reason, value) {
		t.Fatalf("failure output = %q, reason %q", f.Detail.Output, f.Reason)
	}
	if len(log.stages) != 2 || log.stages[0] != deploy.LogStageSource || log.stages[1] != deploy.LogStageBuild {
		t.Fatalf("stages = %v", log.stages)
	}
	// 로그에는 명령마다 머리 줄과 원문이 그대로 가고(가리기는 받는 쪽이 한다), 줄바꿈 없이 끝난 출력도 줄로 끝난다.
	// 조용히 끝난 저장소 받기도 소스 단계에 머리 줄이 남는다.
	if got := log.text[deploy.LogStageBuild].String(); got != "==> docker build\nstep 1/2\nlogin "+value+"\nno newline at end\n" {
		t.Fatalf("build stage log = %q", got)
	}
	if got := log.text[deploy.LogStageSource].String(); !strings.HasPrefix(got, "==> fetch repository\n") {
		t.Fatalf("source stage log = %q", got)
	}
}
