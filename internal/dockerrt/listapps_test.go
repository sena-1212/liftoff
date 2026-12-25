package dockerrt

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"

	"github.com/sena-1212/liftoff/internal/protocol"
)

func appLabels(id int, name string) map[string]string {
	return map[string]string{LabelAppID: fmt.Sprint(id), LabelApp: name}
}

func appContainer(id int, app, name string, state container.ContainerState) container.Summary {
	net := fmt.Sprintf("net-%d", id)
	return container.Summary{Names: []string{"/" + name}, Labels: appLabels(id, app), State: state,
		NetworkSettings: &container.NetworkSettingsSummary{Networks: map[string]*network.EndpointSettings{net: {NetworkID: net}}}}
}

func inspectProxy(networks ...string) container.InspectResponse {
	attached := map[string]*network.EndpointSettings{}
	for _, id := range networks {
		attached[id] = &network.EndpointSettings{NetworkID: id}
	}
	return container.InspectResponse{ID: "proxy", NetworkSettings: &container.NetworkSettings{Networks: attached}}
}

// listed는 앱 라벨이 있는 것만 답하는 Docker다. fail로 끝나는 조회는 실패한다.
func listed(t *testing.T, containers []container.Summary, proxy container.InspectResponse, fail string) (*Runtime, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if fail != "" && strings.HasSuffix(req.URL.Path, fail) {
			http.Error(w, `{"message":"unavailable"}`, http.StatusInternalServerError)
			return
		}
		filters := req.URL.Query().Get("filters")
		labeled := strings.Contains(filters, LabelAppID) && strings.Contains(filters, LabelApp)
		switch req.URL.Path {
		case "/containers/json":
			if all := req.URL.Query().Get("all"); !labeled || all != "1" && all != "true" {
				t.Errorf("containers are listed with %q, want every container of apps, stopped ones too", req.URL.RawQuery)
			}
			json.NewEncoder(w).Encode(containers)
		case "/networks":
			if !labeled {
				t.Errorf("networks are listed with %q, want only networks of apps", req.URL.RawQuery)
			}
			networks := []network.Summary{}
			for _, c := range containers {
				id := "net-" + c.Labels[LabelAppID]
				if !slices.ContainsFunc(networks, func(n network.Summary) bool { return n.ID == id }) {
					networks = append(networks, network.Summary{ID: id, Name: id, Labels: c.Labels})
				}
			}
			json.NewEncoder(w).Encode(networks)
		case "/containers/proxy/json":
			json.NewEncoder(w).Encode(proxy)
		default:
			t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return NewRuntime(cli, "proxy", Limits{}, slog.New(slog.DiscardHandler)), calls
}

// 요구 1: 앱마다 컨테이너의 이름과 상태, 프록시가 앱 네트워크에 붙어 있는지를 돌려준다.
func TestListApps(t *testing.T) {
	r, _ := listed(t, []container.Summary{
		appContainer(1, "blog", "liftoff-blog-11", container.StateRunning),
		appContainer(2, "shop", "liftoff-shop-12", container.StateExited),
		appContainer(1, "blog", "liftoff-blog-10", container.StateDead),
		appContainer(3, "blog", "liftoff-blog-13", container.StatePaused), // 같은 이름을 다시 쓴 다른 앱
	}, inspectProxy("net-1", "net-3"), "")
	got, err := r.ListApps(t.Context())
	want := []protocol.AppState{
		{ID: 1, Name: "blog", Containers: []protocol.ContainerState{{Name: "liftoff-blog-11", State: protocol.ContainerRunning}, {Name: "liftoff-blog-10", State: protocol.ContainerDead}}},
		{ID: 2, Name: "shop", Containers: []protocol.ContainerState{{Name: "liftoff-shop-12", State: protocol.ContainerStopped}}, ProxyDetached: true},
		{ID: 3, Name: "blog", Containers: []protocol.ContainerState{{Name: "liftoff-blog-13", State: protocol.ContainerPaused}}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ListApps = %+v, %v; want %+v", got, err, want)
	}
}

// 기준 6: 앱이 1개든 100개든 같은 횟수로 읽는다.
func TestListAppsCallsDoNotGrow(t *testing.T) {
	count := func(apps int) int32 {
		var containers []container.Summary
		var attached []string
		for id := 1; id <= apps; id++ {
			containers = append(containers, appContainer(id, fmt.Sprintf("app%d", id), fmt.Sprintf("liftoff-app%d-%d", id, id), container.StateRunning))
			attached = append(attached, fmt.Sprintf("net-%d", id))
		}
		r, calls := listed(t, containers, inspectProxy(attached...), "")
		if got, err := r.ListApps(t.Context()); err != nil || len(got) != apps {
			t.Fatalf("ListApps returned %d apps, %v; want %d", len(got), err, apps)
		}
		return calls.Load()
	}
	one, hundred := count(1), count(100)
	t.Logf("%d calls for one app, %d for 100", one, hundred)
	if one != hundred {
		t.Fatalf("%d calls for one app and %d for 100, want the same", one, hundred)
	}
}

// 기준 6: 하나라도 읽지 못하면 컨테이너가 없는 것이 아니라 오류다.
func TestListAppsFailsWhenUnreadable(t *testing.T) {
	for _, path := range []string{"/containers/json", "/networks", "/containers/proxy/json"} {
		t.Run(path, func(t *testing.T) {
			r, _ := listed(t, []container.Summary{appContainer(1, "blog", "liftoff-blog-1", container.StateRunning)}, inspectProxy("net-1"), path)
			if got, err := r.ListApps(t.Context()); err == nil {
				t.Fatalf("ListApps = %+v, want an error", got)
			}
		})
	}
}
