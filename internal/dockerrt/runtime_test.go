package dockerrt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

func dockerAPI(t *testing.T, handler http.HandlerFunc) *client.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/v1.53")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	cli, err := client.New(client.WithHost(server.URL), client.WithAPIVersion("1.53"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	return cli
}

func TestStartNetworkFailureIsDefinite(t *testing.T) {
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /networks":
			fmt.Fprint(w, "[]")
		case "POST /networks/create":
			http.Error(w, `{"message":"all predefined address pools have been fully subnetted"}`, http.StatusInternalServerError)
		default:
			t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	err := r.Start(t.Context(), deploy.ContainerSpec{Port: 8123, AppID: 42, AppName: "blog", Image: "sha256:test", Name: "blog-1"})
	var failure *deploy.Failure
	if !errors.As(err, &failure) || !strings.Contains(failure.Reason, "address pools") {
		t.Fatalf("Start() = %v, want deploy.Failure with the Docker error", err)
	}
}

// 앞 시도가 남긴 컨테이너와 이름이 겹치거나 준비가 취소되면 중단으로, Docker가 거절한 것은 그대로 실패로 알린다.
func TestStartTellsInterruptionFromFailure(t *testing.T) {
	for _, tt := range []struct {
		name     string
		create   int    // 컨테이너 생성의 응답 상태
		message  string // 그 오류 문구
		canceled bool   // 네트워크를 준비하는 중에 에이전트가 멈춘다
		want     bool
	}{
		{name: "name in use", create: http.StatusConflict, message: `Conflict. The container name \"/blog-1\" is already in use by container \"abc\"`, want: true},
		{name: "rejected by Docker", create: http.StatusBadRequest, message: "invalid memory limit"},
		{name: "stopped while preparing the network", canceled: true, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.Method + " " + req.URL.Path {
				case "GET /networks":
					if tt.canceled {
						cancel()
						<-req.Context().Done()
						return
					}
					json.NewEncoder(w).Encode([]network.Summary{{ID: "blog-net", Labels: map[string]string{LabelAppID: "42", LabelApp: "blog"}}})
				case "POST /containers/create":
					http.Error(w, `{"message":"`+tt.message+`"}`, tt.create)
				default:
					t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.DiscardHandler))
			err := r.Start(ctx, deploy.ContainerSpec{AppID: 42, AppName: "blog", Image: "sha256:test", Name: "blog-1"})
			var failure *deploy.Failure
			if !errors.As(err, &failure) || failure.Interrupted != tt.want {
				t.Fatalf("Start() = %+v, want deploy.Failure with interrupted %v", err, tt.want)
			}
		})
	}
}

// fakeContainer는 가짜 Docker의 blog-1 컨테이너다. 만들면 멈춰 있고(created) 시작해야 실행 상태(running)가 된다.
type fakeContainer struct {
	created  container.CreateRequest
	status   string
	warnings string // 생성 응답에 실을 Docker의 경고(JSON 배열)
}

// serve는 컨테이너의 생성·시작·조회 요청에 답한다. 그 밖의 요청은 시험 실패다.
func (c *fakeContainer) serve(t *testing.T, w http.ResponseWriter, req *http.Request) {
	switch req.Method + " " + req.URL.Path {
	case "POST /containers/create":
		if err := json.NewDecoder(req.Body).Decode(&c.created); err != nil {
			t.Error(err)
		}
		c.status = "created"
		fmt.Fprintf(w, `{"Id":"blog-1","Warnings":[%s]}`, c.warnings)
	case "POST /containers/blog-1/start":
		c.status = "running"
		w.WriteHeader(http.StatusNoContent)
	case "GET /containers/blog-1/json":
		if c.status == "" {
			http.Error(w, `{"message":"No such container: blog-1"}`, http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"Id":"blog-1","State":{"Status":%q}}`, c.status)
	default:
		t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// networks는 만든 컨테이너가 붙는 네트워크다.
func (c *fakeContainer) networks() []string {
	var networks []string
	if c.created.HostConfig != nil {
		networks = append(networks, string(c.created.HostConfig.NetworkMode))
	}
	if c.created.NetworkingConfig != nil {
		for name := range c.created.NetworkingConfig.EndpointsConfig {
			if !slices.Contains(networks, name) {
				networks = append(networks, name)
			}
		}
	}
	return networks
}

func requireRunning(t *testing.T, r *Runtime) {
	t.Helper()
	if state, err := r.State(t.Context(), "blog-1"); err != nil || state != protocol.ContainerRunning {
		t.Fatalf("State() after Start() = %q, %v; want running", state, err)
	}
}

func TestStartUsesMatchingNetworkAfterConflictAndSetsLimits(t *testing.T) {
	t.Run("with port", func(t *testing.T) { testStartContainer(t, 8123, []string{"PORT=8123"}) })
	t.Run("old server", func(t *testing.T) { testStartContainer(t, 0, nil) })
}

func testStartContainer(t *testing.T, port int, wantEnv []string) {
	limits := Limits{Memory: 256 << 20, NanoCPUs: 750_000_000, Pids: 123}
	conflicted := false
	var fake fakeContainer
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /networks":
			filters := req.URL.Query().Get("filters")
			if !strings.Contains(filters, LabelAppID+"=42") || !strings.Contains(filters, LabelApp+"=blog") {
				t.Errorf("network filters = %q", filters)
			}
			items := []network.Summary{{ID: "wrong-net", Labels: map[string]string{LabelAppID: "42", LabelApp: "other"}}}
			if conflicted { // 다른 쪽이 만든 네트워크는 충돌한 뒤에 보인다.
				items = append(items, network.Summary{ID: "blog-net", Labels: map[string]string{LabelAppID: "42", LabelApp: "blog"}})
			}
			json.NewEncoder(w).Encode(items)
		case "POST /networks/create":
			var opts network.CreateRequest
			if err := json.NewDecoder(req.Body).Decode(&opts); err != nil {
				t.Error(err)
			}
			if opts.Name != "liftoff-app-42-blog" || opts.Driver != "bridge" || opts.Internal ||
				opts.Labels[LabelAppID] != "42" || opts.Labels[LabelApp] != "blog" {
				t.Errorf("network create options = %+v", opts)
			}
			conflicted = true
			http.Error(w, `{"message":"network with this name already exists"}`, http.StatusConflict)
		default:
			fake.serve(t, w, req)
		}
	})
	r := NewRuntime(cli, "proxy", limits, slog.New(slog.DiscardHandler))
	if err := r.Start(t.Context(), deploy.ContainerSpec{Port: port, AppID: 42, AppName: "blog", Image: "sha256:test", Name: "blog-1"}); err != nil {
		t.Fatal(err)
	}
	requireRunning(t, r)
	if !slices.Equal(fake.created.Env, wantEnv) {
		t.Errorf("env = %v, want %v", fake.created.Env, wantEnv)
	}
	if got := fake.networks(); !slices.Equal(got, []string{"blog-net"}) {
		t.Errorf("container networks = %v, want only blog-net", got)
	}
	host := fake.created.HostConfig
	if host == nil || host.Memory != limits.Memory || host.MemorySwap != limits.Memory ||
		host.NanoCPUs != limits.NanoCPUs || host.PidsLimit == nil || *host.PidsLimit != limits.Pids ||
		host.Init != nil || !slices.Contains(host.SecurityOpt, "no-new-privileges") ||
		host.RestartPolicy.Name != container.RestartPolicyUnlessStopped {
		t.Errorf("container host config = %+v", host)
	}
}

func TestStartLogsDockerWarnings(t *testing.T) {
	fake := fakeContainer{warnings: `"example Docker warning"`}
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method+" "+req.URL.Path == "GET /networks" {
			json.NewEncoder(w).Encode([]network.Summary{{ID: "blog-net", Labels: map[string]string{LabelAppID: "42", LabelApp: "blog"}}})
			return
		}
		fake.serve(t, w, req)
	})
	var logs bytes.Buffer
	r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err := r.Start(t.Context(), deploy.ContainerSpec{AppID: 42, AppName: "blog", Image: "sha256:test", Name: "blog-1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "example Docker warning") {
		t.Fatalf("logs = %q, want the Docker warning", logs.String())
	}
}

func TestStartCanAllowPrivilegeEscalation(t *testing.T) {
	var fake fakeContainer
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method+" "+req.URL.Path == "GET /networks" {
			json.NewEncoder(w).Encode([]network.Summary{{ID: "blog-net", Labels: map[string]string{LabelAppID: "42", LabelApp: "blog"}}})
			return
		}
		fake.serve(t, w, req)
	})
	r := NewRuntime(cli, "proxy", Limits{Pids: 1}, slog.New(slog.DiscardHandler))
	r.AllowPrivilegeEscalation = true
	if err := r.Start(t.Context(), deploy.ContainerSpec{AppID: 42, AppName: "blog", Image: "sha256:test", Name: "blog-1"}); err != nil {
		t.Fatal(err)
	}
	requireRunning(t, r)
	if host := fake.created.HostConfig; host == nil || slices.Contains(host.SecurityOpt, "no-new-privileges") {
		t.Errorf("container host config = %+v, want no no-new-privileges", host)
	}
}

func TestEnsureProxyAttachedSkipsLegacyAndExistingNetworks(t *testing.T) {
	for _, tc := range []struct{ name, endpointID, inspectRef string }{
		{"by ID", "blog-net", "blog-net"},
		{"by name", "", "blog"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpointID, inspectRef := tc.endpointID, tc.inspectRef
			connects := 0
			cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.Method + " " + req.URL.Path {
				case "GET /containers/blog-1/json":
					fmt.Fprintf(w, `{"NetworkSettings":{"Networks":{"blog":{"NetworkID":%q},"legacy":{"NetworkID":"legacy-net"}}}}`, endpointID)
				case "GET /networks/legacy-net":
					fmt.Fprint(w, `{"Id":"legacy-net"}`)
				case "GET /networks/" + inspectRef:
					fmt.Fprint(w, `{"Id":"blog-net","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}}`)
				case "GET /containers/proxy/json":
					if connects == 0 {
						fmt.Fprint(w, `{"Id":"proxy-id","NetworkSettings":{"Networks":{}}}`)
					} else {
						fmt.Fprintf(w, `{"Id":"proxy-id","NetworkSettings":{"Networks":{"blog":{"NetworkID":%q}}}}`, endpointID)
					}
				case "POST /networks/blog-net/connect":
					var opts network.ConnectRequest
					if err := json.NewDecoder(req.Body).Decode(&opts); err != nil || opts.Container != "proxy-id" {
						t.Errorf("connect options = %+v, error = %v", opts, err)
					}
					connects++
				default:
					t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			for range 2 {
				if err := r.EnsureProxyAttached(t.Context(), "blog-1"); err != nil {
					t.Fatal(err)
				}
			}
			if connects != 1 {
				t.Errorf("proxy connect calls = %d, want 1", connects)
			}
		})
	}
}

func TestPruneImages(t *testing.T) {
	untagged := map[string]bool{}
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /images/json":
			filters := req.URL.Query().Get("filters")
			if !strings.Contains(filters, LabelAppID+"=42") || !strings.Contains(filters, LabelApp+"=blog") {
				t.Errorf("image filters = %q", filters)
			}
			fmt.Fprint(w, `[
				{"Id":"sha256:keep","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:keep-digest","RepoDigests":["reg/blog@sha256:alias","reg/blog@sha256:keep"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:in-use","RepoDigests":["reg/blog@sha256:in-use"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:multi","RepoTags":["blog:old","blog:alias"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:last-tag","RepoTags":["reg/blog@sha256:last-tag","blog:last"],"RepoDigests":["reg/blog@sha256:last-tag"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:untagged","RepoTags":["<none>:<none>"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:retired","RepoTags":["reg/blog@sha256:retired"],"RepoDigests":["reg/blog@sha256:retired","reg/blog@sha256:retired-alias"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:conflict","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:absent","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:rebuilt","RepoTags":["liftoff-blog:7-aaaa0001","liftoff-blog:7-bbbb0002"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:aliased","RepoTags":["liftoff-blog:8-cccc0003","blog:alias","liftoff-blog2:1"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:old-format","RepoTags":["liftoff-blog:5"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:other","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"other"}},
				{"Id":"sha256:unlabelled"}
			]`)
		case "GET /containers/json":
			if req.URL.Query().Get("all") != "1" {
				t.Error("container listing must include stopped containers")
			}
			fmt.Fprint(w, `[{"Image":"blog:formerly-used","ImageID":"sha256:in-use","State":"exited"}]`)
		default:
			// 이미지를 조회하지 않는다. 운영팀 태그가 붙은 이미지(multi, last-tag, aliased)는 건드리지 않고,
			// 이름으로는 이 앱의 Liftoff 저장소 태그만 떼며, 나머지는 ID로 지운다.
			ref, ok := strings.CutPrefix(req.URL.Path, "/images/")
			if req.Method != "DELETE" || !ok {
				t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if req.URL.Query().Has("force") {
				t.Error("image deletion must not be forced")
			}
			switch ref {
			case "sha256:untagged":
				fmt.Fprintf(w, `[{"Deleted":%q}]`, ref)
			case "sha256:retired":
				// 참조가 여럿 남은 이미지는 Docker가 ID로 지워 주지 않는다.
				if !untagged["reg/blog@sha256:retired"] || !untagged["reg/blog@sha256:retired-alias"] {
					http.Error(w, `{"message":"image is referenced in multiple repositories"}`, http.StatusConflict)
					return
				}
				fmt.Fprintf(w, `[{"Deleted":%q}]`, ref)
			case "reg/blog@sha256:retired", "reg/blog@sha256:retired-alias":
				untagged[ref] = true
				fmt.Fprintf(w, `[{"Untagged":%q}]`, ref)
			case "liftoff-blog:7-aaaa0001", "liftoff-blog:7-bbbb0002":
				// 같은 배포를 다시 빌드해 같은 이미지에 붙은 Liftoff 태그 둘을 모두 떼면 이미지가 지워진다.
				untagged[ref] = true
				if untagged["liftoff-blog:7-aaaa0001"] && untagged["liftoff-blog:7-bbbb0002"] {
					fmt.Fprintf(w, `[{"Untagged":%q},{"Deleted":"sha256:rebuilt"}]`, ref)
					return
				}
				fmt.Fprintf(w, `[{"Untagged":%q}]`, ref)
			case "liftoff-blog:5":
				fmt.Fprint(w, `[{"Untagged":"liftoff-blog:5"},{"Deleted":"sha256:old-format"}]`)
			case "sha256:conflict":
				http.Error(w, `{"message":"image has dependent child images"}`, http.StatusConflict)
			case "sha256:absent":
				http.Error(w, `{"message":"no such image"}`, http.StatusNotFound)
			default:
				t.Errorf("unexpected image deletion: %s", ref)
				w.WriteHeader(http.StatusNotFound)
			}
		}
	})
	r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.DiscardHandler))
	remove, err := r.PlanImagePrune(t.Context(), 42, "blog", []string{"sha256:keep", "reg/blog@sha256:keep"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := remove(t.Context())
	slices.Sort(got.Removed)
	slices.Sort(got.InUse)
	if err != nil || !slices.Equal(got.Removed, []string{"sha256:old-format", "sha256:rebuilt", "sha256:retired", "sha256:untagged"}) ||
		!slices.Equal(got.InUse, []string{"sha256:aliased", "sha256:conflict", "sha256:in-use", "sha256:last-tag", "sha256:multi"}) {
		t.Fatalf("PruneImages() = %+v, %v", got, err)
	}
}

func TestAgentPruneKeepsImageCreatedAfterGrant(t *testing.T) {
	var granted, sent atomic.Bool
	result := make(chan protocol.ResultRequest, 1)
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "POST /agent/v1/poll":
			if sent.Swap(true) {
				fmt.Fprint(w, `{}`)
				return
			}
			fmt.Fprint(w, `{"commands":[{"id":"prune","kind":"prune","payload":{"app_id":42,"app_name":"blog","keep":["sha256:keep"]}}]}`)
		case "POST /agent/v1/commands/prune/grant":
			granted.Store(true) // 허락할 때 생긴 이미지는 미리 정한 삭제 후보에 없다.
			fmt.Fprint(w, `{"granted":true}`)
		case "POST /agent/v1/commands/prune/result":
			var got protocol.ResultRequest
			if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
				t.Error(err)
			}
			result <- got
		case "GET /images/json":
			fmt.Fprint(w, `[{"Id":"sha256:old","RepoTags":["liftoff-blog:3-aaaa0000"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}}`)
			if granted.Load() {
				fmt.Fprint(w, `,{"Id":"sha256:new","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}}`)
			}
			fmt.Fprint(w, `]`)
		case "GET /containers/json":
			fmt.Fprint(w, `[]`)
		case "DELETE /images/liftoff-blog:3-aaaa0000":
			fmt.Fprint(w, `[{"Untagged":"liftoff-blog:3-aaaa0000"},{"Deleted":"sha256:old"}]`)
		default:
			t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := &agent.Agent{
		Server: agent.NewHTTPServer(cli.DaemonHost(), ""), ImagePruner: NewRuntime(cli, "proxy", Limits{}, log), Log: log,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second) // 시험이 멈췄을 때만 끊는다.
	done := make(chan struct{})
	go func() { defer close(done); a.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case got := <-result:
		var images protocol.PruneResult
		if err := json.Unmarshal(got.Result, &images); err != nil || got.Outcome != protocol.OutcomeOK ||
			!slices.Equal(images.Removed, []string{"sha256:old"}) || !granted.Load() {
			t.Fatalf("prune result = %+v, images = %+v, decode error = %v", got, images, err)
		}
	case <-ctx.Done():
		t.Fatal("agent did not report the prune result")
	}
}

// State는 Docker의 컨테이너 상태를 Liftoff의 상태로 바꾼다. 없는 컨테이너는 missing이고, 다시 시작할 수 있는
// 끝났거나 만들기만 한 것만 stopped다. 지우다 실패한 것(dead)과 지우는 중인 것(removing)은 stopped가 아니다.
// Docker에 닿지 못하면 오류다.
func TestStateMapsDockerStatus(t *testing.T) {
	cases := map[string]string{
		"running": protocol.ContainerRunning, "paused": protocol.ContainerPaused, "restarting": protocol.ContainerRestarting,
		"exited": protocol.ContainerStopped, "created": protocol.ContainerStopped, "dead": protocol.ContainerDead,
		"removing": protocol.ContainerRemoving,
	}
	for status, want := range cases {
		t.Run(status, func(t *testing.T) {
			cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
				if req.Method+" "+req.URL.Path != "GET /containers/blog-1/json" {
					t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
				}
				fmt.Fprintf(w, `{"Id":"blog-1","State":{"Status":%q}}`, status)
			})
			r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if got, err := r.State(t.Context(), "blog-1"); err != nil || got != want {
				t.Fatalf("State() = %q, %v; want %q", got, err, want)
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
			http.Error(w, `{"message":"No such container: blog-1"}`, http.StatusNotFound)
		})
		r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if got, err := r.State(t.Context(), "blog-1"); err != nil || got != protocol.ContainerMissing {
			t.Fatalf("State() = %q, %v; want missing", got, err)
		}
	})
	t.Run("docker error", func(t *testing.T) {
		cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
			http.Error(w, `{"message":"daemon is busy"}`, http.StatusInternalServerError)
		})
		r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if got, err := r.State(t.Context(), "blog-1"); err == nil {
			t.Fatalf("State() = %q, want an error", got)
		}
	})
}

// StartStopped는 만든 설정 그대로 시작만 한다. Docker가 거절하거나(없는 컨테이너) 시작에 실패했다고 답하면(500)
// 확실한 실패다. 데몬이 처리했는지 알 수 없는 응답(503)은 확실한 실패로 보지 않는다.
func TestStartStopped(t *testing.T) {
	var starts []string
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "POST /containers/blog-1/start":
			starts = append(starts, "blog-1")
			w.WriteHeader(http.StatusNoContent)
		case "POST /containers/gone/start":
			http.Error(w, `{"message":"No such container: gone"}`, http.StatusNotFound)
		case "POST /containers/port-busy/start":
			http.Error(w, `{"message":"driver failed programming external connectivity: port is already allocated"}`, http.StatusInternalServerError)
		case "POST /containers/busy/start":
			http.Error(w, `{"message":"service unavailable"}`, http.StatusServiceUnavailable)
		default:
			t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := r.StartStopped(t.Context(), "blog-1"); err != nil || !slices.Equal(starts, []string{"blog-1"}) {
		t.Fatalf("StartStopped() = %v, starts = %v", err, starts)
	}
	var failure *deploy.Failure
	if err := r.StartStopped(t.Context(), "gone"); !errors.As(err, &failure) {
		t.Fatalf("StartStopped(gone) = %v, want a definite failure", err)
	}
	if err := r.StartStopped(t.Context(), "port-busy"); !errors.As(err, &failure) || !strings.Contains(failure.Reason, "already allocated") {
		t.Fatalf("StartStopped(port-busy) = %v, want a definite failure with the Docker error", err)
	}
	if err := r.StartStopped(t.Context(), "busy"); err == nil || errors.As(err, &failure) {
		t.Fatalf("StartStopped(busy) = %v, want an error that is not a definite failure", err)
	}
}
