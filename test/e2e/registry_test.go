//go:build e2e

package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/dockerrt"
	"github.com/sena-1212/liftoff/internal/protocol"
)

const registryTestUser = "registry-test"
const registryTestPassword = "registry-test-password"

func TestRegistry(t *testing.T) {
	if os.Getenv("LIFTOFF_TEST_REGISTRY_AGENT") == "1" {
		serveRegistryAgent(t)
		return
	}
	host := startTestRegistry(t)
	pushConfig := t.TempDir()
	writeRegistryConfig(t, pushConfig, host, registryTestPassword)
	app := uniqueName("registry-app")
	const appID = 42
	keep := pushRegistryImage(t, pushConfig, host, app, appID, 1)
	retire := pushRegistryImage(t, pushConfig, host, app, appID, 2)
	keepContainer, retireContainer := deploy.ContainerName(app, 1), deploy.ContainerName(app, 2)
	t.Cleanup(func() {
		tryDocker("rm", "-f", keepContainer, retireContainer)
		tryDocker("network", "rm", fmt.Sprintf("liftoff-app-%d-%s", appID, app))
	})

	config := t.TempDir()
	control := startRegistryAgent(t, config)
	httpClient := &http.Client{Timeout: time.Minute}
	run := func(kind string, payload any, wantOutcome string) protocol.ResultRequest {
		t.Helper()
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		cmd, err := json.Marshal(protocol.CommandMessage{ID: uniqueName(kind), Kind: kind, Payload: data})
		if err != nil {
			t.Fatal(err)
		}
		response, err := httpClient.Post(control+"/test/command", "application/json", bytes.NewReader(cmd))
		if err != nil {
			t.Fatalf("agent did not report %s result: %v", kind, err)
		}
		defer response.Body.Close()
		var got registryCommandResult
		if err := json.NewDecoder(response.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		var wantGrants int64
		if wantOutcome == protocol.OutcomeOK {
			wantGrants = 1
		}
		if got.Result.Outcome != wantOutcome || got.Grants != wantGrants {
			t.Fatalf("%s outcome=%s grants=%d, want outcome=%s grants=%d", kind, got.Result.Outcome, got.Grants, wantOutcome, wantGrants)
		}
		return got.Result
	}
	start := func(name, ref, outcome string) protocol.ResultRequest {
		t.Helper()
		return run(protocol.KindStart, deploy.ContainerSpec{AppID: appID, AppName: app, Name: name, Image: ref}, outcome)
	}
	wantFailure := func(ref, reason string) {
		t.Helper()
		result := start(keepContainer, ref, protocol.OutcomeFailed)
		if !strings.Contains(result.Reason, ref) || !strings.Contains(result.Reason, reason) ||
			strings.Contains(result.Reason, registryTestPassword) || strings.Contains(result.Reason, "wrong-password") {
			t.Fatalf("pull failure reason did not match the expected credential-free reason for %s", ref)
		}
		if _, err := tryDocker("container", "inspect", keepContainer); err == nil {
			t.Fatal("a container was created after a failed pull")
		}
	}
	wantFailure(keep, "registry config file is missing")
	writeRegistryConfig(t, config, host, "wrong-password")
	wantFailure(keep, "authentication or access denied")
	writeRegistryConfig(t, config, host, registryTestPassword)
	start(keepContainer, keep, protocol.OutcomeOK)
	start(retireContainer, retire, protocol.OutcomeOK)
	for name, ref := range map[string]string{keepContainer: keep, retireContainer: retire} {
		if got := docker(t, "inspect", "--format", "{{.Config.Image}} {{.State.Running}}", name); got != ref+" true" {
			t.Fatalf("container %s image and running state = %q, want %s true", name, got, ref)
		}
	}
	keepID, retireID := mustImageID(t, keep), mustImageID(t, retire)
	if keepID == "" || retireID == "" || keepID == retireID {
		t.Fatalf("wanted two distinct local registry images, got %q and %q", keepID, retireID)
	}
	docker(t, "rm", "-f", keepContainer, retireContainer)
	missing := host + "/" + app + "@sha256:" + strings.Repeat("0", 64)
	wantFailure(missing, "image not found")

	result := run(protocol.KindPrune, protocol.PrunePayload{AppID: appID, AppName: app, Keep: []string{keep}}, protocol.OutcomeOK)
	if kept, retired, retiredByID := mustImageID(t, keep), mustImageID(t, retire), mustImageID(t, retireID); kept != keepID || retired != "" || retiredByID != "" {
		t.Fatalf("prune result=%s, keep=%q want %q, retired digest=%q ID=%q", result.Result, kept, keepID, retired, retiredByID)
	}
	start(retireContainer, retire, protocol.OutcomeOK)
	if got := mustImageID(t, retire); got != retireID {
		t.Fatalf("image ID after pulling again = %q, want %q", got, retireID)
	}
}

func startTestRegistry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// 시험 사용자 암호의 bcrypt 해시다.
	const htpasswd = "registry-test:$2b$12$VSBFLLsn001.w4iJzxe2mutR6SplcGYxsA7hbJwpAgne3l4UNqEkG\n"
	if err := os.WriteFile(filepath.Join(dir, "htpasswd"), []byte(htpasswd), 0o644); err != nil {
		t.Fatal(err)
	}
	name := uniqueName("registry")
	// Docker Desktop에서도 데몬이 자기 루프백으로 이미지를 받는다.
	docker(t, "run", "-d", "--name", name, "--network", "host",
		"--mount", "type=bind,source="+dir+",target=/auth,readonly",
		"-e", "REGISTRY_HTTP_ADDR=127.0.0.1:0",
		"-e", "REGISTRY_AUTH=htpasswd", "-e", "REGISTRY_AUTH_HTPASSWD_REALM=Registry",
		"-e", "REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd", "registry:2")
	t.Cleanup(func() { tryDocker("rm", "-fv", name) })
	listening := regexp.MustCompile(`listening on (127\.0\.0\.1:[0-9]+)`)
	var host string
	eventually(t, 15*time.Second, "local registry to listen", func() bool {
		logs := docker(t, "logs", name)
		if match := listening.FindStringSubmatch(logs); match != nil {
			host = match[1]
		}
		return host != ""
	})
	return host
}

func writeRegistryConfig(t *testing.T, dir, host, password string) {
	t.Helper()
	auth := base64.StdEncoding.EncodeToString([]byte(registryTestUser + ":" + password))
	next := filepath.Join(dir, "config.next")
	data := fmt.Sprintf(`{"auths":{%q:{"auth":%q}}}`, host, auth)
	if err := os.WriteFile(next, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, filepath.Join(dir, "config.json")); err != nil {
		t.Fatal(err)
	}
}

func pushRegistryImage(t *testing.T, config, host, app string, appID, deploymentID int64) string {
	t.Helper()
	dir := t.TempDir()
	writeSampleApp(t, dir, sampleConfig{Port: appPort, HealthPath: appHealthPath})
	tag := fmt.Sprintf("%s/%s:%d", host, app, deploymentID)
	docker(t, "build", "-q", "--provenance=false", "-t", tag,
		"--label", fmt.Sprintf("%s=%d", dockerrt.LabelAppID, appID), "--label", dockerrt.LabelApp+"="+app,
		"--label", fmt.Sprintf("%s=%d", dockerrt.LabelDeploymentID, deploymentID), dir)
	t.Cleanup(func() { tryDocker("rmi", tag) })
	id := mustImageID(t, tag)
	docker(t, "--config", config, "push", tag)
	ref := docker(t, "image", "inspect", "--format", "{{index .RepoDigests 0}}", tag)
	if !strings.HasPrefix(ref, host+"/"+app+"@sha256:") || id == "" {
		t.Fatalf("registry image ID and digest = %q and %q", id, ref)
	}
	t.Cleanup(func() { tryDocker("rmi", ref) })
	docker(t, "rmi", tag)
	if mustImageID(t, ref) != "" || mustImageID(t, id) != "" {
		t.Fatalf("image %s still exists locally after removing the pushed tag", ref)
	}
	return ref
}

func startRegistryAgent(t *testing.T, config string) string {
	t.Helper()
	dir := t.TempDir()
	env := append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+docker(t, "version", "--format", "{{.Server.Arch}}"))
	for _, args := range [][]string{
		{"build", "-tags", "liftoff_test", "-o", filepath.Join(dir, "liftoff-agent"), "./cmd/liftoff-agent"},
		{"test", "-c", "-tags", "e2e", "-o", filepath.Join(dir, "registry-test"), "./test/e2e"},
	} {
		build := exec.Command("go", args...)
		build.Dir, build.Env = repoRoot(t), env
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build registry test agent: %v\n%s", err, out)
		}
	}
	dockerfile := "FROM scratch\nCOPY liftoff-agent registry-test /\nENTRYPOINT [\"/registry-test\", \"-test.run=^TestRegistry$\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	image := "liftoff-e2e:" + uniqueName("registry-agent")
	docker(t, "build", "-q", "-t", image, dir)
	t.Cleanup(func() { tryDocker("rmi", image) })
	socket, ok := strings.CutPrefix(dockerHost(t), "unix://")
	if !ok {
		t.Fatal("registry test agent needs a local Docker Unix socket")
	}
	name := uniqueName("registry-agent")
	docker(t, "run", "-d", "--name", name, "-p", "127.0.0.1::8080",
		"--mount", "type=bind,source="+socket+",target=/var/run/docker.sock",
		"--mount", "type=bind,source="+config+",target=/registry,readonly",
		"-e", "LIFTOFF_TEST_REGISTRY_AGENT=1", "-e", "LIFTOFF_TEST_DOCKER_LABELS", image)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := tryDocker("logs", "--tail", "60", name)
			t.Logf("registry agent log:\n%s", out)
		}
		tryDocker("rm", "-f", name)
	})
	control := "http://" + docker(t, "port", name, "8080/tcp")
	httpClient := &http.Client{Timeout: time.Second}
	eventually(t, 15*time.Second, "registry test agent server to listen", func() bool {
		response, err := httpClient.Get(control + "/ready")
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
	return control
}

type registryCommandResult struct {
	Result protocol.ResultRequest
	Grants int64
}

// 시험 서버와 에이전트를 같은 컨테이너에 두어 Docker 데몬과 시험 실행기의 루프백이 달라도 연결한다.
func serveRegistryAgent(t *testing.T) {
	commands := make(chan protocol.CommandMessage, 1)
	results := make(chan protocol.ResultRequest, 1)
	var grants atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /test/command", func(w http.ResponseWriter, r *http.Request) {
		var command protocol.CommandMessage
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		before := grants.Load()
		commands <- command
		select {
		case result := <-results:
			json.NewEncoder(w).Encode(registryCommandResult{Result: result, Grants: grants.Load() - before})
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("POST /agent/v1/poll", func(w http.ResponseWriter, r *http.Request) {
		var response protocol.PollResponse
		select {
		case cmd := <-commands:
			response.Commands = []protocol.CommandMessage{cmd}
		default:
		}
		json.NewEncoder(w).Encode(response)
	})
	mux.HandleFunc("POST /agent/v1/commands/{id}/grant", func(w http.ResponseWriter, r *http.Request) {
		grants.Add(1)
		json.NewEncoder(w).Encode(protocol.GrantResponse{Granted: true})
	})
	mux.HandleFunc("POST /agent/v1/commands/{id}/result", func(w http.ResponseWriter, r *http.Request) {
		var result protocol.ResultRequest
		if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		results <- result
	})
	process := exec.CommandContext(t.Context(), "/liftoff-agent")
	process.Env = append(os.Environ(), "LIFTOFF_SERVER_URL=http://127.0.0.1:8080", "LIFTOFF_REGISTRY_CONFIG=/registry/config.json")
	process.Stdout, process.Stderr = os.Stdout, os.Stderr
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	defer process.Wait()
	server := &http.Server{Addr: ":8080", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := server.ListenAndServe(); err != nil {
		process.Process.Kill()
		t.Fatal(err)
	}
}
