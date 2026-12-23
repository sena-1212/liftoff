//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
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
	for name, c := range map[string]userAppCase{"custom=false": {}, "custom=true": {custom: true}, "private": {private: true}} {
		t.Run(name, func(t *testing.T) { testUserApp(t, c) })
	}
}

// userAppCase는 사용자 앱 시험의 경우다. status는 앱 상태·로그 화면의 시나리오, private은 비공개 저장소다.
type userAppCase struct{ custom, status, private bool }

func testUserApp(t *testing.T, c userAppCase) {
	custom, statusScenario := c.custom, c.status
	repo := newRepo(t)
	first := repo.commitApp(sampleConfig{Redirect: !custom})
	source := newSourceHost(t, repo)
	if c.private {
		first = source.makePrivate(repo)
	} else {
		// 에이전트가 시험 저장소에서만 소스를 받게 한다.
		t.Setenv("GIT_CONFIG_COUNT", "1")
		t.Setenv("GIT_CONFIG_KEY_0", "url."+repo.dir+".insteadOf")
		t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/o/r")
	}
	var head atomic.Value
	head.Store(first)
	var lost atomic.Bool
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/installations":
			fmt.Fprint(w, `{"installations":[{"id":3}]}`)
		case "/repos/o/r", "/repositories/2":
			fmt.Fprintf(w, `{"id":2,"full_name":"o/r","private":%t}`, source.private.Load())
		case "/user/2":
			fmt.Fprint(w, `{"id":2,"login":"owner"}`)
		case "/repos/o/r/collaborators/owner/permission":
			permission := "read"
			if source.ownerLost.Load() {
				permission = "none"
			}
			fmt.Fprintf(w, `{"permission":%q,"user":{"id":2,"login":"owner"}}`, permission)
		case "/repos/o/r/installation":
			if lost.Load() {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"id":3}`)
		case "/app/installations/3/access_tokens":
			// 저장소 하나와 읽기로 제한한 요청이 빌더에게 줄 자격 증명이다.
			var body struct {
				Repositories []int64           `json:"repository_ids"`
				Permissions  map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err == nil && slices.Equal(body.Repositories, []int64{2}) &&
				maps.Equal(body.Permissions, map[string]string{"contents": "read", "metadata": "read"}) {
				fmt.Fprintf(w, `{"token":%q}`, source.credential)
				return
			}
			fmt.Fprint(w, `{"token":"test-installation-token"}`)
		case "/repos/o/r/branches/main":
			sha := head.Load().(string)
			fmt.Fprintf(w, `{"commit":{"sha":%q,"commit":{"message":%q}}}`, sha, "title "+sha+"\nbody")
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
	server.DeployLatestEnabled = true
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
	// wait는 기록 id가 want로 끝나기를 기다리고, 그 뒤 앱이 sha로 응답하는지 본다.
	wait := func(id int64, want, sha string) record {
		t.Helper()
		rec := s.waitStatus(app, id, want, 90*time.Second)
		if got := requestApp(t, app+".localhost", "/version"); got.SHA != sha || got.Status != 200 {
			t.Fatalf("%+v after %+v", got, rec)
		}
		return rec
	}
	// 앱을 만들 때 생긴 첫 배포가 유일한 기록이다.
	firstID := s.history(app)[0].ID
	wait(firstID, "succeeded", first)
	// userApp은 주인이 화면에서 보는 앱 상태다.
	userApp := func() (lost bool, lastReason string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, s.serverURL+"/api/apps/"+app, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: "liftoff_session", Value: session})
		resp, err := appClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			Access struct {
				Lost bool `json:"lost"`
			} `json:"access"`
			Last *struct {
				Reason *struct {
					Code string `json:"code"`
				} `json:"reason"`
			} `json:"last_deployment"`
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/apps/%s: %s", app, resp.Status)
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		if out.Last != nil && out.Last.Reason != nil {
			lastReason = out.Last.Reason.Code
		}
		return out.Access.Lost, lastReason
	}
	var delivery int
	// push는 서명된 push 알림을 보내고, 응답이 알려 준 새 배포 기록의 ID를 돌려준다.
	push := func(sha string) int64 {
		t.Helper()
		delivery++
		body := fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"repository":{"id":2},"installation":{"id":3}}`, sha)
		req := httptest.NewRequest("POST", "/webhooks/github-app", strings.NewReader(body))
		req.Header.Set(webhook.HeaderEvent, "push")
		req.Header.Set(webhook.HeaderDelivery, fmt.Sprint(delivery))
		req.Header.Set(webhook.HeaderSignature, webhook.Sign(server.AppWebhookSecret, []byte(body)))

		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, req)
		var accepted hookResult
		if err := json.Unmarshal(w.Body.Bytes(), &accepted); w.Code != 202 || err != nil || len(accepted.DeploymentIDs) != 1 {
			t.Fatalf("push %s: %d %s, want 202 with one deployment", sha, w.Code, w.Body)
		}
		return accepted.DeploymentIDs[0]
	}
	if statusScenario {
		checkAppStatus(t, s, repo, &head, session, app, first, push, wait)
		return
	}
	// blocked는 빌드 전 확인에서 막혀 실패한 기록이 빌드 없이 사유를 남겼는지 보고 그 사유를 돌려준다.
	// 막힌 동안에도 serving이 계속 응답한다.
	blocked := func(id int64, wantLost bool, wantReason, serving string) {
		t.Helper()
		rec := wait(id, "failed", serving)
		if rec.Failure == nil || rec.Failure.Reason == "" {
			t.Fatalf("blocked deployment %d = %+v, want a failure reason", id, rec)
		}
		if n := s.commandCount(id, "build"); n != 0 {
			t.Fatalf("blocked deployment %d sent %d build commands, want none", id, n)
		}
		lost, lastReason := userApp()
		if lost != wantLost || lastReason != wantReason {
			t.Fatalf("owner sees access lost %t, last failure %q; want %t, %q", lost, lastReason, wantLost, wantReason)
		}
	}
	if custom {
		bad := repo.commitApp(sampleConfig{HealthFail: true})
		head.Store(bad)
		wait(push(bad), "failed", first)
		return
	}
	latest := repo.commit("latest")
	head.Store(latest)
	if c.private {
		// 공개로 바뀌어도 그대로 배포되고, 다시 비공개로 바뀐 뒤에도 배포된다.
		source.setPrivate(false)
		wait(push(latest), "succeeded", latest)
		source.setPrivate(true)
		latest = repo.commit("private again")
		head.Store(latest)
	}
	wait(push(latest), "succeeded", latest)
	wait(push(first), "skipped", latest)
	next := repo.commit("blocked")
	head.Store(next)
	// 주인의 승인이 취소되면 빌드하지 않고 실패한다. 저장소 접근은 그대로다.
	if _, err = st.RevokeUser(ctx, user.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	blocked(push(next), false, "owner_not_approved", latest)
	if _, err = st.ApproveUser(ctx, user.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	if c.private {
		// 주인이 저장소를 읽을 수 없으면 빌드하지 않는다. 앱의 저장소 접근은 그대로다.
		source.ownerLost.Store(true)
		blocked(push(next), false, "owner_access_lost", latest)
		source.ownerLost.Store(false)
	}
	// 다시 승인돼도 GitHub App의 접근이 끊겼으면 빌드하지 않고, 다른 사유로 실패하며 접근 끊김이 보인다.
	lost.Store(true)
	failedID := push(next)
	blocked(failedID, true, "access_lost", latest)
	lost.Store(false)
	// 브랜치가 앞서가도 실패한 배포의 커밋으로 다시 배포한다.
	newer := repo.commit("newer")
	head.Store(newer)
	wait(push(newer), "succeeded", newer)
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
	if c.private {
		source.wantNoCredential(s, app, logs.String()+string(raw)+reasons)
	}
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
