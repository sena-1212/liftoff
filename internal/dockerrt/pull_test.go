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

func TestEnsureImageReloadsAuthAndWaitsForPull(t *testing.T) {
	const user = "test-user"
	passwords := []string{"first:test-password", "second:test-password"}
	var logs strings.Builder
	var pulls atomic.Int32
	config := filepath.Join(t.TempDir(), "config.json")
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /images/" + pullTestRef + "/json":
			http.Error(w, `{"message":"image not found"}`, http.StatusNotFound)
		case "POST /images/create":
			attempt := int(pulls.Add(1)) - 1
			if attempt >= len(passwords) {
				t.Error("unexpected extra pull")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			query := req.URL.Query()
			repo, digest, _ := strings.Cut(pullTestRef, "@")
			if query.Get("fromImage") != repo || query.Get("tag") != digest {
				t.Errorf("unexpected pull query: %v", query)
			}
			header := req.Header.Get(registry.AuthHeader)
			auth, err := authconfig.Decode(header)
			if err != nil || auth.Username != user || auth.Password != passwords[attempt] || auth.ServerAddress != "registry.example:5000" {
				t.Error("Docker pull did not receive the expected registry credentials")
			}
			fmt.Fprintln(w, `{"status":"pull started"}`)
			if attempt == 0 {
				raw := base64.StdEncoding.EncodeToString([]byte(user + ":" + passwords[attempt]))
				fmt.Fprintf(w, `{"errorDetail":{"message":%q}}`, "unauthorized: "+user+" "+passwords[attempt]+" "+raw+" "+header+" https://hidden:credential@registry.example/path?sig=private Bearer secret-token")
			}
		default:
			t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	r := Runtime{cli: cli, RegistryConfig: config, log: slog.New(slog.NewTextHandler(&logs, nil))}
	for attempt, password := range passwords {
		auth := base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
		data := fmt.Sprintf(`{"auths":{"unrelated.example":{"auth":"wrong"},"registry.example:5000":{"auth":%q}}}`, auth)
		if err := os.WriteFile(config+".new", []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(config+".new", config); err != nil {
			t.Fatal(err)
		}
		err := r.EnsureImage(t.Context(), pullTestRef)
		if attempt == 0 {
			if !strings.Contains(logs.String(), "unauthorized:") || !strings.Contains(logs.String(), "registry.example/path") {
				t.Fatal("missing Docker diagnostic")
			}
			for _, secret := range []string{user, password, auth, "hidden", "credential", "private", "secret-token", "eyJ"} {
				if strings.Contains(logs.String(), secret) {
					t.Fatal("credentials in agent log")
				}
			}
			if err == nil || err.Error() != "wait for Docker pull: registry authentication or access denied" {
				t.Error("pull stream error did not become the expected credential-free failure")
			}
		} else if err != nil {
			t.Fatal(err)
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
		if got := imagePullError("pull", errors.New(original)).Error(); got != "pull: "+want {
			t.Errorf("imagePullError(%q) = %q, want %q", original, got, want)
		}
	}
}

func TestImageMissingRequiresRegistryEvidence(t *testing.T) {
	for _, tc := range []struct {
		message string
		missing bool
	}{{"upstream host not found", false}, {"manifest unknown", true}} {
		if err := imagePullError("pull", errors.New(tc.message)); errors.Is(err, agent.ErrImageMissing) != tc.missing {
			t.Errorf("%s: %v", tc.message, err)
		}
	}
}
