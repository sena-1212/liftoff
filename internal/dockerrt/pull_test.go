package dockerrt

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/registry"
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
				fmt.Fprintf(w, `{"errorDetail":{"message":%q}}`, "unauthorized: "+user+" "+passwords[attempt]+" "+raw+" "+header)
			}
		default:
			t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	r := Runtime{cli: cli, RegistryConfig: config}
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
			if err == nil || err.Error() != "wait for Docker pull: registry authentication or access denied" {
				t.Error("pull stream error did not become the expected credential-free failure")
			}
		} else if err != nil {
			t.Fatal(err)
		}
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
		"write /var/lib/docker/tmp/secret: no space left on device":                      "no space left on device",
		"dial tcp: lookup secret.example on 10.0.0.2:53: no such host":                   "registry host name could not be resolved",
		"dial tcp 10.0.0.1:443: i/o timeout secret":                                      "connection timed out",
		"Get https://secret.example/v2/: net/http: TLS handshake timeout":                "connection timed out",
		"toomanyrequests: You have reached your unauthenticated pull rate limit. secret": "registry rate limit exceeded",
		"unexpected status from secret.example: 429 Too Many Requests":                   "registry rate limit exceeded",
		"tls: failed to verify certificate: x509: certificate is valid for secret":       "TLS or certificate error",
		"http: server gave HTTP response to HTTPS client secret":                         "TLS or certificate error",
		"manifest for registry.example/secret/7-timeout-tls-x509@sha256:a not found":     "image not found",
		"something else with secret":                                                     "Docker returned an error",
	} {
		if got := imagePullError("pull", errors.New(original)).Error(); got != "pull: "+want {
			t.Errorf("imagePullError(%q) = %q, want %q", original, got, want)
		}
	}
}
