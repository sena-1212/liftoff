package api

import (
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
)

// 기준 11·12·13·19: 누르기 전에 새로 빌드하는지 보이고, 방법을 적지 않은 요청은 그대로, 적은 요청은 적은 대로 배포한다.
// 참·거짓이 아닌 방법은 거절한다.
func TestUserEnvDeployMethod(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	q := queue.New(f.a.store, "worker")
	f.finish(q, f.deployNext(q, "first"), deploy.Result{Outcome: deploy.Succeeded})
	wantNeedsBuild := func(want bool) {
		t.Helper()
		one := f.wantOK(f.owner, f.b, "GET", "/api/apps/blog", "", 200)
		listed := field(f.wantOK(f.owner, f.a, "GET", "/api/apps", "", 200), "apps", "0")
		for _, got := range []any{one, listed} {
			if field(got, "env_needs_build") != want {
				t.Fatalf("env_needs_build = %v, want %v", field(got, "env_needs_build"), want)
			}
		}
	}
	for _, body := range []string{`{"rebuild":"yes"}`, `{"rebuild":1}`, `{"build":true}`} {
		f.wantError(f.owner, f.a, "POST", deployEnvPath(app), body, 400, "invalid_request")
	}
	for i, tc := range []struct {
		change      string
		needs       bool
		body        string
		wantToBuild bool
	}{
		{`{"set":[{"name":"KEY","value":"1","secret":true}]}`, false, "", false},
		{`{"set":[{"name":"MODE","value":"1","secret":false}]}`, true, "", true},
		{`{"set":[{"name":"KEY","value":"2","secret":true}]}`, false, `{}`, false},
		{`{"set":[{"name":"MODE","value":"2","secret":false}]}`, true, `{"rebuild":null}`, true},
		{`{"set":[{"name":"KEY","value":"3","secret":true}]}`, false, `{"rebuild":true}`, true},
		{`{"set":[{"name":"MODE","value":"3","secret":false}]}`, true, `{"rebuild":false}`, false},
	} {
		f.wantOK(f.owner, f.a, "PATCH", saveEnvPath(app), tc.change, 200)
		wantNeedsBuild(tc.needs)
		f.wantOK(f.owner, f.b, "POST", deployEnvPath(app), tc.body, 202)
		job := f.deployNext(q, "")
		if job.CommitSHA != "first" || (job.Image == "") != tc.wantToBuild {
			t.Fatalf("case %d started %+v, want commit first and a build: %v", i, job, tc.wantToBuild)
		}
		f.finish(q, job, deploy.Result{Outcome: deploy.Succeeded})
	}
}

// 기준 7: 빌드 방법을 못 찾은 것과 시작 명령을 못 찾은 것은 서로 다른 이유이고 빌드 단계의 실패로 보인다.
func TestAutoBuildFailureReasons(t *testing.T) {
	for _, code := range []deploy.ReasonCode{deploy.BuildMethodMissing, deploy.StartCommandMissing} {
		t.Run(string(code), func(t *testing.T) {
			f := newRemovalFixture(t)
			f.create()
			q := queue.New(f.a.store, "worker")
			f.finish(q, f.deployNext(q, "first"), deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Code: code, Reason: "failed"})
			got := f.wantOK(f.owner, f.a, "GET", "/api/apps/blog", "", 200)
			if field(got, "last_deployment", "reason", "code") != string(code) {
				t.Fatalf("reason = %v, want %s", field(got, "last_deployment", "reason"), code)
			}
		})
	}
}
