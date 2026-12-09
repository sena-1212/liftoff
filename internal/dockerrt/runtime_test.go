package dockerrt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/deploy"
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
	err := r.Start(t.Context(), deploy.ContainerSpec{AppID: 42, AppName: "blog", Image: "sha256:test", Name: "blog-1"})
	var failure *deploy.Failure
	if !errors.As(err, &failure) || !strings.Contains(failure.Reason, "address pools") {
		t.Fatalf("Start() = %v, want deploy.Failure with the Docker error", err)
	}
}

func TestStartUsesMatchingNetworkAfterConflictAndSetsLimits(t *testing.T) {
	lists := 0
	limits := Limits{Memory: 256 << 20, NanoCPUs: 750_000_000, Pids: 123}
	var logs bytes.Buffer
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /networks":
			lists++
			filters := req.URL.Query().Get("filters")
			if !strings.Contains(filters, LabelAppID+"=42") || !strings.Contains(filters, LabelApp+"=blog") {
				t.Errorf("network filters = %q", filters)
			}
			items := []network.Summary{{ID: "wrong-net", Labels: map[string]string{LabelAppID: "42", LabelApp: "other"}}}
			if lists == 2 {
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
			http.Error(w, `{"message":"network with this name already exists"}`, http.StatusConflict)
		case "POST /containers/create":
			var opts container.CreateRequest
			if err := json.NewDecoder(req.Body).Decode(&opts); err != nil {
				t.Error(err)
			}
			host := opts.HostConfig
			if host == nil || host.NetworkMode != "blog-net" || host.Memory != limits.Memory || host.MemorySwap != limits.Memory ||
				host.NanoCPUs != limits.NanoCPUs || host.PidsLimit == nil || *host.PidsLimit != limits.Pids ||
				host.RestartPolicy.Name != container.RestartPolicyUnlessStopped || opts.NetworkingConfig != nil {
				t.Errorf("container create options = %+v", host)
			}
			fmt.Fprint(w, `{"Id":"blog-1","Warnings":["example Docker warning"]}`)
		case "POST /containers/blog-1/start":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	r := NewRuntime(cli, "proxy", limits, slog.New(slog.NewTextHandler(&logs, nil)))
	err := r.Start(t.Context(), deploy.ContainerSpec{AppID: 42, AppName: "blog", Image: "sha256:test", Name: "blog-1"})
	if err != nil || lists != 2 || !strings.Contains(logs.String(), "example Docker warning") {
		t.Fatalf("Start() = %v, network lists = %d, logs = %q", err, lists, logs.String())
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
	var deletes []string
	var logs bytes.Buffer
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /images/json":
			filters := req.URL.Query().Get("filters")
			if !strings.Contains(filters, LabelAppID+"=42") || !strings.Contains(filters, LabelApp+"=blog") {
				t.Errorf("image filters = %q", filters)
			}
			fmt.Fprint(w, `[
				{"Id":"sha256:keep","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:in-use","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:multi","RepoTags":["blog:old","blog:alias"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:last-tag","RepoTags":["blog:last"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:untagged","RepoTags":["<none>:<none>"],"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:conflict","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:absent","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"sha256:other","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"other"}},
				{"Id":"sha256:unlabelled"}
			]`)
		case "GET /containers/json":
			if req.URL.Query().Get("all") != "1" {
				t.Error("container listing must include stopped containers")
			}
			fmt.Fprint(w, `[{"Image":"blog:formerly-used","ImageID":"sha256:in-use","State":"exited"}]`)
		default:
			ref, ok := strings.CutPrefix(req.URL.Path, "/images/")
			if req.Method != "DELETE" || !ok {
				t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if req.URL.Query().Has("force") {
				t.Error("image deletion must not be forced")
			}
			deletes = append(deletes, ref)
			switch ref {
			case "blog:old", "blog:alias":
				fmt.Fprintf(w, `[{"Untagged":%q}]`, ref)
			case "blog:last":
				fmt.Fprint(w, `[{"Untagged":"blog:last"},{"Deleted":"sha256:last-tag"}]`)
			case "sha256:multi", "sha256:untagged":
				fmt.Fprintf(w, `[{"Deleted":%q}]`, ref)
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
	r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	got, err := r.PruneImages(t.Context(), 42, "blog", []string{"sha256:keep"})
	if err != nil || !slices.Equal(got.Removed, []string{"sha256:multi", "sha256:last-tag", "sha256:untagged"}) ||
		!slices.Equal(got.InUse, []string{"sha256:in-use", "sha256:conflict"}) {
		t.Fatalf("PruneImages() = %+v, %v", got, err)
	}
	want := []string{"blog:old", "blog:alias", "sha256:multi", "blog:last", "sha256:untagged", "sha256:conflict", "sha256:absent"}
	if !slices.Equal(deletes, want) {
		t.Errorf("deletions = %v, want %v", deletes, want)
	}
	if !strings.Contains(logs.String(), "level=DEBUG msg=\"docker image already absent\" image=sha256:absent") {
		t.Errorf("missing Debug log for already absent image: %s", &logs)
	}
}
