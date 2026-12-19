package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/webhook"
)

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
	const path = "/webhooks/github-app"
	const push = `{"ref":"refs/heads/main","after":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","repository":{"id":3,"clone_url":"https://github.com/o/new"},"installation":{"id":4}}`
	const event = `{"action":"removed","repositories_removed":[{"id":3}]}`
	for _, sig := range []string{"", webhook.Sign(secret, []byte("other"))} {
		if send(a, path, "push", "bad", push, sig) != 401 || send(a, path, "installation_repositories", "bad", event, sig) != 401 {
			t.Fatal("signature")
		}
	}
	if _, err = a.store.ClaimAccessCheck(ctx); err != store.ErrNotFound {
		t.Fatal(err)
	}
	for _, body := range []string{strings.Replace(push, "main", "dev", 1), strings.Replace(push, "heads", "tags", 1), strings.Replace(push, `"ref"`, `"deleted":true,"ref"`, 1), strings.Replace(push, `"id":3`, `"id":5`, 1)} {
		if send(a, path, "push", webhook.Sign(secret, []byte(body)), body, webhook.Sign(secret, []byte(body))) != 200 {
			t.Fatal(body)
		}
	}
	if send(a, path, "push", "same", push, webhook.Sign(secret, []byte(push))) != 202 {
		t.Fatal("push")
	}
	a.Close()
	if send(b, path, "push", "same", push, webhook.Sign(secret, []byte(push))) != 200 {
		t.Fatal("duplicate")
	}
	if send(b, path, "installation_repositories", "check", event, webhook.Sign(secret, []byte(event))) != 202 {
		t.Fatal("check")
	}
	c, err := b.store.ClaimAccessCheck(ctx)
	if err != nil || c.AppID != app.ID || c.FullName != "o/r" {
		t.Fatal(c, err)
	}
	original := strings.Replace(push, "o/new", "o/r", 1)
	if send(b, "/webhooks/github", "push", "same", original, webhook.Sign([]byte("webhook-secret"), []byte(original))) != 202 {
		t.Fatal("operator")
	}
	for id, n := range map[int64]int{op.ID: 1, app.ID: 2} {
		ds, err := b.store.ListDeployments(ctx, id, 0, 10)
		if err != nil || len(ds) != n || ds[0].Status != store.StatusQueued {
			t.Fatal(ds, err)
		}
	}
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
