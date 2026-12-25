package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/appenv"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// saveEnv는 이름=값을 비밀값으로 저장한다.
func (f *logFixture) saveEnv(app store.UserApp, vars ...string) {
	f.t.Helper()
	var change appenv.Change
	for _, v := range vars {
		name, value, _ := strings.Cut(v, "=")
		change.Set = append(change.Set, appenv.Set{Name: name, Value: &value})
	}
	if _, err := f.a.store.SaveAppEnv(f.t.Context(), f.a.api.Secrets, f.ownerID, app.ID, app.Name, change); err != nil {
		f.t.Fatal(err)
	}
}

// envWork는 환경 변수를 받을 수 있는 일 하나다: 에이전트의 빌드, 에이전트의 실행, 외부 빌드.
type envWork struct {
	path, token, body string
	command           string // 외부 빌드면 비어 있다
}

func (w envWork) ask(f *sourceFixture, s *webServer) (int, map[string]any) {
	return f.post(s, w.path, w.token, "", w.body)
}

// envCommand는 job의 명령을 에이전트가 가져가게 하고, 빌드면 시작까지 시킨다.
func (f *sourceFixture) envCommand(job queue.Job, kind queue.CommandKind) envWork {
	f.t.Helper()
	var payload any = deploy.ContainerSpec{AppID: job.AppID, DeploymentID: job.DeploymentID, HasEnv: job.HasEnv}
	if kind == queue.CommandBuild {
		payload = deploy.BuildRequest{AppID: job.AppID, DeploymentID: job.DeploymentID, HasEnv: job.HasEnv}
	}
	id, err := f.q.CreateCommand(f.t.Context(), job, kind, payload)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.q.Poll(f.t.Context(), f.machine, "agent", nil, nil); err != nil {
		f.t.Fatal(err)
	}
	if kind == queue.CommandBuild {
		f.grant(id)
	}
	return envWork{path: "/agent/v1/commands/" + id + "/env", token: f.machineToken, body: `{"instance_id":"agent"}`, command: id}
}

func (f *sourceFixture) grant(id string) {
	f.t.Helper()
	if ok, err := f.q.Grant(f.t.Context(), f.machine, id, "agent", "", nil); err != nil || !ok {
		f.t.Fatalf("grant = %v, %v", ok, err)
	}
}

// eachEnvWork는 같은 시험을 세 가지 일로 돌린다.
func eachEnvWork(t *testing.T, run func(t *testing.T, f *sourceFixture, start func(queue.Job) envWork)) {
	for name, start := range map[string]func(f *sourceFixture, job queue.Job) envWork{
		"agent build": func(f *sourceFixture, job queue.Job) envWork { return f.envCommand(job, queue.CommandBuild) },
		"agent start": func(f *sourceFixture, job queue.Job) envWork { return f.envCommand(job, queue.CommandStart) },
		"external build": func(f *sourceFixture, job queue.Job) envWork {
			f.externalSource(job)
			return envWork{path: "/build/v1/env", token: testProof + externalID(job)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSourceFixture(t)
			run(t, f, func(job queue.Job) envWork { return start(f, job) })
		})
	}
}

func wantVars(t *testing.T, what string, status int, resp map[string]any, want ...string) {
	t.Helper()
	var got []string
	vars, _ := resp["vars"].([]any)
	for _, v := range vars {
		got = append(got, fmt.Sprintf("%v=%v:%v", field(v, "name"), field(v, "value"), field(v, "secret")))
	}
	if status != 200 || !slices.Equal(got, want) {
		t.Errorf("%s = %d %v, want %q", what, status, resp, want)
	}
}

// wantNoVars는 거절했고 응답 어디에도 값이 없는지 본다.
func wantNoVars(t *testing.T, what string, status int, resp map[string]any, wantStatus int, code string) {
	t.Helper()
	if status != wantStatus || field(resp, "error", "code") != code || resp["vars"] != nil || strings.Contains(fmt.Sprint(resp), "fixed-") {
		t.Errorf("%s = %d %v, want %d %s", what, status, resp, wantStatus, code)
	}
}

// 기준 12·24: 진행 중인 일은 어느 서버에서나 자기 배포가 시작할 때의 값만 받는다. 앱의 값을 다시 저장하거나 다른 앱의 배포가 돌아도 같다.
func TestDeploymentEnvWhileRunning(t *testing.T) {
	eachEnvWork(t, func(t *testing.T, f *sourceFixture, start func(queue.Job) envWork) {
		first, owner := f.createApp("first", 41), f.ownerID
		f.saveEnv(first, "API_KEY=fixed-one", "PORT=9090", "VITE_URL=")
		work := start(f.start())
		f.ownerID = userID(t, f.a, 3)
		f.saveEnv(f.createApp("second", 42), "API_KEY=fixed-two")
		other := start(f.start())
		f.ownerID = owner
		f.saveEnv(first, "API_KEY=saved-later", "ADDED=x")
		for _, s := range []*webServer{f.a, f.b} {
			status, resp := work.ask(f, s)
			wantVars(t, "first app", status, resp, "API_KEY=fixed-one:true", "PORT=9090:<nil>", "VITE_URL=:<nil>")
		}
		status, resp := other.ask(f, f.b)
		wantVars(t, "second app", status, resp, "API_KEY=fixed-two:true")
	})
}

// 기준 24: 결과를 알린 명령, 취소된 배포, 버린 빌드 시도는 값을 받지 못한다.
func TestDeploymentEnvAfterTheWorkEnds(t *testing.T) {
	losing := map[string]func(f *sourceFixture, app store.UserApp, job queue.Job, w envWork){
		"finished": func(f *sourceFixture, _ store.UserApp, job queue.Job, w envWork) {
			if w.command == "" {
				if err := f.q.CompleteBuild(f.t.Context(), job.DeploymentID, 0, nil); err != nil {
					f.t.Fatal(err)
				}
				return
			}
			if ok, err := f.q.FinishCommand(f.t.Context(), f.machine, w.command, "agent", queue.OutcomeOK, "", json.RawMessage(`{}`)); err != nil || !ok {
				f.t.Fatal(ok, err)
			}
		},
		"canceled": func(f *sourceFixture, app store.UserApp, _ queue.Job, _ envWork) { losingBuild["canceled"](f, app) },
	}
	for name, lose := range losing {
		t.Run(name, func(t *testing.T) {
			eachEnvWork(t, func(t *testing.T, f *sourceFixture, start func(queue.Job) envWork) {
				app := f.createApp("blog", 41)
				f.saveEnv(app, "API_KEY=fixed-one")
				job := f.start()
				work := start(job)
				lose(f, app, job, work)
				status, resp := work.ask(f, f.b)
				if work.command == "" && status == 503 { // 끝난 외부 빌드의 ID는 비운다.
					wantNoVars(t, name, status, resp, 503, "build_not_recorded")
					return
				}
				wantNoVars(t, name, status, resp, 409, "command_not_running")
			})
		})
	}
	t.Run("built again", func(t *testing.T) {
		f := newSourceFixture(t)
		app := f.createApp("blog", 41)
		f.saveEnv(app, "API_KEY=fixed-one")
		work := f.envCommand(f.start(), queue.CommandBuild)
		status, resp := work.ask(f, f.a)
		wantVars(t, "before", status, resp, "API_KEY=fixed-one:true")
		losingBuild["built again"](f, app)
		status, resp = work.ask(f, f.b)
		wantNoVars(t, "an abandoned attempt", status, resp, 409, "command_not_running")
	})
}

// 기준 24: 다른 머신이나 다른 에이전트의 명령, 가져가지 않은 명령, 시작하지 않은 빌드, 신원을 증명하지 못한 빌드에는 주지 않는다.
func TestDeploymentEnvAuthorization(t *testing.T) {
	f := newSourceFixture(t)
	app := f.createApp("blog", 41)
	f.saveEnv(app, "API_KEY=fixed-one")
	job := f.start()
	work := f.envCommand(job, queue.CommandStart)
	other, err := f.a.store.IssueMachineToken(t.Context(), "edge")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := f.q.CreateCommand(t.Context(), job, queue.CommandStart, deploy.ContainerSpec{HasEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	remove, err := f.q.CreateCommand(t.Context(), job, queue.CommandRemove, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	const external = "/build/v1/env"
	for _, tc := range []struct {
		name, path, token, body string
		status                  int
		code                    string
	}{
		{"no machine token", work.path, "", work.body, 401, "invalid_agent_token"},
		{"another machine", work.path, other, work.body, 404, "command_not_found"},
		{"another agent", work.path, f.machineToken, `{"instance_id":"restarted"}`, 409, "command_not_running"},
		{"not delivered", "/agent/v1/commands/" + pending + "/env", f.machineToken, work.body, 409, "command_not_running"},
		{"another kind", "/agent/v1/commands/" + remove + "/env", f.machineToken, work.body, 404, "command_not_found"},
		{"no identity", external, "", "", 401, "invalid_build_identity"},
		{"log token", external, f.externalBuild(job), "", 401, "invalid_build_identity"},
		{"machine token", external, f.machineToken, "", 401, "invalid_build_identity"},
		{"identity not checked", external, testProof + "unavailable", "", 503, "identity_unavailable"},
		{"build not recorded yet", external, testProof + "liftoff:new", "", 503, "build_not_recorded"},
	} {
		status, resp := f.post(f.a, tc.path, tc.token, "", tc.body)
		wantNoVars(t, tc.name, status, resp, tc.status, tc.code)
	}

	f2 := newSourceFixture(t)
	f2.saveEnv(f2.createApp("blog", 41), "API_KEY=fixed-one")
	id, err := f2.q.CreateCommand(t.Context(), f2.start(), queue.CommandBuild, deploy.BuildRequest{HasEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f2.q.Poll(t.Context(), f2.machine, "agent", nil, nil); err != nil {
		t.Fatal(err)
	}
	status, resp := f2.post(f2.a, "/agent/v1/commands/"+id+"/env", f2.machineToken, "", `{"instance_id":"agent"}`)
	wantNoVars(t, "a build that was not granted", status, resp, 409, "command_not_running")
}

// 기준 12·23·24: 다른 서버가 배포를 이어받아도 하던 빌드는 값을 받는다. 이어받은 뒤의 실행 명령은 새 서버의 것이 아니므로 받지 못한다.
func TestDeploymentEnvAcrossTakeover(t *testing.T) {
	eachEnvWork(t, func(t *testing.T, f *sourceFixture, start func(queue.Job) envWork) {
		app := f.createApp("blog", 41)
		f.saveEnv(app, "API_KEY=fixed-one")
		work := start(f.start())
		var kind string
		if work.command != "" {
			if err := f.a.store.Pool().QueryRow(t.Context(), `SELECT kind FROM commands WHERE id = $1`, work.command).Scan(&kind); err != nil {
				t.Fatal(err)
			}
		}
		f.takeOver()
		status, resp := work.ask(f, f.b)
		f.wantNotRecorded("fixed-one")
		if kind == "start" {
			wantNoVars(t, "the start of the previous server", status, resp, 409, "command_not_running")
			return
		}
		wantVars(t, "after the takeover", status, resp, "API_KEY=fixed-one:true")
	})
}

// wantNotRecorded는 value가 두 서버의 로그와 DB의 모든 표에 평문으로 없는지 본다.
func (f *logFixture) wantNotRecorded(value string) {
	f.t.Helper()
	if strings.Contains(f.a.logs.String()+f.b.logs.String(), value) {
		f.t.Error("the value is in the server logs")
	}
	rows, err := f.a.store.Pool().Query(f.t.Context(), `SELECT table_name FROM information_schema.tables WHERE table_type = 'BASE TABLE' AND table_schema = current_schema()`)
	if err != nil {
		f.t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Contains(tables, "app_env_versions") {
		f.t.Fatalf("tables = %q, %v", tables, err)
	}
	for _, table := range tables {
		var found bool
		if err := f.a.store.Pool().QueryRow(f.t.Context(), `SELECT EXISTS (SELECT 1 FROM `+pgx.Identifier{table}.Sanitize()+` AS row WHERE strpos(row::text, $1) > 0)`, value).Scan(&found); err != nil || found {
			f.t.Errorf("the value is in %s: %v (%v)", table, found, err)
		}
	}
}

// 기준 26: 키가 달라 풀 수 없거나 비운 버전이면 다시 묻지 않는 오류로 답하고, 응답과 로그에 이름과 값이 없다.
func TestDeploymentEnvUnreadable(t *testing.T) {
	eachEnvWork(t, func(t *testing.T, f *sourceFixture, start func(queue.Job) envWork) {
		app := f.createApp("blog", 41)
		f.saveEnv(app, "API_KEY=fixed-one")
		work := start(f.start())
		var logs bytes.Buffer
		f.b.api.log = slog.New(slog.NewTextHandler(&logs, nil))
		key := f.b.api.Secrets
		for name, breakIt := range map[string]func(){
			"another key": func() { f.b.api.Secrets = testSecrets(t, 2) },
			"no key":      func() { f.b.api.Secrets = nil },
		} {
			breakIt()
			status, resp := work.ask(f, f.b)
			wantNoVars(t, name, status, resp, 409, "env_unreadable")
		}
		f.b.api.Secrets = key
		if _, err := f.a.store.Pool().Exec(t.Context(), `UPDATE app_env_versions SET vars = '[]', cleared_at = now()`); err != nil {
			t.Fatal(err)
		}
		status, resp := work.ask(f, f.b)
		wantNoVars(t, "a cleared version", status, resp, 409, "env_unreadable")
		if got := logs.String(); !strings.Contains(got, "could not read the environment variables of a deployment") ||
			strings.Contains(got, "API_KEY") || strings.Contains(got, "fixed-one") {
			t.Errorf("log = %q", got)
		}
	})
}

// 기준 27: 환경 변수가 있는 명령만 옛 에이전트가 모르는 종류로 넘기고, DB에 남는 종류는 그대로다. 명령의 내용에는 표시만 있다.
func TestPollRenamesCommandsWithEnv(t *testing.T) {
	for _, withEnv := range []bool{false, true} {
		t.Run(fmt.Sprintf("env=%v", withEnv), func(t *testing.T) {
			f := newSourceFixture(t)
			app := f.createApp("blog", 41)
			if withEnv {
				f.saveEnv(app, "API_KEY=fixed-one")
			}
			job := f.start()
			if job.HasEnv != withEnv {
				t.Fatalf("HasEnv = %v, want %v", job.HasEnv, withEnv)
			}
			for kind, payload := range map[queue.CommandKind]any{
				queue.CommandBuild:  deploy.BuildRequest{HasEnv: job.HasEnv},
				queue.CommandStart:  deploy.ContainerSpec{HasEnv: job.HasEnv},
				queue.CommandRemove: struct{}{},
			} {
				if _, err := f.q.CreateCommand(t.Context(), job, kind, payload); err != nil {
					t.Fatal(err)
				}
			}
			status, resp := f.post(f.b, "/agent/v1/poll", f.machineToken, "", `{"instance_id":"agent","running":[]}`)
			var kinds []string
			commands, _ := resp["commands"].([]any)
			for _, c := range commands {
				kinds = append(kinds, fmt.Sprint(field(c, "kind")))
			}
			slices.Sort(kinds)
			want := []string{"build", "remove", "start"}
			if withEnv {
				want = []string{"build_env", "remove", "start_env"}
			}
			if status != 200 || !slices.Equal(kinds, want) {
				t.Errorf("delivered kinds = %d %q, want %q", status, kinds, want)
			}
			body, err := json.Marshal(resp)
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range []string{"API_KEY", "fixed-one", base64.StdEncoding.EncodeToString([]byte("fixed-one"))} {
				if bytes.Contains(body, []byte(value)) {
					t.Errorf("the poll response has %q", value)
				}
			}
			var stored []string
			if err := f.a.store.Pool().QueryRow(t.Context(), `SELECT array_agg(kind ORDER BY kind) FROM commands`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(stored, []string{"build", "remove", "start"}) {
				t.Errorf("stored kinds = %q", stored)
			}
		})
	}
}
