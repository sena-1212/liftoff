package dockerrt

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/agent"
)

const pullTestRef = "registry.example:5000/blog@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestEnsureImageUsesLocalDigest(t *testing.T) {
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" || req.URL.Path != "/images/"+pullTestRef+"/json" {
			t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
		}
		fmt.Fprint(w, `{"Id":"sha256:local"}`)
	})
	r := Runtime{cli: cli, RegistryConfig: filepath.Join(t.TempDir(), "config.json")}
	if err := r.EnsureImage(t.Context(), pullTestRef); err != nil {
		t.Fatal(err)
	}
}

const pullTestUser = "test-user"

// writeRegistryConfig는 호스트가 갱신할 때처럼 config.json을 새 파일로 바꿔 놓는다.
func writeRegistryConfig(t *testing.T, path, password string) (auth string) {
	t.Helper()
	auth = base64.StdEncoding.EncodeToString([]byte(pullTestUser + ":" + password))
	data := fmt.Sprintf(`{"auths":{"unrelated.example":{"auth":"wrong"},"registry.example:5000":{"auth":%q}}}`, auth)
	if err := os.WriteFile(path+".new", []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	return auth
}

// pullAPI는 로컬에 없는 이미지를 pull로 받게 하는 가짜 Docker다.
func pullAPI(t *testing.T, pull http.HandlerFunc) *client.Client {
	t.Helper()
	return dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /images/" + pullTestRef + "/json":
			http.Error(w, `{"message":"image not found"}`, http.StatusNotFound)
		case "POST /images/create":
			pull(w, req)
		default:
			t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// 자격 증명 파일이 바뀌면 다음 pull은 새 값을 쓴다.
func TestEnsureImageReloadsAuth(t *testing.T) {
	var sent atomic.Value
	config := filepath.Join(t.TempDir(), "config.json")
	cli := pullAPI(t, func(w http.ResponseWriter, req *http.Request) {
		query := req.URL.Query()
		repo, digest, _ := strings.Cut(pullTestRef, "@")
		if query.Get("fromImage") != repo || query.Get("tag") != digest {
			t.Errorf("unexpected pull query: %v", query)
		}
		auth, err := authconfig.Decode(req.Header.Get(registry.AuthHeader))
		if err != nil || auth.Username != pullTestUser || auth.ServerAddress != "registry.example:5000" {
			t.Errorf("registry credentials: user or server address is wrong (decode error %v)", err)
		} else {
			sent.Store(auth.Password)
		}
		fmt.Fprintln(w, `{"status":"pull started"}`)
	})
	r := Runtime{cli: cli, RegistryConfig: config}
	for attempt, password := range []string{"first:test-password", "second:test-password"} {
		writeRegistryConfig(t, config, password)
		if err := r.EnsureImage(t.Context(), pullTestRef); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		if got, _ := sent.Load().(string); got != password {
			t.Fatalf("attempt %d: Docker did not receive the password now in the config file", attempt)
		}
	}
}

// pull 응답의 끝에 실린 오류는 자격 증명 없는 실패가 되고, 에이전트 로그에는 비밀값 없는 진단이 남는다.
func TestEnsureImageStreamErrorHidesCredentials(t *testing.T) {
	const password = "first:test-password"
	config := filepath.Join(t.TempDir(), "config.json")
	auth := writeRegistryConfig(t, config, password)
	var header atomic.Value
	cli := pullAPI(t, func(w http.ResponseWriter, req *http.Request) {
		sent := req.Header.Get(registry.AuthHeader)
		header.Store(sent)
		fmt.Fprintln(w, `{"status":"pull started"}`)
		fmt.Fprintf(w, `{"errorDetail":{"message":%q}}`, "unauthorized: "+pullTestUser+" "+password+" "+auth+" "+sent+" https://hidden:credential@registry.example/path?sig=private Bearer secret-token")
	})
	var logs strings.Builder
	r := Runtime{cli: cli, RegistryConfig: config, log: slog.New(slog.NewTextHandler(&logs, nil))}

	err := r.EnsureImage(t.Context(), pullTestRef)
	if err == nil || err.Error() != "wait for Docker pull: registry authentication or access denied" {
		t.Errorf("EnsureImage() = %v, want the credential-free authentication failure", err)
	}
	for _, diagnostic := range []string{"unauthorized:", "registry.example/path"} {
		if !strings.Contains(logs.String(), diagnostic) {
			t.Errorf("agent log is missing the diagnostic %q", diagnostic)
		}
	}
	sent, _ := header.Load().(string)
	if sent == "" {
		t.Fatal("Docker did not receive an authentication header")
	}
	for kind, secret := range map[string]string{
		"user name": pullTestUser, "password": password, "config auth": auth, "authentication header": sent,
		"URL user": "hidden", "URL password": "credential", "URL query": "private", "bearer token": "secret-token",
	} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("agent log shows the %s", kind)
		}
	}
}

func TestPullFailureLogHidesRegistryTokens(t *testing.T) {
	const identity, bearer = "identity-token-value", "registry-token-value"
	header, err := authconfig.Encode(registry.AuthConfig{IdentityToken: identity, RegistryToken: bearer, ServerAddress: "registry.example:5000"})
	if err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	r := Runtime{log: slog.New(slog.NewTextHandler(&logs, nil))}
	err = r.pullFailure(t.Context(), "pull image", errors.New("unauthorized: "+identity+" "+bearer), header)
	if !strings.Contains(logs.String(), "unauthorized:") {
		t.Fatal("missing Docker diagnostic")
	}
	if strings.Contains(logs.String(), identity) || strings.Contains(logs.String(), bearer) {
		t.Fatal("registry token in agent log")
	}
	if err == nil || strings.Contains(err.Error(), identity) || strings.Contains(err.Error(), bearer) {
		t.Error("pull failure did not become a token-free error")
	}
}

func TestEnsureImageReportsWhyPullWasAnonymous(t *testing.T) {
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /images/" + pullTestRef + "/json":
			http.Error(w, `{"message":"image not found"}`, http.StatusNotFound)
		case "POST /images/create":
			if req.Header.Get(registry.AuthHeader) != "" {
				t.Error("unexpected registry credentials")
			}
			http.Error(w, `{"message":"authentication required"}`, http.StatusUnauthorized)
		default:
			t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	dir := t.TempDir()
	otherHost := filepath.Join(dir, "config.json")
	if err := os.WriteFile(otherHost, []byte(`{"auths":{"registry.example":{"auth":"dXNlcjpwYXNz"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for path, reason := range map[string]string{
		"":                           "LIFTOFF_REGISTRY_CONFIG is unset",
		filepath.Join(dir, "absent"): "registry config file is missing",
		otherHost:                    "registry host is missing from config auths",
	} {
		r := Runtime{cli: cli, RegistryConfig: path}
		err := r.EnsureImage(t.Context(), pullTestRef)
		if err == nil || !strings.Contains(err.Error(), reason) || !strings.Contains(err.Error(), "authentication") {
			t.Errorf("pull with %s: %v", reason, err)
		}
	}
}

// pullError는 Docker가 pull 응답에 original 오류를 실었을 때 EnsureImage가 돌려주는 오류다.
func pullError(t *testing.T, original string) error {
	t.Helper()
	config := filepath.Join(t.TempDir(), "config.json")
	writeRegistryConfig(t, config, "password")
	cli := pullAPI(t, func(w http.ResponseWriter, req *http.Request) {
		fmt.Fprintf(w, `{"errorDetail":{"message":%q}}`, original)
	})
	r := Runtime{cli: cli, RegistryConfig: config, log: slog.New(slog.DiscardHandler)}
	err := r.EnsureImage(t.Context(), pullTestRef)
	if err == nil {
		t.Fatalf("EnsureImage() succeeded, want a failure for %q", original)
	}
	return err
}

func TestImagePullErrorNamesTheCauseWithoutTheOriginal(t *testing.T) {
	for original, want := range map[string]string{
		"write /var/lib/docker/tmp/secret: no space left on device":                                                   "no space left on device",
		"dial tcp: lookup secret.example on 10.0.0.2:53: no such host":                                                "registry host name could not be resolved",
		"dial tcp 10.0.0.1:443: i/o timeout secret":                                                                   "connection timed out",
		"Get https://secret.example/v2/: net/http: TLS handshake timeout":                                             "connection timed out",
		"toomanyrequests: You have reached your unauthenticated pull rate limit. secret":                              "registry rate limit exceeded",
		"unexpected status from secret.example: 429 Too Many Requests":                                                "registry rate limit exceeded",
		"tls: failed to verify certificate: x509: certificate is valid for secret":                                    "TLS or certificate error",
		"http: server gave HTTP response to HTTPS client secret":                                                      "TLS or certificate error",
		"manifest for registry.example/secret/7-timeout-tls-x509@sha256:a not found":                                  "image not found",
		"read tcp 10.0.0.2:5000->10.0.0.1:443: read: connection reset by peer secret":                                 "connection was interrupted",
		"write tcp 10.0.0.2:5000->10.0.0.1:443: write: broken pipe":                                                   "connection was interrupted",
		"failed to copy: httpReadSeeker: failed open: unexpected EOF":                                                 "connection was interrupted",
		`Get "https://secret.example/v2/": EOF`:                                                                       "connection was interrupted",
		"received unexpected HTTP status: 503 Service Unavailable":                                                    "registry server error (HTTP 503)",
		"unexpected status from HEAD request to https://secret.example:5000/v2/a/manifests/sha256:a: 502 Bad Gateway": "registry server error (HTTP 502)",
		"unexpected status from GET request to https://secret.example/v2/: 522 <none>":                                "registry server error (HTTP 522)",
		"unexpected status from HEAD request to https://secret.example/v2/a/manifests/sha256:a: 403 Forbidden":        "registry denied access (HTTP 403)",
		"error parsing HTTP 403 response body: invalid character secret":                                              "registry denied access (HTTP 403)",
		"denied: Your authorization token has expired. secret":                                                        "registry authentication or access denied",
		"unauthorized: authentication required secret":                                                                "registry authentication or access denied",
		// 이미지 이름에 든 글자로 분류하지 않는다.
		"failed to resolve registry.example/secret/7-eof@sha256:a":                                 "Docker returned an error",
		"failed to resolve registry.example/eof/503@sha256:a":                                      "Docker returned an error",
		"failed to resolve registry.example/secret/7-unauthorized@sha256:a":                        "Docker returned an error",
		"failed to resolve registry.example/secret/7-toomanyrequests@sha256:a":                     "Docker returned an error",
		`Head "https://registry.example:5030/v2/secret/7-broken-pipe/manifests/sha256:a": strange`: "Docker returned an error",
		"manifest for registry.example/secret/403-forbidden@sha256:a not found":                    "image not found",
		"open /var/lib/docker/secret: permission denied":                                           "Docker returned an error",
		"something else with secret":                                                               "Docker returned an error",
	} {
		if got := pullError(t, original).Error(); got != "wait for Docker pull: "+want {
			t.Errorf("pull error for %q = %q, want %q", original, got, want)
		}
	}
}

func TestImageMissingRequiresRegistryEvidence(t *testing.T) {
	for _, tc := range []struct {
		message string
		missing bool
	}{{"upstream host not found", false}, {"manifest unknown", true}} {
		if err := pullError(t, tc.message); errors.Is(err, agent.ErrImageMissing) != tc.missing {
			t.Errorf("%s: %v", tc.message, err)
		}
	}
}
