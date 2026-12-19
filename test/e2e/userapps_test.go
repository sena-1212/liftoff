//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/appaccess"
	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/remote"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
	"github.com/sena-1212/liftoff/internal/webhook"
)

func TestUserApp(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(fmt.Sprintf("custom=%t", custom), func(t *testing.T) { testUserApp(t, custom) })
	}
}

func testUserApp(t *testing.T, custom bool) {
	repo := newRepo(t)
	first := repo.commitApp(sampleConfig{Redirect: !custom})
	// 에이전트가 시험 저장소에서만 소스를 받게 한다.
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+repo.dir+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/o/r")
	var head atomic.Value
	head.Store(first)
	var lost atomic.Bool
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/installations":
			fmt.Fprint(w, `{"installations":[{"id":3}]}`)
		case "/repos/o/r", "/repositories/2":
			fmt.Fprint(w, `{"id":2,"full_name":"o/r"}`)
		case "/repos/o/r/installation":
			if lost.Load() {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"id":3}`)
		case "/app/installations/3/access_tokens":
			fmt.Fprint(w, `{"token":"test-installation-token"}`)
		case "/repos/o/r/branches/main":
			fmt.Fprintf(w, `{"commit":{"sha":%q}}`, head.Load())
		case "/repos/o/r/contents/Dockerfile":
			fmt.Fprint(w, `{"type":"file"}`)
		default:
			t.Error(r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	ctx := t.Context()
	st, dsn := storetest.New(t)
	s := &system{t: t, st: st, dsn: dsn, operatorToken: defaultOperatorToken, holdDir: t.TempDir(), opts: systemOptions{deployTimeout: "6s", drainTimeout: "2s"}}
	t.Cleanup(s.cleanupApps)
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	q := queue.New(st, "worker")
	server := api.New(st, q, []byte(webhookSecret), s.operatorToken, log)
	server.WebURL = "http://localhost:5173"
	server.GitHubLogin = github.Login{APIURL: gh.URL, ClientID: "sample"}
	server.GitHubApp = github.App{Login: server.GitHubLogin, PrivateKey: testKey()}
	server.AppWebhookSecret = []byte("app-test-secret")
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	server.Secrets = box
	user, err := st.SignInUser(ctx, 2, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.ApproveUser(ctx, user.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	session, err := st.CreateSession(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	sealed := box.Seal("test-user-token", fmt.Sprintf("github_tokens.access_token/%d", user.ID))
	if err = st.SaveGitHubToken(ctx, user.ID, store.SealedGitHubToken{AccessToken: sealed}); err != nil {
		t.Fatal(err)
	}
	apiHost := httptest.NewServer(server.Handler())
	t.Cleanup(apiHost.Close)
	s.serverURL = apiHost.URL
	s.relay = s.newRelay(s.serverURL)
	s.agent = s.startAgent("agent", s.relay.url, s.machineToken("default"))
	app := uniqueName("e2e")
	s.apps = append(s.apps, app)
	settings := ""
	if custom {
		settings = `,"port":8123,"health_path":"/healthz"`
	}
	body := fmt.Sprintf(`{"name":%q,"owner":"o","repo":"r","branch":"main"%s}`, app, settings)
	req, err := http.NewRequest("POST", s.serverURL+"/api/apps", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "liftoff_session", Value: session})
	resp, err := appClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	if deleted, err := st.DeleteGitHubToken(ctx, user.ID, sealed); err != nil || !deleted {
		t.Fatal("delete user token", err)
	}
	runner := remote.Runner{Queue: q, Log: log, Gate: appaccess.Worker{Log: log, Store: st, App: server.GitHubApp}, Interval: 100 * time.Millisecond, ImageRetain: remote.DefaultImageRetain}
	work, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := runner.Run(work); err != nil {
			t.Errorf("runner: %v", err)
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	wait := func(want, sha string) {
		rec := s.waitStatus(app, s.history(app)[0].ID, want, 90*time.Second)
		if got := requestApp(t, app+".localhost", "/version"); got.SHA != sha || got.Status != 200 {
			t.Fatalf("%+v after %+v", got, rec)
		}
	}
	wait("succeeded", first)
	firstID := s.history(app)[0].ID
	var delivery int
	push := func(sha string) {
		delivery++
		body := fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"repository":{"id":2},"installation":{"id":3}}`, sha)
		req := httptest.NewRequest("POST", "/webhooks/github-app", strings.NewReader(body))
		req.Header.Set(webhook.HeaderEvent, "push")
		req.Header.Set(webhook.HeaderDelivery, fmt.Sprint(delivery))
		req.Header.Set(webhook.HeaderSignature, webhook.Sign(server.AppWebhookSecret, []byte(body)))

		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, req)
		if w.Code != 202 {
			t.Fatal(w.Body)
		}
	}
	if custom {
		bad := repo.commitApp(sampleConfig{HealthFail: true})
		head.Store(bad)
		push(bad)
		wait("failed", first)
		return
	}
	latest := repo.commit("latest")
	head.Store(latest)
	push(latest)
	wait("succeeded", latest)
	push(first)
	wait("skipped", latest)
	next := repo.commit("blocked")
	head.Store(next)
	if _, err = st.RevokeUser(ctx, user.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	push(next)
	wait("failed", latest)
	if _, err = st.ApproveUser(ctx, user.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	lost.Store(true)
	push(next)
	wait("failed", latest)
	failedID := s.history(app)[0].ID
	lost.Store(false)
	// 브랜치가 앞서가도 실패한 배포의 커밋으로 다시 배포한다.
	newer := repo.commit("newer")
	head.Store(newer)
	push(newer)
	wait("succeeded", newer)
	status, result := s.redeploy(app, failedID)
	if status != http.StatusAccepted {
		t.Fatal(status, result)
	}
	redeployed := s.waitStatus(app, actionID(t, result), "succeeded", 90*time.Second)
	if redeployed.CommitSHA != next {
		t.Fatalf("redeploy = %+v", redeployed)
	}
	if got := requestApp(t, app+".localhost", "/version"); got.SHA != next {
		t.Fatal(got)
	}
	// 서비스 중인 커밋을 다시 배포해도 건너뛰지 않고, 새 기록이 서비스한다.
	status, result = s.redeploy(app, redeployed.ID)
	if status != http.StatusAccepted {
		t.Fatal(status, result)
	}
	again := s.waitStatus(app, actionID(t, result), "succeeded", 90*time.Second)
	if again.CommitSHA != next || again.ID == redeployed.ID {
		t.Fatalf("redeploy of the serving commit = %+v", again)
	}
	if rec := s.history(app)[0]; rec.ID != again.ID || !rec.Serving {
		t.Fatalf("serving record = %+v, want the new redeploy %d", rec, again.ID)
	}
	// 빌드 표식이 새 기록이다: 서비스 중이던 이미지를 그대로 쓰지 않고 새로 빌드했다.
	if got := requestApp(t, app+".localhost", "/version"); got.SHA != next || got.Status != 200 || got.Deployment != fmt.Sprint(again.ID) {
		t.Fatal(got)
	}
	// 브랜치와 서비스 중인 커밋이 같아도 고른 이미지로 롤백한다.
	head.Store(next)
	rollback := s.waitStatus(app, s.mustRollback(app, firstID), "succeeded", 90*time.Second)
	if rollback.CommitSHA != first {
		t.Fatalf("rollback = %+v", rollback)
	}

	cancel()
	<-done
	// 배포 기록에 남은 실패·대기 사유는 이력 API의 응답으로 본다.
	status, history := s.api(http.MethodGet, "/apps/"+app+"/deployments", nil)
	if status != http.StatusOK {
		t.Fatal(status, history)
	}
	reasons := fmt.Sprint(history)
	apiHost.Close()
	for _, secret := range []string{testKeyBase64(), "PRIVATE KEY", "test-installation-token", "test-user-token", string(server.AppWebhookSecret)} {
		if strings.Contains(logs.String()+string(raw)+reasons, secret) {
			t.Fatal("secret in logs, response or deployment")
		}
	}
	if got := requestApp(t, app+".localhost", "/version"); got.SHA != first {
		t.Fatal(got)
	}
}
