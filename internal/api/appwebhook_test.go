package api

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/webhook"
)

// 기준 9·10·12·25: GitHub App 웹훅은 서명이 맞고 연결된 저장소의 선택한 브랜치에 온 push만 그 사용자 앱에 배포를 만들고,
// 같은 전달을 다른 서버에 다시 보내도 하나다. 서명이 없거나 틀리면 배포와 접근 상태를 바꾸지 않는다. 저장소별 웹훅은 토큰으로 등록한 앱만 배포한다.
func TestAppWebhook(t *testing.T) {
	secret := []byte("app-test-secret")
	config := func(s *Server) { s.AppWebhookSecret = secret }
	a, gh, dsn := newWebServer(t, config)
	b := startWebServer(t, dsn, gh, config)
	ctx := t.Context()
	u, err := a.store.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	in := store.NewApp{Name: "op", RepoURL: "https://github.com/o/r", RepoKey: "https://github.com/o/r", Branch: "main", HealthPath: "/", Port: 8080}
	op, err := a.store.CreateApp(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	in.Name = "user"
	app, err := a.store.CreateUserApp(ctx, store.UserApp{NewApp: in, OwnerID: u.ID, RepoID: 3, InstallationID: 4, FullName: "o/r"}, "first", 3)
	if err != nil {
		t.Fatal(err)
	}
	send := func(s *webServer, path, event, id, body, sig string) int {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set(webhook.HeaderEvent, event)
		req.Header.Set(webhook.HeaderDelivery, id)
		req.Header.Set(webhook.HeaderSignature, sig)
		w := httptest.NewRecorder()
		s.Config.Handler.ServeHTTP(w, req)
		return w.Code
	}
	// wantHistory는 토큰 API로 읽은 두 앱의 배포 기록이 최신순으로 "커밋 상태"와 같은지 본다.
	wantHistory := func(after string, wantOp, wantUser []string) {
		t.Helper()
		for _, c := range []struct {
			name string
			want []string
		}{{op.Name, wantOp}, {app.Name, wantUser}} {
			req := httptest.NewRequest("GET", "/apps/"+c.name+"/deployments", nil)
			req.Header.Set("Authorization", "Bearer "+testOperator)
			w := httptest.NewRecorder()
			b.Config.Handler.ServeHTTP(w, req)
			var history struct {
				Deployments []struct {
					CommitSHA string `json:"commit_sha"`
					Status    string `json:"status"`
				} `json:"deployments"`
			}
			err := json.Unmarshal(w.Body.Bytes(), &history)
			got := []string{}
			for _, d := range history.Deployments {
				got = append(got, d.CommitSHA+" "+d.Status)
			}
			if w.Code != 200 || err != nil || !slices.Equal(got, c.want) {
				t.Errorf("after %s: GET /apps/%s/deployments = %d %q (%v), want %q", after, c.name, w.Code, got, err, c.want)
			}
		}
	}
	const path = "/webhooks/github-app"
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const push = `{"ref":"refs/heads/main","after":"` + sha + `","repository":{"id":3,"clone_url":"https://github.com/o/new"},"installation":{"id":4}}`
	const event = `{"action":"removed","repositories_removed":[{"id":3}]}`
	none, first := []string{}, []string{"first queued"}
	queued := []string{sha + " queued", "first skipped"} // 아직 시작하지 않은 자동 배포는 마지막 하나만 기다린다

	for _, c := range []struct{ event, body string }{{"push", push}, {"installation_repositories", event}} {
		for name, sig := range map[string]string{"no signature": "", "another secret": webhook.Sign(secret, []byte("other"))} {
			if got := send(a, path, c.event, "bad", c.body, sig); got != 401 {
				t.Errorf("%s with %s = %d, want 401", c.event, name, got)
			}
		}
	}
	wantHistory("unsigned deliveries", none, first)
	if c, err := a.store.ClaimAccessCheck(ctx); err != store.ErrNotFound {
		t.Errorf("after unsigned deliveries: access check %+v, %v, want none", c, err)
	}

	for name, body := range map[string]string{
		"another branch":     strings.Replace(push, "main", "dev", 1),
		"tag":                strings.Replace(push, "heads", "tags", 1),
		"deleted branch":     strings.Replace(push, `"ref"`, `"deleted":true,"ref"`, 1),
		"another repository": strings.Replace(push, `"id":3`, `"id":5`, 1),
	} {
		if got := send(a, path, "push", webhook.Sign(secret, []byte(body)), body, webhook.Sign(secret, []byte(body))); got != 200 {
			t.Errorf("push to %s = %d, want 200", name, got)
		}
		wantHistory("a push to "+name, none, first)
	}

	if got := send(a, path, "push", "same", push, webhook.Sign(secret, []byte(push))); got != 202 {
		t.Fatalf("push to the branch = %d, want 202", got)
	}
	wantHistory("a push to the branch", none, queued)
	a.Close()
	if got := send(b, path, "push", "same", push, webhook.Sign(secret, []byte(push))); got != 200 {
		t.Errorf("the same delivery to the other server = %d, want 200", got)
	}
	wantHistory("the same delivery to the other server", none, queued)

	if got := send(b, path, "installation_repositories", "check", event, webhook.Sign(secret, []byte(event))); got != 202 {
		t.Fatalf("installation_repositories = %d, want 202", got)
	}
	if c, err := b.store.ClaimAccessCheck(ctx); err != nil || c.AppID != app.ID || c.FullName != "o/r" {
		t.Errorf("access check after the repository was removed = %+v, %v, want app %d (o/r)", c, err, app.ID)
	}

	original := strings.Replace(push, "o/new", "o/r", 1)
	if got := send(b, "/webhooks/github", "push", "same", original, webhook.Sign([]byte("webhook-secret"), []byte(original))); got != 202 {
		t.Fatalf("operator webhook push = %d, want 202", got)
	}
	wantHistory("an operator webhook push", []string{sha + " queued"}, queued)
}

func TestWebhookSecretRotation(t *testing.T) {
	for _, overlap := range []bool{true, false} {
		srv, _, _ := newWebServer(t, func(s *Server) {
			s.AppWebhookSecret = []byte("app")
			if overlap {
				s.PreviousAppWebhookSecret = []byte("old-app")
				s.PreviousWebhookSecret = []byte("old-op")
			}
		})
		for _, tc := range []struct{ path, current, previous string }{
			{"/webhooks/github", "webhook-secret", "old-op"},
			{"/webhooks/github-app", "app", "old-app"},
		} {
			for _, key := range []string{"webhook-secret", "app", "old-app", "old-op", ""} {
				req := httptest.NewRequest("POST", tc.path, strings.NewReader("{}"))
				req.Header.Set(webhook.HeaderEvent, "ping")
				req.Header.Set(webhook.HeaderSignature, webhook.Sign([]byte(key), []byte("{}")))
				w := httptest.NewRecorder()
				srv.Config.Handler.ServeHTTP(w, req)
				want := 401
				if key == tc.current || overlap && key == tc.previous {
					want = 200
				}
				if w.Code != want {
					t.Errorf("%s overlap=%t key=%q: got %d, want %d", tc.path, overlap, key, w.Code, want)
				}
			}
		}
	}
}
