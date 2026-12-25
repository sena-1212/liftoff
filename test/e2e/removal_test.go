//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/appaccess"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/remote"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
	"github.com/sena-1212/liftoff/internal/webhook"
)

// GitHub만 시험 저장소로 바꾸고 실제 Gate와 API, 별도 프로세스의 에이전트를 쓴다.
func removalSystem(t *testing.T, repo *gitRepo, head *atomic.Value, proxy ...*ownProxy) (s *system, admin, owner string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+repo.dir+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/o/r")
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/installations":
			fmt.Fprint(w, `{"installations":[{"id":3}]}`)
		case "/repos/o/r", "/repositories/2":
			fmt.Fprint(w, `{"id":2,"full_name":"o/r"}`)
		case "/repos/o/r/installation":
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
	s = &system{t: t, st: st, dsn: dsn, operatorToken: defaultOperatorToken, holdDir: t.TempDir(), opts: systemOptions{deployTimeout: "15s", drainTimeout: "2s"}}
	if len(proxy) > 0 {
		s.opts.proxy = proxy[0]
	}
	t.Cleanup(s.cleanupApps)
	s.serverLog = filepath.Join(t.TempDir(), "server.log")
	logFile, err := os.Create(s.serverLog)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logFile.Close() })
	log := slog.New(slog.NewTextHandler(logFile, nil))
	q := queue.New(st, "worker")
	server := api.New(st, q, []byte(webhookSecret), s.operatorToken, log)
	server.WebURL = "http://localhost:5173"
	server.GitHubLogin = github.Login{APIURL: gh.URL, ClientID: "sample"}
	server.GitHubApp = github.App{Login: server.GitHubLogin, PrivateKey: testKey()}
	server.AppWebhookSecret = []byte(webhookSecret)
	server.AdminGitHubIDs = []int64{1}
	server.AppRemovalEnabled = true
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	server.Secrets = box
	login := func(id int64, name string) (int64, string) {
		u, err := st.SignInUser(ctx, id, name, "")
		if err != nil {
			t.Fatal(err)
		}
		token, err := st.CreateSession(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return u.ID, token
	}
	aid, admin := login(1, "admin")
	uid, owner := login(2, "owner")
	if _, err := st.ApproveUser(ctx, uid, aid); err != nil {
		t.Fatal(err)
	}
	sealed := box.Seal("test-user-token", fmt.Sprintf("github_tokens.access_token/%d", uid))
	if err := st.SaveGitHubToken(ctx, uid, store.SealedGitHubToken{AccessToken: sealed}); err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(server.Handler())
	t.Cleanup(host.Close)
	s.serverURL = host.URL
	s.relay = s.newRelay(host.URL)
	s.agentURL, s.token = s.relay.url, s.machineToken("default")
	s.agent = s.startAgent("agent", s.agentURL, s.token)
	runner := remote.Runner{Queue: q, Log: log, Gate: appaccess.Worker{Store: st, App: server.GitHubApp, Log: log}, Interval: 100 * time.Millisecond, RestartEnabled: true, CheckInterval: time.Second, ImageRetain: remote.DefaultImageRetain}
	q.CheckInterval, q.RestartEnabled = runner.CheckInterval, runner.RestartEnabled
	work, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := runner.Run(work); err != nil {
			t.Errorf("runner: %v", err)
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	return s, admin, owner
}

func (s *system) pushUserApp(sha string) hookResult {
	s.t.Helper()
	body := fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"repository":{"id":2},"installation":{"id":3}}`, sha)
	req, err := http.NewRequest("POST", s.serverURL+"/webhooks/github-app", strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set(webhook.HeaderEvent, "push")
	req.Header.Set(webhook.HeaderDelivery, uniqueName("delivery"))
	req.Header.Set(webhook.HeaderSignature, webhook.Sign([]byte(webhookSecret), []byte(body)))
	resp, err := appClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	result := hookResult{Status: resp.StatusCode}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		s.t.Fatal(err)
	}
	return result
}

// ownerListsApp은 주인의 앱 목록(화면이 쓰는 API)에 그 이름의 앱이 있는지다.
func (s *system) ownerListsApp(session, app string) bool {
	s.t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.serverURL+"/api/apps", nil)
	if err != nil {
		s.t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "liftoff_session", Value: session})
	resp, err := appClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	var list struct {
		Apps []struct {
			Name string `json:"name"`
		} `json:"apps"`
	}
	if resp.StatusCode != http.StatusOK {
		s.t.Fatalf("GET /api/apps: %s", resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		s.t.Fatal(err)
	}
	for _, a := range list.Apps {
		if a.Name == app {
			return true
		}
	}
	return false
}

func TestRemoval(t *testing.T) {
	repo := newRepo(t)
	first := repo.commitApp(sampleConfig{})
	var head atomic.Value
	head.Store(first)
	s, admin, owner := removalSystem(t, repo, &head)
	neighbor := newRepo(t)
	neighborSHA := neighbor.commitApp(sampleConfig{})
	other := s.registerApp(neighbor, appPort, appHealthPath)
	otherID := s.deployed(other, neighbor, neighborSHA)
	otherNet := onlyNetwork(t, deploy.ContainerName(other, otherID))
	var stats requestStats
	var stop atomic.Bool
	var wg sync.WaitGroup
	loop(&wg, &stop, 100*time.Millisecond, func() {
		stats.request(s.proxyBase(), s.appHost(other), func(got appResponse) bool { return matchesAppAnswer(got, neighborSHA, otherID) })
	})
	defer func() {
		stop.Store(true)
		wg.Wait()
		if stats.total.Load() == 0 || stats.failed.Load() != 0 {
			t.Errorf("neighbor failed %d/%d: %s", stats.failed.Load(), stats.total.Load(), stats.firstFailure())
		}
	}()

	app := uniqueName("e2e")
	s.apps = append(s.apps, app)
	create := func(sha string) (int64, int64) {
		t.Helper()
		body := fmt.Sprintf(`{"name":%q,"owner":"o","repo":"r","branch":"main","health_path":%q}`, app, appHealthPath)
		created := s.webApp(owner, "POST", "/api/apps", body, 201)
		id := s.history(app)[0].ID
		s.waitStatus(app, id, "succeeded", deployWait)
		s.wantAnswer(app, sha, id)
		return created.ID, id
	}
	id, built := create(first)
	base := fmt.Sprintf("/api/admin/apps/%d", id)
	down := s.webApp(admin, "POST", base+"/takedown", `{"reason":"test","version":0}`, 200)
	eventually(t, deployWait, "app down", func() bool { return s.webApp(owner, "GET", "/api/apps/"+app, "", 200).State == store.AppDown })
	// remains는 앱 주소와 컨테이너 가운데 남은 것을 적는다. 비면 둘 다 없다.
	remains := func() string {
		var left []string
		if got, err := fetchApp(s.proxyBase(), s.appHost(app), "/"); err != nil || got.Status != 404 {
			left = append(left, fmt.Sprintf("address answered %+v (error %v)", got, err))
		}
		if got := containers(t, app); len(got) != 0 {
			left = append(left, fmt.Sprintf("containers %v", got))
		}
		return strings.Join(left, "; ")
	}
	offline := func() bool { return remains() == "" }
	if left := remains(); left != "" {
		t.Fatalf("app still present after takedown: %s", left)
	}
	s.wantImages(app, built)
	next := repo.commit("while down")
	head.Store(next)
	if res := s.pushUserApp(next); res.Status != 202 || res.Result != "accepted" || len(res.DeploymentIDs) != 1 {
		t.Fatal(res)
	}
	if rec := s.history(app)[0]; rec.Status != "skipped" || rec.CommitSHA != next {
		t.Fatal(rec)
	}

	// 에이전트가 없는 동안 경로와 컨테이너를 되살린다. 다시 연결하면 주기 점검이 둘 다 지워야 한다.
	s.agent.kill()
	old := deploy.ContainerName(app, built)
	runContainer(t, old, s.image(built))
	docker(t, "exec", s.proxyName(), "kamal-proxy", "deploy", app, "--target", old+":"+strconv.Itoa(appPort), "--host", s.appHost(app), "--health-check-path", appHealthPath)
	s.wantAnswer(app, first, built)
	s.restartAgent()
	eventually(t, deployWait, "remove revived app", offline)
	s.webApp(admin, "POST", base+"/restore", fmt.Sprintf(`{"version":%d}`, down.Version), 200)
	restored := s.history(app)[0]
	if restored.Kind != "restore" || restored.CommitSHA != first {
		t.Fatal(restored)
	}
	s.waitStatus(app, restored.ID, "succeeded", deployWait)
	s.wantAnswer(app, first, built)

	del := fmt.Sprintf("/api/apps/%s?id=%d", app, id)
	s.webApp(owner, "DELETE", del, "", 202)
	// 삭제가 끝났는지는 주인이 보는 앱 목록에서 사라졌는지로 본다(삭제 중에는 목록에 삭제 중으로 남는다).
	eventually(t, deployWait, "the deleted app to leave the owner's list", func() bool { return !s.ownerListsApp(owner, app) })
	left := remains()
	if images := labeledImages(t, app); len(images) != 0 {
		left += fmt.Sprintf("; images %v", images)
	}
	if networks := docker(t, "network", "ls", "-q", "--filter", "label=dev.liftoff.app="+app); networks != "" {
		left += fmt.Sprintf("; networks %s", networks)
	}
	if left != "" {
		t.Fatalf("app resources remain after the deletion finished: %s", strings.TrimPrefix(left, "; "))
	}
	if !slices.Contains(inspectContainer(t, s.proxyName()).networkNames(), otherNet) {
		t.Fatal("proxy lost neighbor network")
	}
	replacement := repo.commit("replacement")
	head.Store(replacement)
	if res := s.pushUserApp(replacement); res.Status != 200 || res.Result != "ignored" || len(res.DeploymentIDs) != 0 {
		t.Fatal(res)
	}
	records, err := s.st.ListDeployments(t.Context(), id, 0, 1)
	if err != nil || len(records) != 1 || records[0].ID != restored.ID {
		t.Fatal("push reached deleted app", records, err)
	}
	newID, newBuild := create(replacement)
	if newID == id {
		t.Fatal("reused app ID")
	}
	s.webApp(owner, "DELETE", del, "", 404)
	s.webApp(admin, "POST", base+"/takedown", `{"reason":"replay","version":0}`, 404)
	s.wantAnswer(app, replacement, newBuild)
}
