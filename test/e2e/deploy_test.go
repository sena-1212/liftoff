//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 기준 1: 등록 브랜치의 직접 push와 merge 결과 각각에 대해, 앱 주소가 그 push의 after 커밋으로 응답한다.
func TestDeployDirectPushAndMerge(t *testing.T) {
	s := newSystem(t, systemOptions{})
	repo := newRepo(t)
	first := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	host := app + ".localhost"

	if got := requestApp(t, host, "/"); got.Status != http.StatusNotFound {
		t.Fatalf("app answered %d before its first deployment, want 404", got.Status)
	}

	// 직접 push
	id1 := s.push(repo, first)
	rec := s.waitStatus(app, id1, "succeeded", 90*time.Second)
	if !rec.Serving || rec.Kind != "auto" || rec.CommitSHA != first {
		t.Fatalf("record after first deployment = %+v", rec)
	}
	if got := requestApp(t, host, "/"); got.Status != http.StatusOK || got.SHA != first {
		t.Fatalf("app answered %+v, want sha %s", got, first)
	}

	// merge: 다른 브랜치의 커밋을 main에 합친 merge 커밋이 after다.
	repo.git("checkout", "--quiet", "-b", "feature")
	repo.commit("feature work")
	repo.git("checkout", "--quiet", "main")
	repo.git("merge", "--quiet", "--no-ff", "-m", "merge feature", "feature")
	merged := repo.git("rev-parse", "HEAD")
	if parents := repo.git("rev-list", "--parents", "-n", "1", merged); len(splitFields(parents)) != 3 {
		t.Fatalf("%s is not a merge commit: %s", merged, parents)
	}

	id2 := s.push(repo, merged)
	s.waitStatus(app, id2, "succeeded", 90*time.Second)
	if got := requestApp(t, host, "/"); got.SHA != merged {
		t.Fatalf("app answered %+v, want sha %s", got, merged)
	}
	// 서비스 중 표시는 마지막으로 전환에 성공한 기록 하나다.
	if s.record(app, id1).Serving || !s.record(app, id2).Serving {
		t.Fatalf("serving flags are wrong: %+v", s.history(app))
	}
	// 이전 컨테이너는 드레인 뒤 지워지고 새 컨테이너만 남는다.
	eventually(t, 30*time.Second, "the previous container to be removed", func() bool {
		return len(containers(t, app)) == 1
	})
	// 서비스한 이미지는 롤백에 쓰도록 남아 있다.
	if images := splitFields(docker(t, "images", "-q", "liftoff-"+app)); len(images) != 2 {
		t.Fatalf("%d images kept for the app, want 2", len(images))
	}
}

func TestDeployLatestWithoutWebhook(t *testing.T) {
	s := newSystem(t, systemOptions{})
	repo := newRepo(t)
	repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)

	latest := repo.commit("push missed while the server was down")
	repo.git("checkout", "--quiet", "-b", "other")
	repo.commit("a newer commit on a different branch")

	status, body := s.api(http.MethodPost, "/apps/"+app+"/deployments", nil)
	if status != http.StatusAccepted {
		t.Fatalf("deploy latest: %d %v", status, body)
	}
	id := actionID(t, body)
	rec := s.waitStatus(app, id, "succeeded", deployWait)
	if !rec.Serving || rec.Kind != "deploy_latest" || rec.CommitSHA != latest {
		t.Fatalf("deploy latest record = %+v, want serving commit %s", rec, latest)
	}
	wantAnswer(t, app, latest, id)
}

func splitFields(s string) []string {
	var out []string
	field := ""
	for _, c := range s {
		if c == ' ' || c == '\n' || c == '\t' {
			if field != "" {
				out = append(out, field)
				field = ""
			}
			continue
		}
		field += string(c)
	}
	if field != "" {
		out = append(out, field)
	}
	return out
}

// sampler는 앱 주소에 짧은 요청을 계속 보내며 응답을 적는다.
type sampler struct {
	stop    chan struct{}
	once    sync.Once
	done    chan struct{}
	mu      sync.Mutex
	samples []sample
}

type sample struct {
	at     time.Time // 요청을 보낸 시각
	gotAt  time.Time // 응답 본문까지 받은 시각
	status int
	sha    string
	err    error
}

func startSampler(t *testing.T, host string, every time.Duration) *sampler {
	s := &sampler{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		client := &http.Client{Timeout: 10 * time.Second}
		for {
			select {
			case <-s.stop:
				return
			default:
			}
			at := time.Now()
			req, _ := http.NewRequest(http.MethodGet, proxyURL+"/", nil)
			req.Host = host
			resp, err := client.Do(req)
			smp := sample{at: at, err: err}
			if err == nil {
				var body struct {
					SHA string `json:"sha"`
				}
				json.NewDecoder(resp.Body).Decode(&body)
				resp.Body.Close()
				smp.status, smp.sha = resp.StatusCode, body.SHA
			}
			smp.gotAt = time.Now()
			s.mu.Lock()
			s.samples = append(s.samples, smp)
			s.mu.Unlock()
			time.Sleep(every)
		}
	}()
	t.Cleanup(func() { s.finish() })
	return s
}

func (s *sampler) waitSamples(t *testing.T, since time.Time, n int, sha string) {
	t.Helper()
	eventually(t, 30*time.Second, "app responses during the test", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		count := 0
		for _, x := range s.samples {
			if x.at.After(since) && (sha == "" || x.sha == sha) {
				count++
			}
		}
		return count >= n
	})
}

func (s *sampler) finish() []sample {
	s.once.Do(func() { close(s.stop) })
	<-s.done
	return s.samples
}

// 기준 6: 새 컨테이너가 헬스체크를 통과하기 전에는 기존 버전만 응답하고, 통과한 뒤에 새 버전이 응답한다.
// 기본값이 아닌 포트와 헬스체크 경로를 등록한 앱으로 확인한다.
func TestDeploySwitchesOnlyAfterHealthCheck(t *testing.T) {
	s := newSystem(t, systemOptions{deployTimeout: heldLimit.String()})
	repo := newRepo(t)
	const port, healthPath = 9090, "/ready"
	v1 := repo.commitApp(sampleConfig{Port: port, HealthPath: healthPath})
	app := s.registerApp(repo, port, healthPath)
	host := app + ".localhost"
	s.waitStatus(app, s.push(repo, v1), "succeeded", 90*time.Second)

	v2 := repo.commitApp(sampleConfig{Port: port, HealthPath: healthPath, HealthHeld: true})
	held := startSampler(t, host, 100*time.Millisecond)
	id := s.push(repo, v2)
	eventually(t, 60*time.Second, "the new container to start", func() bool { return len(containers(t, app)) == 2 })
	name := deploy.ContainerName(app, id)
	sampleControl(t, name, port, "checked")
	newContainerAt := time.Now()
	// 헬스체크를 닫아 둔 채로 요청 20개를 받고, 마지막 요청의 응답까지 끝난 뒤에야 헬스체크를 연다.
	// 그래서 이 구간의 응답은 모두 헬스체크를 통과하기 전의 것이다.
	held.waitSamples(t, newContainerAt, 20, "")
	oldAfterNewStarted := 0
	for _, x := range held.finish() {
		if x.err != nil || x.status != http.StatusOK || x.sha != v1 {
			t.Fatalf("request at %s before the health check passed: status %d, sha %q, error %v; want 200 from %s",
				x.at.Format(time.StampMilli), x.status, x.sha, x.err, v1)
		}
		if x.at.After(newContainerAt) {
			oldAfterNewStarted++
		}
	}
	if oldAfterNewStarted < 20 {
		t.Fatalf("only %d responses after the new container started; want at least 20", oldAfterNewStarted)
	}

	// 헬스체크를 열면 기존 버전에서 새 버전으로 넘어가고, 되돌아가지 않는다.
	smp := startSampler(t, host, 100*time.Millisecond)
	released := time.Now()
	sampleControl(t, name, port, "ready-now")
	s.waitStatus(app, id, "succeeded", 90*time.Second)
	smp.waitSamples(t, released, 1, v2)
	seenNew := false
	for _, x := range smp.finish() {
		if x.err != nil || x.status != http.StatusOK {
			t.Fatalf("request at %s failed: status %d, error %v", x.at.Format(time.StampMilli), x.status, x.err)
		}
		switch x.sha {
		case v1:
			if seenNew {
				t.Fatalf("old version answered at %s after the new version had answered", x.at.Format(time.StampMilli))
			}
		case v2:
			seenNew = true
		default:
			t.Fatalf("unexpected sha %q", x.sha)
		}
	}
	if !seenNew {
		t.Fatal("the new version never answered")
	}
}

// 기준 7(배포): 전환을 가로지른 짧은 요청은 모두 성공하고, 이전 대상이 받은 긴 요청은 드레인 시간 안에 끝까지 응답하며,
// 드레인 뒤 이전 컨테이너는 종료된다.
func TestDrainFinishesRequestsDuringDeploy(t *testing.T) {
	s := newSystem(t, systemOptions{deployTimeout: heldLimit.String(), drainTimeout: heldLimit.String()})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	host := app + ".localhost"
	oldID := s.deployed(app, repo, v1)

	// 이전 대상이 긴 요청을 받으면 새 버전의 헬스체크를 허용한다.
	v2 := repo.commitApp(sampleConfig{HealthHeld: true})
	smp := startSampler(t, host, 50*time.Millisecond)
	id := s.push(repo, v2)
	eventually(t, 60*time.Second, "the new container to start", func() bool { return len(containers(t, app)) == 2 })

	resp := holdSlowRequest(t, proxyURL, host)
	headersAt := time.Now()
	sampleControl(t, deploy.ContainerName(app, id), appPort, "ready-now")
	// 새 버전의 응답 본문까지 받은 뒤에만 이전 버전이 긴 응답을 끝낼 수 있다.
	smp.waitSamples(t, headersAt, 1, v2)
	sampleControl(t, deploy.ContainerName(app, oldID), appPort, "finish-slow")
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body["end"] != "done" || body["sha"] != v1 {
		t.Fatalf("long request: body %v, error %v, want a complete answer from %s", body, err, v1)
	}
	s.waitStatus(app, id, "succeeded", 90*time.Second)
	for _, x := range smp.finish() {
		if x.err != nil || x.status != http.StatusOK {
			t.Fatalf("short request at %s failed: status %d, error %v", x.at.Format(time.StampMilli), x.status, x.err)
		}
	}
	eventually(t, 30*time.Second, "the previous container to be removed", func() bool {
		return len(containers(t, app)) == 1
	})
	if got := requestApp(t, host, "/"); got.SHA != v2 {
		t.Fatalf("app answered %+v, want sha %s", got, v2)
	}
}

// 기준 8: 빌드 실패, Dockerfile 없음, 헬스체크 실패를 첫 배포와 기존 버전이 있는 배포에서 일으킨다.
func TestFailureKeepsCurrentVersion(t *testing.T) {
	s := newSystem(t, systemOptions{deployTimeout: "4s"})

	failures := []struct {
		name      string
		breakRepo func(*gitRepo) string // 실패할 커밋을 만들고 SHA를 돌려준다
		wantStage string
	}{
		{"build fails", func(r *gitRepo) string {
			r.commitApp(sampleConfig{})
			r.write("Dockerfile", "FROM scratch\nCOPY does-not-exist /x\n")
			return r.commit("broken Dockerfile")
		}, "build"},
		{"no Dockerfile", func(r *gitRepo) string {
			r.commitApp(sampleConfig{})
			r.remove("Dockerfile")
			return r.commit("remove Dockerfile")
		}, "build"},
		{"health check fails", func(r *gitRepo) string {
			return r.commitApp(sampleConfig{HealthFail: true})
		}, "switch"},
	}
	for _, f := range failures {
		for _, existing := range []bool{false, true} {
			name := f.name + "/first deployment"
			if existing {
				name = f.name + "/with a serving version"
			}
			t.Run(name, func(t *testing.T) {
				s := s.forSubtest(t)
				repo := newRepo(t)
				app := ""
				good := ""
				if existing {
					good = repo.commitApp(sampleConfig{})
					app = s.registerApp(repo, appPort, appHealthPath)
					s.waitStatus(app, s.push(repo, good), "succeeded", 90*time.Second)
				}
				bad := f.breakRepo(repo)
				if app == "" {
					app = s.registerApp(repo, appPort, appHealthPath)
				}
				host := app + ".localhost"

				rec := s.waitStatus(app, s.push(repo, bad), "failed", 90*time.Second)
				if rec.Failure == nil || rec.Failure.Stage != f.wantStage || rec.Failure.Reason == "" {
					t.Fatalf("failure = %+v, want stage %s with a reason", rec.Failure, f.wantStage)
				}
				if rec.Serving {
					t.Fatal("failed deployment is marked as serving")
				}
				// 실패한 새 컨테이너는 남지 않는다.
				wantContainers := 0
				if existing {
					wantContainers = 1
				}
				eventually(t, 30*time.Second, "the failed container to be removed", func() bool {
					return len(containers(t, app)) == wantContainers
				})
				got := requestApp(t, host, "/")
				if existing {
					if got.Status != http.StatusOK || got.SHA != good {
						t.Fatalf("app answered %+v, want the serving version %s", got, good)
					}
				} else if got.Status != http.StatusNotFound {
					t.Fatalf("app answered %d after a failed first deployment, want 404", got.Status)
				}
			})
		}
	}
}

// 기준 15: 앱 프로세스가 비정상 종료되면 사람 손 없이 같은 버전이 다시 응답한다.
func TestCrashedAppRestarts(t *testing.T) {
	s := newSystem(t, systemOptions{})
	repo := newRepo(t)
	sha := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	host := app + ".localhost"
	s.waitStatus(app, s.push(repo, sha), "succeeded", 90*time.Second)
	container := containers(t, app)[0]

	// Docker는 10초 넘게 떠 있던 컨테이너의 재시작 간격을 처음 값으로 되돌린다.
	time.Sleep(11 * time.Second)
	crashAt := time.Now().Add(-time.Second)
	if got := requestApp(t, host, "/crash"); got.Status != http.StatusOK {
		t.Fatalf("crash request answered %d", got.Status)
	}
	// 앱 프로세스가 실제로 비정상 종료됐는지는 Docker의 종료 이벤트로 본다. 복구 방식(재시작·새 컨테이너)은 보지 않는다.
	eventually(t, 10*time.Second, "the app process to exit", func() bool {
		out := docker(t, "events", "--since", fmt.Sprint(crashAt.Unix()), "--until", fmt.Sprint(time.Now().Add(time.Second).Unix()),
			"--filter", "type=container", "--filter", "event=die", "--filter", "container="+container,
			"--format", "{{.Actor.Attributes.exitCode}}")
		return slices.Contains(strings.Fields(out), "1")
	})
	eventually(t, 30*time.Second, "the app to answer again", func() bool {
		req, _ := http.NewRequest(http.MethodGet, proxyURL+"/", nil)
		req.Host = host
		resp, err := appClient.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		var body struct {
			SHA string `json:"sha"`
		}
		json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode == http.StatusOK && body.SHA == sha
	})
	if got := containers(t, app); len(got) != 1 {
		t.Fatalf("containers = %v after the recovery, want one", got)
	}
}
