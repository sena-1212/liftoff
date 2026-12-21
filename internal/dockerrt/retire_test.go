package dockerrt

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/network"
)

// RemoveAppNetworks는 앱 ID와 앱 이름 라벨이 둘 다 맞는 네트워크만 지운다. 프록시는 그 네트워크에서만 떼고, 프록시의
// 다른 앱 네트워크 연결은 그대로 둔다.
func TestRemoveAppNetworks(t *testing.T) {
	const blogLabels = `{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}`
	for _, tc := range []struct {
		name string
		// listed는 Docker가 돌려주는 네트워크다. 같은 이름으로 다시 만든 앱(ID 43)의 네트워크는 필터가 걸러 내지만,
		// 필터가 무시돼 함께 오더라도 지우지 않아야 한다.
		listed string
		// proxy는 프록시 컨테이너의 조회 응답이다. 비어 있으면 프록시가 없다(404).
		proxy          string
		disconnectFail bool
		want           []string
		wantErr        string
	}{
		{
			name: "detaches the proxy from that network only",
			listed: `[{"Id":"blog-net","Name":"liftoff-app-42-blog","Labels":` + blogLabels + `},
				{"Id":"new-blog-net","Name":"liftoff-app-43-blog","Labels":{"dev.liftoff.app-id":"43","dev.liftoff.app":"blog"}}]`,
			proxy: `{"Id":"proxy-id","NetworkSettings":{"Networks":{"liftoff-app-42-blog":{"NetworkID":"blog-net"},"liftoff-app-9-shop":{"NetworkID":"shop-net"}}}}`,
			want:  []string{"POST /networks/blog-net/disconnect", "DELETE /networks/blog-net"},
		},
		{
			name:   "proxy is not attached",
			listed: `[{"Id":"blog-net","Name":"liftoff-app-42-blog","Labels":` + blogLabels + `}]`,
			proxy:  `{"Id":"proxy-id","NetworkSettings":{"Networks":{"liftoff-app-9-shop":{"NetworkID":"shop-net"}}}}`,
			want:   []string{"DELETE /networks/blog-net"},
		},
		{
			name:   "no proxy container",
			listed: `[{"Id":"blog-net","Name":"liftoff-app-42-blog","Labels":` + blogLabels + `}]`,
			want:   []string{"DELETE /networks/blog-net"},
		},
		{
			name:   "already removed",
			listed: `[]`,
			proxy:  `{"Id":"proxy-id"}`,
		},
		{
			name:           "detach fails and the proxy is still attached",
			listed:         `[{"Id":"blog-net","Name":"liftoff-app-42-blog","Labels":` + blogLabels + `}]`,
			proxy:          `{"Id":"proxy-id","NetworkSettings":{"Networks":{"liftoff-app-42-blog":{"NetworkID":"blog-net"}}}}`,
			disconnectFail: true,
			want:           []string{"POST /networks/blog-net/disconnect"},
			wantErr:        "detach proxy",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
				switch call := req.Method + " " + req.URL.Path; call {
				case "GET /networks":
					filters := req.URL.Query().Get("filters")
					if !strings.Contains(filters, LabelAppID+"=42") || !strings.Contains(filters, LabelApp+"=blog") {
						t.Errorf("network filters = %q", filters)
					}
					fmt.Fprint(w, tc.listed)
				case "GET /containers/proxy/json":
					if tc.proxy == "" {
						http.Error(w, `{"message":"No such container: proxy"}`, http.StatusNotFound)
						return
					}
					fmt.Fprint(w, tc.proxy)
				case "POST /networks/blog-net/disconnect":
					calls = append(calls, call)
					var opts network.DisconnectRequest
					if err := json.NewDecoder(req.Body).Decode(&opts); err != nil || opts.Container != "proxy-id" || opts.Force {
						t.Errorf("disconnect options = %+v, error = %v", opts, err)
					}
					if tc.disconnectFail {
						http.Error(w, `{"message":"docker is busy"}`, http.StatusInternalServerError)
					}
				case "DELETE /networks/blog-net":
					calls = append(calls, call)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected Docker call %s", call)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.DiscardHandler))
			err := r.RemoveAppNetworks(t.Context(), 42, "blog")
			if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("RemoveAppNetworks() = %v, want error containing %q", err, tc.wantErr)
			}
			if !slices.Equal(calls, tc.want) {
				t.Fatalf("Docker calls = %v, want %v", calls, tc.want)
			}
		})
	}
}

// 네트워크가 지워지는 사이에 다른 명령이 먼저 지웠으면(404) 성공이다. AppNetworks는 그 앱의 네트워크 이름만 돌려준다.
func TestAppNetworksAndRemovalOfAVanishedNetwork(t *testing.T) {
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /networks":
			fmt.Fprint(w, `[{"Id":"blog-net","Name":"liftoff-app-42-blog","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}},
				{"Id":"other-net","Name":"liftoff-app-42-other","Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"other"}}]`)
		case "GET /containers/proxy/json":
			fmt.Fprint(w, `{"Id":"proxy-id"}`)
		case "DELETE /networks/blog-net":
			http.Error(w, `{"message":"network blog-net not found"}`, http.StatusNotFound)
		default:
			t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.DiscardHandler))
	if got, err := r.AppNetworks(t.Context(), 42, "blog"); err != nil || !slices.Equal(got, []string{"liftoff-app-42-blog"}) {
		t.Fatalf("AppNetworks() = %v, %v", got, err)
	}
	if err := r.RemoveAppNetworks(t.Context(), 42, "blog"); err != nil {
		t.Fatalf("RemoveAppNetworks() = %v, want success for a network that is already gone", err)
	}
}

// RemoveAppImages는 그 앱의 이미지를 남길 것 없이 지운다. 정리(prune)와 같이 컨테이너가 쓰는 이미지와 Liftoff가 붙이지
// 않은 태그가 있는 이미지는 지우지 않는다. AppImages는 지우지 못한 이미지도 모두 센다.
func TestAppImages(t *testing.T) {
	const labels = `"Labels":{"dev.liftoff.app-id":"42","dev.liftoff.app":"blog"}`
	removed := map[string]bool{}
	untagged := map[string]bool{}
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /images/json":
			filters := req.URL.Query().Get("filters")
			if !strings.Contains(filters, LabelAppID+"=42") || !strings.Contains(filters, LabelApp+"=blog") {
				t.Errorf("image filters = %q", filters)
			}
			var items []string
			for _, item := range []struct{ id, body string }{
				{"sha256:serving", `{"Id":"sha256:serving","RepoTags":["liftoff-blog:7-aaaa0001"],"RepoDigests":["reg/blog@sha256:serving"],` + labels + `}`},
				{"sha256:old", `{"Id":"sha256:old",` + labels + `}`},
				{"sha256:in-use", `{"Id":"sha256:in-use",` + labels + `}`},
				{"sha256:operator", `{"Id":"sha256:operator","RepoTags":["liftoff-blog:7-aaaa0002","blog:debug"],` + labels + `}`},
				// 같은 이름으로 다시 만든 앱(ID 43)의 이미지와 라벨이 없는 이미지는 필터가 무시돼 함께 오더라도 건드리지 않는다.
				{"sha256:recreated", `{"Id":"sha256:recreated","Labels":{"dev.liftoff.app-id":"43","dev.liftoff.app":"blog"}}`},
				{"sha256:unlabelled", `{"Id":"sha256:unlabelled"}`},
			} {
				if !removed[item.id] {
					items = append(items, item.body)
				}
			}
			fmt.Fprintf(w, "[%s]", strings.Join(items, ","))
		case "GET /containers/json":
			fmt.Fprint(w, `[{"Image":"other","ImageID":"sha256:in-use","State":"exited"}]`)
		default:
			ref, ok := strings.CutPrefix(req.URL.Path, "/images/")
			if req.Method != "DELETE" || !ok || req.URL.Query().Has("force") {
				t.Errorf("unexpected Docker call %s %s", req.Method, req.URL)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			switch ref {
			case "liftoff-blog:7-aaaa0001", "reg/blog@sha256:serving":
				untagged[ref] = true
				fmt.Fprintf(w, `[{"Untagged":%q}]`, ref)
			case "sha256:serving", "sha256:old":
				// 태그와 다이제스트가 남은 이미지는 Docker가 ID로 지워 주지 않는다.
				if ref == "sha256:serving" && (!untagged["liftoff-blog:7-aaaa0001"] || !untagged["reg/blog@sha256:serving"]) {
					http.Error(w, `{"message":"image is referenced in multiple repositories"}`, http.StatusConflict)
					return
				}
				removed[ref] = true
				fmt.Fprintf(w, `[{"Deleted":%q}]`, ref)
			default:
				t.Errorf("unexpected image deletion: %s", ref)
				w.WriteHeader(http.StatusNotFound)
			}
		}
	})
	r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.DiscardHandler))
	images := func() []string {
		t.Helper()
		got, err := r.AppImages(t.Context(), 42, "blog")
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		return got
	}
	if got := images(); !slices.Equal(got, []string{"sha256:in-use", "sha256:old", "sha256:operator", "sha256:serving"}) {
		t.Fatalf("AppImages() = %v", got)
	}
	if err := r.RemoveAppImages(t.Context(), 42, "blog"); err != nil {
		t.Fatal(err)
	}
	// 컨테이너가 아직 쓰는 이미지는 남은 것으로 알린다. 서버는 컨테이너가 지워진 뒤 다시 보낸다.
	if got := images(); !slices.Equal(got, []string{"sha256:in-use", "sha256:operator"}) {
		t.Fatalf("AppImages() after removal = %v", got)
	}
	// 다시 지워도 성공이다.
	if err := r.RemoveAppImages(t.Context(), 42, "blog"); err != nil {
		t.Fatal(err)
	}
}
