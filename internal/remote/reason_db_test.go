package remote

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/dockerrt"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// testRegistryHost는 두 빌더가 이미지를 올리는 ECR 주소다(CodeBuild 시험의 레지스트리와 같다).
const testRegistryHost = testAccount + ".dkr.ecr.ap-southeast-2.amazonaws.com"

// rawBuildOutput은 사용자 코드 때문에 실패한 빌드의 출력 끝이다. 레지스트리 주소·계정 ID·접근 키 ID가 들어 있다.
const rawBuildOutput = "#7 [3/4] RUN make\n#7 pushing " + testRegistryHost + "/liftoff-apps/7-site:abc\n#7 AWS_ACCESS_KEY_ID=" + testAccessKeyID + "\n#7 error: undefined: handler"

// redactedBuildOutput은 빌드 방식과 관계없이 사용자에게 보이는 빌드 출력이다(기준 10·16).
const redactedBuildOutput = "#7 [3/4] RUN make\n#7 pushing [registry]/liftoff-apps/7-site:abc\n#7 AWS_ACCESS_KEY_ID=[redacted]\n#7 error: undefined: handler"

// codeBuildOutcome은 CodeBuild가 알리는 빌드 결과다. 비어 있으면 이미지를 올린 성공이다.
type codeBuildOutcome struct {
	env    map[string]string // build.sh가 내보낸 값. LIFTOFF_RESULT=failed면 실패를 알린 것이다
	broken bool              // 결과를 내보내지 못하고 BUILD 단계에서 실패
}

// scriptFailure는 build.sh가 실패를 알리는 값이다(fail 함수와 같은 형식).
func scriptFailure(reason string, code deploy.ReasonCode) codeBuildOutcome {
	return codeBuildOutcome{env: map[string]string{"LIFTOFF_RESULT": "failed", "LIFTOFF_FAILURE": base64Text(reason), "LIFTOFF_FAILURE_CODE": string(code)}}
}

// reasonCase는 실패를 실제로 만들어 사용자 API로 읽는 경우다. 기록은 직접 넣지 않는다.
// 로컬 Docker 방식은 localBuild로 에이전트의 빌드 실패를, CodeBuild 방식은 codebuild로 같은 실패를 만든다.
// agent와 github는 두 방식이 함께 쓰는 에이전트(시작·전환)와 빌드 전 확인을 바꾼다.
type reasonCase struct {
	name       string
	github     githubMode
	agent      func(*fakeAgent)
	localBuild func(deploy.BuildRequest) *deploy.Failure
	codebuild  codeBuildOutcome
	status     store.Status
	code       deploy.ReasonCode
	detail     map[string]any
}

func timedOut() *deploy.Failure {
	f := deploy.Failf("docker build timed out after 20m0s")
	f.Code, f.Detail = deploy.BuildTimeout, &deploy.ReasonDetail{TimeoutSeconds: 1200}
	return f
}

// reasonCases는 기준 10~14의 이유다. 같은 실패는 두 빌드 방식에서 같은 코드·같은 가린 출력이어야 한다.
var reasonCases = []reasonCase{
	{name: "build failed", status: store.StatusFailed, code: deploy.BuildFailed, detail: map[string]any{"output": redactedBuildOutput},
		// 에이전트의 빌더(dockerrt)는 출력 끝을 가린 뒤 분류한다.
		localBuild: func(deploy.BuildRequest) *deploy.Failure { return deploy.BuildError(deploy.Redact(rawBuildOutput)) },
		codebuild:  scriptFailure("docker build failed: "+rawBuildOutput, deploy.BuildFailed)},
	{name: "build timeout", status: store.StatusFailed, code: deploy.BuildTimeout, detail: map[string]any{"timeout_seconds": float64(1200)},
		localBuild: func(deploy.BuildRequest) *deploy.Failure { return timedOut() },
		codebuild:  scriptFailure("docker build timed out after 20m0s", deploy.BuildTimeout)},
	{name: "Dockerfile missing", status: store.StatusFailed, code: deploy.DockerfileMissing,
		localBuild: func(req deploy.BuildRequest) *deploy.Failure {
			return deploy.Failf("Dockerfile not found at commit %s", req.CommitSHA).WithCode(deploy.DockerfileMissing)
		},
		codebuild: scriptFailure("Dockerfile not found at the repository root", deploy.DockerfileMissing)},
	{name: "language not found", status: store.StatusFailed, code: deploy.BuildMethodMissing,
		localBuild: func(deploy.BuildRequest) *deploy.Failure {
			return deploy.Failf("could not find how to build the app").WithCode(deploy.BuildMethodMissing)
		},
		codebuild: scriptFailure("could not find how to build the app", deploy.BuildMethodMissing)},
	{name: "start command not found", status: store.StatusFailed, code: deploy.StartCommandMissing,
		localBuild: func(deploy.BuildRequest) *deploy.Failure {
			return deploy.Failf("could not find the start command").WithCode(deploy.StartCommandMissing)
		},
		codebuild: scriptFailure("could not find the start command", deploy.StartCommandMissing)},
	{name: "branch removed before the build", status: store.StatusFailed, code: deploy.BranchMissing,
		localBuild: func(deploy.BuildRequest) *deploy.Failure {
			return deploy.Failf("branch %q not found on remote", "main").WithCode(deploy.BranchMissing)
		},
		codebuild: scriptFailure("fetch repository failed: fatal: Remote branch main not found", deploy.BranchMissing)},
	{name: "repository access lost while fetching", status: store.StatusFailed, code: deploy.AccessLost,
		localBuild: func(deploy.BuildRequest) *deploy.Failure {
			return deploy.Failf("repository access lost").WithCode(deploy.AccessLost)
		},
		codebuild: scriptFailure("repository access lost", deploy.AccessLost)},
	{name: "GitHub unavailable while fetching", status: store.StatusFailed, code: deploy.GitHubUnavailable,
		localBuild: func(deploy.BuildRequest) *deploy.Failure {
			return deploy.Failf("could not get the repository credential from GitHub").WithCode(deploy.GitHubUnavailable)
		},
		codebuild: scriptFailure("could not get the repository credential from GitHub", deploy.GitHubUnavailable)},
	{name: "registry failure", status: store.StatusFailed, code: deploy.Liftoff,
		localBuild: func(deploy.BuildRequest) *deploy.Failure {
			return deploy.BuildError(deploy.Redact("failed to authorize: " + testRegistryHost + " 403 Forbidden " + testAccessKeyID))
		},
		codebuild: scriptFailure("docker push failed: denied: "+testRegistryHost+" "+testAccessKeyID, "")},
	{name: "build service failure", status: store.StatusFailed, code: deploy.Liftoff,
		localBuild: func(deploy.BuildRequest) *deploy.Failure {
			return deploy.Failf("fetch repository: exec: \"git\": executable file not found in $PATH on %s", testInternalIP)
		},
		codebuild: codeBuildOutcome{broken: true}},
	{name: "start failed", status: store.StatusFailed, code: deploy.StartFailed,
		agent: func(a *fakeAgent) {
			a.startFailure = deploy.Failf("could not execute image command").WithCode(deploy.StartFailed)
		}},
	{name: "proxy failure", status: store.StatusFailed, code: deploy.Liftoff,
		agent: func(a *fakeAgent) {
			a.proxyRejects = "kamal-proxy at " + testInternalIP + " refused liftoff-site-9: " + testInstallToken
		}},
	{name: "agent failure", status: store.StatusFailed, code: deploy.Liftoff,
		agent: func(a *fakeAgent) {
			a.startFailure = deploy.Failf("create container liftoff-site-3: Error response from daemon: dial %s", testInternalIP)
		}},
	{name: "branch missing at the check", github: githubNoBranch, status: store.StatusFailed, code: deploy.BranchMissing},
	{name: "owner lost access to the private repository", github: githubOwnerLost, status: store.StatusFailed, code: deploy.OwnerAccessLost},
	{name: "repository access lost", github: githubRemoved, status: store.StatusFailed, code: deploy.AccessLost},
}

// runReasonCase는 builder로 빌드하는 서버에서 c의 실패를 만들고, 앱 화면과 목록이 같은 이유를 보이는지 본다.
// builder가 nil이면 에이전트가 빌드한다(로컬 Docker 방식).
func runReasonCase(t *testing.T, c reasonCase, builder deploy.Builder) {
	f := startUserRunner(t, false, func(r *Runner) { r.Builder = builder })
	f.gh.set("site", c.github)
	f.agent.set(func(a *fakeAgent) {
		if c.agent != nil {
			c.agent(a)
		}
		if builder == nil {
			a.buildFailure = c.localBuild
			a.buildTiming = func() *deploy.BuildTiming {
				return &deploy.BuildTiming{StartedAt: time.Now().Add(-30 * time.Second), FinishedAt: time.Now()}
			}
		}
	})
	owner, browser := f.user(1, "owner")
	created := f.userApp(owner, "site")
	h := f.apiServer("api-1", f.st, nil)
	f.eventually("the first deployment ends", func() bool {
		s := f.deployment(created.Last.ID).Status
		return s != store.StatusQueued && s != store.StatusRunning && s != store.StatusVerifying
	})
	if builder != nil {
		f.noAgentBuild()
	}
	if c.localBuild != nil {
		// 사용자의 코드나 저장소 때문에 실패한 빌드만 주인의 빌드 시간에 센다.
		var charge string
		if err := f.st.Pool().QueryRow(t.Context(), `SELECT build_charge FROM deployments WHERE id = $1`, created.Last.ID).Scan(&charge); err != nil {
			t.Fatal(err)
		}
		if want := map[bool]string{true: "waived", false: "charged"}[c.code == deploy.Liftoff || c.code == deploy.GitHubUnavailable]; charge != want {
			t.Errorf("build charge = %q, want %q", charge, want)
		}
	}
	detail := browser.app(h, "site")
	list := browser.do(h, "GET", "/api/apps", "")
	history := browser.do(h, "GET", "/api/deployments", "")
	item := browser.do(h, "GET", fmt.Sprintf("/api/deployments/%d", created.Last.ID), "")
	if history.status != 200 || item.status != 200 || strings.Contains(history.raw, "failure_reason") || strings.Contains(item.raw, "failure_reason") || strings.Contains(history.raw, `"output"`) {
		t.Fatalf("배포 이력 %d %s, 상세 %d %s", history.status, history.raw, item.status, item.raw)
	}
	for where, last := range map[string]any{
		"app": field(detail.body, "last_deployment"), "list": field(list.body, "apps", "0", "last_deployment"),
		"history": field(history.body, "deployments", "0"), "deployment": item.body,
	} {
		if field(last, "id") != float64(created.Last.ID) || field(last, "status") != string(c.status) || field(last, "reason", "code") != string(c.code) {
			t.Errorf("%s: last deployment = %v, want %s %s", where, last, c.status, c.code)
		}
		if where == "history" && c.code == deploy.BuildFailed {
			if field(last, "reason", "detail") != nil {
				t.Errorf("목록에 빌드 출력이 있음: %v", last)
			}
			continue
		}
		got, _ := field(last, "reason", "detail").(map[string]any)
		if len(got) != 0 || len(c.detail) != 0 {
			if !reflect.DeepEqual(got, c.detail) {
				t.Errorf("%s: reason detail = %#v, want %#v", where, got, c.detail)
			}
		}
	}
	if field(detail.body, "service_state") != "none" || field(detail.body, "serving_version") != nil {
		t.Errorf("a failed first deployment shows a serving version: %s", detail.raw)
	}
}

func base64Text(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// 기준 10~14·16(로컬 Docker 방식): 에이전트·프록시·GitHub의 실패로 끝난 배포를 사용자 API로 읽으면 이유 코드와 보여도 되는 세부값만 나온다.
// CodeBuild 방식은 같은 표를 TestUserAPIReasonsCodeBuild가 돌린다.
func TestUserAPIReasonsLocalDocker(t *testing.T) {
	for _, c := range reasonCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runReasonCase(t, c, nil)
		})
	}
}

// 기준 12·15: GitHub 확인이 계속 실패하면 재시도하는 동안은 GitHub 확인 대기로, 재시도를 다 쓰면 GitHub 확인 실패로 보인다.
// 재시도 간격은 DB 시계로 센다.
func TestUserAPIGitHubRetries(t *testing.T) {
	f := startUserRunner(t, true, func(*Runner) {})
	f.gh.set("site", githubUnavailable)
	owner, browser := f.user(1, "owner")
	created := f.userApp(owner, "site")
	app := store.App{ID: created.ID}
	h := f.apiServer("api-1", f.st, nil)
	f.eventually("the check is retried", func() bool {
		return field(browser.app(h, "site").body, "last_deployment", "reason", "code") == "wait_github"
	})
	got := browser.app(h, "site")
	list := browser.do(h, "GET", "/api/apps", "")
	if field(got.body, "last_deployment", "status") != "queued" || field(list.body, "apps", "0", "last_deployment", "reason", "code") != "wait_github" {
		t.Fatalf("while retrying: app %s, list %s", got.raw, list.raw)
	}
	for i := 0; f.status(created.Last.ID) != string(store.StatusFailed); i++ {
		if i == 10 {
			t.Fatalf("still %s after %d retries", f.status(created.Last.ID), i)
		}
		f.waitReleased(app)
		ended := f.turnsEnded(app)
		f.clock.Advance(61 * time.Second)
		f.eventually("the next check", func() bool {
			return f.turnsEnded(app) > ended || f.status(created.Last.ID) == string(store.StatusFailed)
		})
	}
	last := field(browser.app(h, "site").body, "last_deployment")
	if field(last, "status") != "failed" || field(last, "reason", "code") != "github_unavailable" || field(last, "reason", "detail") != nil {
		t.Fatalf("after the retries: %v", last)
	}
	if f.agent.commandsOf(queue.CommandBuild, "site") != nil {
		t.Fatal("built although GitHub could not be checked")
	}
}

// 기준 15·16: 에이전트가 연결되지 않아 기다리는 배포는 Liftoff 쪽 문제로 기다리는 중으로 보이고, 머신 이름은 응답에 나오지 않는다.
func TestUserAPIWaitLiftoffHidesMachine(t *testing.T) {
	f := startUserRunner(t, false, func(r *Runner) { fixtureQueue(r).CommandSilence = 5 * time.Second })
	ctx := t.Context()
	if err := f.agent.starveNow(ctx, starveUnknown); err != nil {
		t.Fatal(err)
	}
	f.eventually("the agent is seen as disconnected", func() bool {
		var gone bool
		err := f.st.Pool().QueryRow(ctx, `SELECT agent_seen_at < now() - make_interval(secs => $1) FROM machines WHERE id = $2`,
			f.agent.q.CommandSilence.Seconds()+1, f.agent.machine).Scan(&gone)
		return err == nil && gone
	})
	owner, browser := f.user(1, "owner")
	created := f.userApp(owner, "site")
	const machine = "ip-10-0-3-7.ap-southeast-2.compute.internal"
	if _, err := f.st.Pool().Exec(ctx, `UPDATE machines SET name = $2 WHERE id = $1`, f.agent.machine, machine); err != nil {
		t.Fatal(err)
	}
	h := f.apiServer("api-1", f.st, nil)
	f.eventually("waiting for Liftoff", func() bool {
		return field(browser.app(h, "site").body, "last_deployment", "reason", "code") == "wait_liftoff"
	})
	for _, path := range []string{"/api/apps/site", "/api/apps"} {
		got := browser.do(h, "GET", path, "")
		if strings.Contains(got.raw, machine) || strings.Contains(got.raw, "agent") {
			t.Errorf("GET %s shows the machine: %s", path, got.raw)
		}
	}
	if d := f.deployment(created.Last.ID); d.Status != store.StatusQueued {
		t.Fatalf("deployment = %+v", d)
	}
}

// 기준 12: 관리자 재개를 기다리는 동안 확인 중이던 새 배포가 서비스되면, 재개는 더 새 배포에 밀린 건너뜀으로 보인다.
func TestUserAPISupersededRestore(t *testing.T) {
	f := startUserRunner(t, false, func(*Runner) {})
	ctx := t.Context()
	owner, browser := f.user(1, "owner")
	created := f.userApp(owner, "site")
	app := store.App{ID: created.ID, Name: "site"}
	f.eventually("the first deployment serves", func() bool { return f.servingID(app) == created.Last.ID })
	h := f.apiServer("api-1", f.st, nil)
	// 전환 응답을 잃고 그 뒤 조회도 못 해 새 배포는 확인 중에 머문다.
	f.gh.set("site", githubAdvanced)
	f.agent.set(func(a *fakeAgent) {
		a.loseSwitchResult = true
		a.afterGrant = func(cmd queue.Command) {
			if cmd.Kind == queue.CommandSwitch {
				f.agent.set(func(a *fakeAgent) { a.observeFails = true })
			}
		}
	})
	accepted := browser.do(h, "POST", fmt.Sprintf("/api/apps/site/deployments?id=%d", created.ID), "")
	if accepted.status != 202 {
		t.Fatalf("deploy latest = %d %s", accepted.status, accepted.raw)
	}
	newer := int64(field(accepted.body, "deployment_id").(float64))
	f.eventually("the new deployment is verifying", func() bool { return f.status(newer) == string(store.StatusVerifying) })
	admin := queue.New(f.st, "admin")
	if err := admin.TakeDown(ctx, created.ID, "maintenance", f.admin, 0); err != nil {
		t.Fatal(err)
	}
	restore, err := admin.Restore(ctx, created.ID, 1)
	if err != nil || restore == nil {
		t.Fatal(restore, err)
	}
	f.agent.set(func(a *fakeAgent) { a.loseSwitchResult, a.observeFails, a.afterGrant = false, false, nil })
	f.eventually("the restore is superseded", func() bool { return f.status(*restore) != string(store.StatusQueued) })
	got := browser.app(h, "site")
	last := field(got.body, "last_deployment")
	if field(last, "id") != float64(*restore) || field(last, "status") != "skipped" || field(last, "reason", "code") != "superseded" {
		t.Fatalf("last deployment = %v", last)
	}
	if field(got.body, "service_state") != "serving" || field(got.body, "serving_version", "commit_sha") != advancedHead {
		t.Fatalf("serving = %s", got.raw)
	}
}

func TestStoredBuildSecretsLocalDocker(t *testing.T) {
	const token = "sample-agent-value"
	bin := t.TempDir()
	for name, body := range map[string]string{
		"git": `for arg; do last="$arg"; done
case " $* " in
*" clone "*) mkdir -p "$last" && touch "$last/Dockerfile" ;;
esac`,
		"docker": "echo '" + token + " " + base64Text(token) + "'\necho 'last error'\nexit 1",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	b := &dockerrt.Builder{SecretEnv: map[string]string{"LIFTOFF_AGENT_TOKEN": token}}
	checkStoredBuildSecrets(t, nil, func(req deploy.BuildRequest) *deploy.Failure {
		_, err := b.Build(t.Context(), req)
		var f *deploy.Failure
		if !errors.As(err, &f) {
			return deploy.Failf("expected docker failure, got %v", err)
		}
		return f
	}, token)
}

func checkStoredBuildSecrets(t *testing.T, builder deploy.Builder, local func(deploy.BuildRequest) *deploy.Failure, value string) {
	t.Helper()
	f := startUserRunner(t, false, func(r *Runner) { r.Builder = builder })
	f.agent.set(func(a *fakeAgent) { a.buildFailure = local })
	owner, browser := f.user(1, "owner")
	created := f.userApp(owner, "site")
	id := created.Last.ID
	f.eventually("build failed", func() bool { return f.deployment(id).Status == store.StatusFailed })
	var reason, detail string
	if err := f.st.Pool().QueryRow(t.Context(), `SELECT failure_reason,reason_detail::text FROM deployments WHERE id=$1`, id).Scan(&reason, &detail); err != nil {
		t.Fatal(err)
	}
	check := func(where, text string, wantOutput bool) {
		t.Helper()
		if strings.Contains(text, value) || strings.Contains(text, base64Text(value)) || (wantOutput && !strings.Contains(text, "last error")) {
			t.Errorf("%s: %s", where, text)
		}
	}
	check("failure_reason", reason, true)
	check("reason_detail", detail, true)
	h := f.apiServer("api-1", f.st, nil)
	for _, path := range []string{"/api/apps/site", "/api/apps", "/api/deployments", fmt.Sprintf("/api/deployments/%d", id)} {
		got := browser.do(h, "GET", path, "")
		if got.status != 200 {
			t.Fatalf("%s: %d", path, got.status)
		}
		check(path, got.raw, path != "/api/deployments")
	}
}
