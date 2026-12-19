package appaccess

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

func TestAccess(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := t.Context()
	user, err := st.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "sample", Branch: "main", Port: 8080}, OwnerID: user.ID, RepoID: 2, InstallationID: 3, FullName: "o/r"}, "first", 3)
	if err != nil {
		t.Fatal(err)
	}
	var state atomic.Value
	state.Store("ok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mode := state.Load().(string)
		switch r.URL.Path {
		case "/repos/o/r/installation", "/repos/o/new/installation":
			switch mode {
			case "renamed", "readded":
				if r.URL.Path != "/repos/o/new/installation" {
					t.Error("옛 이름을 다시 쓴 저장소의 설치를 조회함")
				}
				fmt.Fprint(w, `{"id":3}`)
			case "delete", "excluded", "public-removed":
				http.NotFound(w, r)
			case "lookup-error":
				w.WriteHeader(http.StatusInternalServerError)
			case "reinstalled-suspended":
				fmt.Fprint(w, `{"id":4,"suspended_at":"today"}`)
			case "reused", "different-installation":
				if r.URL.Path == "/repos/o/new/installation" {
					if mode == "different-installation" {
						fmt.Fprint(w, `{"id":7}`)
					} else {
						http.NotFound(w, r)
					}
					return
				}
				fmt.Fprint(w, `{"id":9}`)
			case "ok", "remove":
				fmt.Fprint(w, `{"id":4}`)
			default:
				fmt.Fprint(w, `{"id":3}`)
			}
		case "/app/installations/3":
			if mode == "suspend" {
				fmt.Fprint(w, `{"id":3,"suspended_at":"today"}`)
				return
			}
			fmt.Fprint(w, `{"id":3}`)
		case "/app/installations/3/access_tokens", "/app/installations/4/access_tokens", "/app/installations/9/access_tokens":
			if r.Method != "POST" {
				t.Error("method")
			}
			switch mode {
			case "suspend":
				w.WriteHeader(http.StatusForbidden)
				return
			case "error":
				http.Error(w, "SECRET", http.StatusInternalServerError)
				return
			case "limit", "minute":
				after := "61"
				if mode == "minute" {
					after = "60"
				}
				w.Header().Set("Retry-After", after)
				w.WriteHeader(http.StatusTooManyRequests)
				return
			case "delete", "ok", "reused", "different-installation", "reinstalled-suspended":
				if r.URL.Path == "/app/installations/3/access_tokens" {
					http.NotFound(w, r)
					return
				}
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"SECRET"}`)
		case "/repositories/2":
			if mode == "remove" || mode == "excluded" || mode == "same-installation" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"id":2,"full_name":"o/new","private":%t}`, mode == "private")
		case "/repos/o/new/branches/main":
			if mode == "branch" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Authorization") != "Bearer SECRET" {
				t.Error("installation token")
			}
			fmt.Fprint(w, `{"commit":{"sha":"latest"}}`)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer srv.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	worker := Worker{Log: slog.Default(), Store: st, App: github.App{Login: github.Login{APIURL: srv.URL}, PrivateKey: key}}
	p := queue.Pending{Kind: store.KindAuto, OwnerID: user.ID, Branch: "main", AccessCheck: store.AccessCheck{AppID: a.ID, RepoID: 2, InstallationID: 3, FullName: "o/r"}}
	check := func(mode string) queue.Decision {
		state.Store(mode)
		if err := st.Pool().QueryRow(ctx, "SELECT clock_timestamp()").Scan(&p.Started); err != nil {
			t.Fatal(err)
		}
		d, err := worker.BeforeBuild(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if check("ok").Failure == "" {
		t.Fatal("pending")
	}
	worker.AdminIDs = []int64{1}
	// 이름으로 설치를 찾아도 원래 저장소의 접근을 확인하기 전에는 연결을 바꾸지 않는다.
	for _, tc := range []struct{ mode, want string }{
		{"same-installation", removed},
		{"different-installation", removed},
		{"reinstalled-suspended", suspended},
	} {
		if d := check(tc.mode); d.Failure == "" || d.SHA != "" {
			t.Fatal(tc.mode, d)
		}
		got, err := st.UserAppByName(ctx, user.ID, a.Name)
		if err != nil || got.AccessLostReason != tc.want || got.FullName != p.FullName || got.InstallationID != p.InstallationID {
			t.Fatal(tc.mode, got.AccessLostReason, got.FullName, got.InstallationID, err)
		}
	}
	if check("ok").SHA != "latest" {
		t.Fatal("admin")
	}
	worker.AdminIDs = nil
	if _, err = st.ApproveUser(ctx, user.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = st.RevokeUser(ctx, user.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	if check("ok").Failure == "" {
		t.Fatal("revoked")
	}
	if _, err = st.ApproveUser(ctx, user.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	if d := check("renamed"); d.SHA != "latest" {
		t.Fatal("rename", d)
	}
	renamed, err := st.UserAppByName(ctx, user.ID, a.Name)
	if err != nil || renamed.FullName != "o/new" || renamed.RepoURL != "https://github.com/o/new" || renamed.InstallationID != 3 || renamed.AccessLostReason != "" {
		t.Fatal(renamed, err)
	}
	// 공개 저장소는 설치에서 빼도 /repositories/2가 계속 200을 돌려준다.
	for _, tc := range []struct{ mode, want string }{{"public-removed", removed}, {"readded", ""}} {
		state.Store(tc.mode)
		if err = st.RequestAccessCheck(ctx, 0, []int64{2}); err != nil {
			t.Fatal(err)
		}
		if err = worker.process(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := st.UserAppByName(ctx, user.ID, a.Name)
		if err != nil || got.AccessLostReason != tc.want || got.InstallationID != 3 {
			t.Fatal(tc.mode, got.AccessLostReason, got.InstallationID, err)
		}
	}
	if d := check("public-removed"); d.Failure == "" || d.SHA != "" {
		t.Fatal("public-removed", d)
	}
	if d := check("lookup-error"); d.RetryAfter == 0 || d.Failure != "" {
		t.Fatal("lookup-error", d)
	}
	if d := check("readded"); d.SHA != "latest" {
		t.Fatal("readded", d)
	}
	for mode, want := range map[string]string{"delete": deleted, "reused": removed, "suspend": suspended, "remove": removed, "excluded": removed, "private": private} {
		if check(mode).Failure == "" {
			t.Fatal(mode)
		}
		got, err := st.UserAppByName(ctx, user.ID, a.Name)
		if err != nil || got.AccessLostReason != want {
			t.Fatal(got, err)
		}
		state.Store("ok")
		if err = st.RequestAccessCheck(ctx, 0, []int64{2}); err != nil {
			t.Fatal(err)
		}
		if err = worker.process(ctx); err != nil {
			t.Fatal(err)
		}
		got, err = st.UserAppByName(ctx, user.ID, a.Name)
		if err != nil || got.FullName != "o/new" || got.InstallationID != 4 || got.AccessLostReason != "" {
			t.Fatal(got, err)
		}
	}
	if check("branch").Failure == "" || check("limit").Failure == "" {
		t.Fatal("missing failure")
	}
	if d := check("minute"); d.RetryAfter != time.Minute || d.Failure != "" {
		t.Fatal("one minute", d)
	}
	for i, want := range []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, 0} {
		p.Attempts = i
		d := check("error")
		if d.RetryAfter != want || (d.Failure != "") != (i == 4) {
			t.Fatal(i, d)
		}
	}
	if check("ok").SHA != "latest" {
		t.Fatal("recovery")
	}
	p.ServingSHA = "latest"
	for _, kind := range []store.Kind{store.KindAuto, store.KindDeployLatest} {
		p.Kind = kind
		if !check("ok").Skip {
			t.Fatal(kind, "older push")
		}
	}
	for _, kind := range []store.Kind{store.KindRollback, store.KindRedeploy} {
		p.Kind = kind
		if d := check("branch"); d != (queue.Decision{}) {
			t.Fatal(kind, d)
		}
		if check("private").Failure == "" {
			t.Fatal(kind, "private")
		}
	}
}

func TestRetryDelayIsNeverZero(t *testing.T) {
	for _, after := range []time.Duration{0, -time.Second} {
		err := fmt.Errorf("branch: %w", &github.RateLimitError{RetryAfter: after})
		if d := retryDelay(0, err, time.Minute); d != time.Second {
			t.Fatal(after, d)
		}
	}
}

// recordHandler는 남긴 문구를 모으고 첫 기록에서 cancel을 부른다.
type recordHandler struct {
	cancel   context.CancelFunc
	messages *[]string
}

func (h recordHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h recordHandler) Handle(_ context.Context, r slog.Record) error {
	*h.messages = append(*h.messages, r.Message)
	h.cancel()
	return nil
}
func (h recordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h recordHandler) WithGroup(string) slog.Handler      { return h }

func TestWorkerWithoutLogUsesDefaultLogger(t *testing.T) {
	st, _ := storetest.New(t)
	st.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var messages []string
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(recordHandler{cancel: cancel, messages: &messages}))

	// 닫힌 DB로 확인을 가져오지 못하면 오류를 남기고, 기록이 cancel을 불러 Run이 끝난다.
	Worker{Store: st}.Run(ctx)
	if len(messages) == 0 || messages[0] != "저장소 접근 확인 실패" {
		t.Fatalf("default logger messages = %q", messages)
	}
}
