package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store/storetest"
	"github.com/sena-1212/liftoff/internal/webhook"
)

const testClientSecret = "client-secret-5d1e8b"

// testEncryptionKey는 시험용으로 만든 32바이트다.
var testEncryptionKey = base64.StdEncoding.EncodeToString([]byte("test-encryption-key-of-32-bytes!"))

var loginEnv = map[string]string{
	"LIFTOFF_GITHUB_APP_PRIVATE_KEY":    testAppKey(),
	"LIFTOFF_GITHUB_APP_WEBHOOK_SECRET": "sample-webhook-secret",
	"LIFTOFF_WEB_URL":                   "https://liftoff.test",
	"LIFTOFF_GITHUB_CLIENT_ID":          "test-client-id",
	"LIFTOFF_GITHUB_CLIENT_SECRET":      testClientSecret,
	"LIFTOFF_GITHUB_APP_SLUG":           "liftoff-test",
	"LIFTOFF_ENCRYPTION_KEY":            testEncryptionKey,
	"LIFTOFF_ADMIN_GITHUB_IDS":          "1001,1002",
}

// 로그인 설정이 빠지거나 형식이 틀리면 DB에 연결하기 전에 그 변수 이름의 오류로 시작하지 않고, 오류에 값이 없다.
func TestRunRejectsBadLoginConfig(t *testing.T) {
	const (
		badURL  = "LIFTOFF_WEB_URL must be https://<host>[:port] or http://localhost[:port], in lowercase and without a path or the default port"
		badSlug = "LIFTOFF_GITHUB_APP_SLUG must be the name in the GitHub App URL (github.com/apps/<name>)"
		badKey  = "LIFTOFF_ENCRYPTION_KEY must be 32 bytes encoded in base64"
		badIDs  = "LIFTOFF_ADMIN_GITHUB_IDS must be numeric GitHub user IDs separated by commas"
	)
	type testCase struct{ key, value, want string }
	var cases []testCase
	cases = append(cases, testCase{"LIFTOFF_GITHUB_APP_PRIVATE_KEY", "broken", "LIFTOFF_GITHUB_APP_PRIVATE_KEY must be a base64-encoded RSA private key in PEM format"}, testCase{"LIFTOFF_USER_APP_LIMIT", "0", "LIFTOFF_USER_APP_LIMIT must be a positive integer"})
	for key := range loginEnv {
		cases = append(cases, testCase{key, "", key + " is required"})
	}
	for _, bad := range []string{
		"liftoff.test", "//liftoff.test", "ftp://liftoff.test", "http://liftoff.test", "http://127.0.0.1:5173", "http://localhost.liftoff.test",
		"https://", "https://liftoff.test/", "https://liftoff.test/app", "https://liftoff.test?x=1", "https://liftoff.test?", "https://liftoff.test#top", "https://liftoff.test#",
		"https://user:pass@liftoff.test", "https://Liftoff.test", "HTTPS://liftoff.test", "https://*.liftoff.test", "https://liftoff..test",
		"https://liftoff.test:443", "http://localhost:80", "https://liftoff.test:", "https://liftoff.test:0", "https://liftoff.test:65536", "https://liftoff.test:08443",
		" https://liftoff.test", "https://liftoff.test\n", "https://liftoff.test,https://other.test",
	} {
		cases = append(cases, testCase{"LIFTOFF_WEB_URL", bad, badURL})
	}
	for _, key := range []string{"LIFTOFF_GITHUB_CLIENT_ID", "LIFTOFF_GITHUB_CLIENT_SECRET"} {
		cases = append(cases,
			testCase{key, testClientSecret + "\n", key + " must not have leading or trailing whitespace"},
			testCase{key, " " + testClientSecret, key + " must not have leading or trailing whitespace"},
			testCase{key, "x\n" + testClientSecret, key + " must not contain control characters"})
	}
	// 이전 웹훅 비밀값은 비워 둘 수 있지만, 값이 있으면 현재 값과 같은 규칙으로 본다.
	const previous = "LIFTOFF_GITHUB_APP_WEBHOOK_SECRET_PREVIOUS"
	cases = append(cases,
		testCase{previous, "old-secret\n", previous + " must not have leading or trailing whitespace"},
		testCase{previous, " old-secret", previous + " must not have leading or trailing whitespace"},
		testCase{previous, "old\tsecret", previous + " must not contain control characters"})
	for _, bad := range []string{"https://github.com/apps/liftoff-test", "apps/liftoff-test", "Liftoff Test", "liftoff_test", " liftoff-test", "liftoff-test\n", "-"} {
		cases = append(cases, testCase{"LIFTOFF_GITHUB_APP_SLUG", bad, badSlug})
	}
	raw := []byte("test-encryption-key-of-32-bytes!")
	for _, bad := range []string{
		string(raw), hex.EncodeToString(raw), testEncryptionKey[:40], strings.TrimRight(testEncryptionKey, "="), "!" + testEncryptionKey[1:],
		base64.StdEncoding.EncodeToString(raw[:31]), base64.StdEncoding.EncodeToString(raw[:16]), base64.StdEncoding.EncodeToString(append(raw, 'x')),
	} {
		cases = append(cases, testCase{"LIFTOFF_ENCRYPTION_KEY", bad, badKey})
	}
	cases = append(cases,
		testCase{"LIFTOFF_ENCRYPTION_KEY", testEncryptionKey + "\n", "LIFTOFF_ENCRYPTION_KEY must not have leading or trailing whitespace"},
		testCase{"LIFTOFF_ENCRYPTION_KEY", testEncryptionKey[:20] + "\n" + testEncryptionKey[20:], "LIFTOFF_ENCRYPTION_KEY must not contain control characters"})
	for _, bad := range []string{"octo", "1001,octo", "1001,", ",1001", ",", " ", "0", "-1", "+1", "1.5", "1001;1002", "1001 1002", "9223372036854775808"} {
		cases = append(cases, testCase{"LIFTOFF_ADMIN_GITHUB_IDS", bad, badIDs})
	}
	for _, c := range cases {
		t.Run(c.key+"="+c.value, func(t *testing.T) {
			t.Setenv("LIFTOFF_DATABASE_URL", unreachableDB)
			t.Setenv("LIFTOFF_WEBHOOK_SECRET", "webhook-secret")
			t.Setenv("LIFTOFF_OPERATOR_TOKEN", secretToken)
			t.Setenv("LIFTOFF_LISTEN_ADDR", "127.0.0.1:0")
			for key, value := range loginEnv {
				t.Setenv(key, value)
			}
			t.Setenv(c.key, c.value)
			err := run(discardLogger())
			if err == nil || !strings.HasPrefix(err.Error(), c.key+" ") {
				t.Fatalf("run() = %v, want an %s error like %q", err, c.key, c.want)
			}
			if strings.Contains(err.Error(), testClientSecret) || (c.key == "LIFTOFF_ENCRYPTION_KEY" && c.value != "" && strings.Contains(err.Error(), c.value)) {
				t.Fatalf("the error contains a secret: %v", err)
			}
		})
	}
}

// 설정이 모두 맞으면 서버가 떠서 로그인 설정을 쓴다. 위의 시험이 다른 까닭으로 실패한 것이 아님을 보인다.
// 로그인 시작은 설정한 클라이언트 ID와 웹 주소로 GitHub에 보내고, GitHub App 웹훅은 설정한 비밀값으로 서명한 요청을 받는다.
// 이전 웹훅 비밀값 두 개는 비어 있어도, 맞는 값이 있어도 받아들이고, 값이 있으면 그 값으로 서명한 웹훅도 받는다.
func TestRunAcceptsLoginConfig(t *testing.T) {
	const oldApp, oldOperator = "old-app-secret", "old-operator-secret"
	for _, tc := range []struct {
		name, app, operator string
		wantPrevious        int
	}{
		{"without previous secrets", "", "", http.StatusUnauthorized},
		{"with previous secrets", oldApp, oldOperator, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dsn := storetest.New(t)
			addrFile := filepath.Join(t.TempDir(), "addr")
			setServerEnv(t, map[string]string{
				"LIFTOFF_DATABASE_URL": dsn, "LIFTOFF_LISTEN_ADDR_FILE": addrFile,
				"LIFTOFF_WEBHOOK_SECRET_PREVIOUS": tc.operator, "LIFTOFF_GITHUB_APP_WEBHOOK_SECRET_PREVIOUS": tc.app,
			})
			base := "http://" + startServer(t, addrFile)
			client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

			resp, err := client.Get(base + "/api/auth/github/login")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			to, err := url.Parse(resp.Header.Get("Location"))
			if err != nil || resp.StatusCode != http.StatusSeeOther || to.Host != "github.com" {
				t.Fatalf("login start = %d to %q (%v), want a redirect to GitHub", resp.StatusCode, resp.Header.Get("Location"), err)
			}
			if got, want := to.Query().Get("client_id"), loginEnv["LIFTOFF_GITHUB_CLIENT_ID"]; got != want {
				t.Fatalf("login start sends client_id %q to GitHub, want %q", got, want)
			}
			if got, want := to.Query().Get("redirect_uri"), loginEnv["LIFTOFF_WEB_URL"]+"/api/auth/github/callback"; got != want {
				t.Fatalf("login start sends redirect_uri %q to GitHub, want %q", got, want)
			}

			for _, c := range []struct {
				path, signer, secret string
				want                 int
			}{
				{"/webhooks/github-app", "current app", loginEnv["LIFTOFF_GITHUB_APP_WEBHOOK_SECRET"], http.StatusOK},
				{"/webhooks/github-app", "previous app", oldApp, tc.wantPrevious},
				{"/webhooks/github-app", "previous operator", oldOperator, http.StatusUnauthorized},
				{"/webhooks/github", "previous operator", oldOperator, tc.wantPrevious},
				{"/webhooks/github", "previous app", oldApp, http.StatusUnauthorized},
			} {
				t.Run(c.path+" signed by "+c.signer, func(t *testing.T) {
					body := []byte(`{"zen":"ok"}`)
					req, err := http.NewRequest(http.MethodPost, base+c.path, bytes.NewReader(body))
					if err != nil {
						t.Fatal(err)
					}
					req.Header.Set(webhook.HeaderEvent, "ping")
					req.Header.Set(webhook.HeaderSignature, webhook.Sign([]byte(c.secret), body))
					resp, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					resp.Body.Close()
					if resp.StatusCode != c.want {
						t.Fatalf("%s signed with the %s secret = %d, want %d", c.path, c.signer, resp.StatusCode, c.want)
					}
				})
			}
		})
	}
}

// setServerEnv는 run에 필요한 환경 변수를 정한다. 시험을 돌리는 환경의 값이 끼어들지 않게 나머지 설정은 비워 기본값으로 둔다.
func setServerEnv(t *testing.T, values map[string]string) {
	t.Helper()
	env := map[string]string{
		"LIFTOFF_WEBHOOK_SECRET": "webhook-secret", "LIFTOFF_OPERATOR_TOKEN": secretToken, "LIFTOFF_LISTEN_ADDR": "127.0.0.1:0",
		"LIFTOFF_WEBHOOK_SECRET_PREVIOUS": "", "LIFTOFF_GITHUB_APP_WEBHOOK_SECRET_PREVIOUS": "",
		"LIFTOFF_BUILDER": "", "LIFTOFF_CLIENT_IP_HEADER": "", "LIFTOFF_APP_DOMAIN": "", "LIFTOFF_USER_APP_LIMIT": "",
		"LIFTOFF_MAX_DEPLOYMENTS": "", "LIFTOFF_MAX_MAINTENANCE": "", "LIFTOFF_IMAGE_RETAIN": "", "LIFTOFF_IMAGE_PRUNE_INTERVAL": "",
		"LIFTOFF_LEASE": "", "LIFTOFF_COMMAND_SILENCE": "", "LIFTOFF_PROXY_CHECK_INTERVAL": "", "LIFTOFF_SHUTDOWN_GRACE": "",
		"LIFTOFF_SHUTDOWN_DRAIN": "0s", "LIFTOFF_SERVER_ID": "",
	}
	maps.Copy(env, loginEnv)
	maps.Copy(env, values)
	for key, value := range env {
		t.Setenv(key, value)
	}
}

// startServer는 지금 환경 변수로 run을 띄우고 받는 주소를 돌려준다. 시험이 끝나면 run이 받는 종료 신호(SIGTERM)로 멈추고
// 오류 없이 끝났는지 본다. 신호는 run이 주소 파일을 쓴 뒤(신호를 받기 시작한 뒤)에만 보낸다.
func startServer(t *testing.T, addrFile string) string {
	t.Helper()
	errc := make(chan error, 1)
	go func() { errc <- run(discardLogger()) }()
	deadline := time.After(30 * time.Second)
	for {
		if data, err := os.ReadFile(addrFile); err == nil {
			t.Cleanup(func() {
				if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-errc:
					if err != nil {
						t.Fatalf("run() after SIGTERM = %v, want a clean shutdown", err)
					}
				case <-time.After(30 * time.Second):
					t.Fatal("the server did not stop after SIGTERM")
				}
			})
			return string(data)
		}
		select {
		case err := <-errc:
			t.Fatalf("run() = %v before listening, want the server to start", err)
		case <-deadline:
			t.Fatal("the server did not write its address")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestReadLoginConfig(t *testing.T) {
	for _, webURL := range []string{
		"https://liftoff.test", "https://app.liftoff.test:8443", "https://10.0.0.1", "http://localhost", "http://localhost:5173",
	} {
		env := map[string]string{"LIFTOFF_WEB_URL": webURL, "LIFTOFF_ADMIN_GITHUB_IDS": "1001, 9223372036854775807"}
		got, err := readLoginConfig(func(key string) string {
			if v, ok := env[key]; ok {
				return v
			}
			return loginEnv[key]
		})
		if got.previousWebhookSecret != "" {
			t.Errorf("previous webhook secret = %q without the variable, want none", got.previousWebhookSecret)
		}
		if err != nil {
			t.Errorf("readLoginConfig() with %s = %v", webURL, err)
			continue
		}
		// 비밀값은 값을 적지 않고 맞는지만 적는다.
		if got.webURL != webURL || got.github.ClientID != "test-client-id" || got.github.ClientSecret != testClientSecret ||
			got.github.AppSlug != "liftoff-test" || got.secrets == nil ||
			!slices.Equal(got.adminGitHubIDs, []int64{1001, 9223372036854775807}) {
			t.Errorf("readLoginConfig() with %s: web URL %q, client ID %q, client secret matches %t, app slug %q, encryption key usable %t, admin IDs %v",
				webURL, got.webURL, got.github.ClientID, got.github.ClientSecret == testClientSecret, got.github.AppSlug, got.secrets != nil, got.adminGitHubIDs)
		}
	}
}

// 이전 웹훅 비밀값을 넣으면 현재 값과 함께 읽는다.
func TestReadLoginConfigWithPreviousWebhookSecret(t *testing.T) {
	got, err := readLoginConfig(func(key string) string {
		if key == "LIFTOFF_GITHUB_APP_WEBHOOK_SECRET_PREVIOUS" {
			return "old-secret"
		}
		return loginEnv[key]
	})
	if err != nil || got.webhookSecret != "sample-webhook-secret" || got.previousWebhookSecret != "old-secret" {
		t.Fatalf("readLoginConfig() = current %q, previous %q, %v", got.webhookSecret, got.previousWebhookSecret, err)
	}
}

// machine add는 로그인 설정 없이도 토큰을 발급한다.
func TestMachineAddWithoutLoginConfig(t *testing.T) {
	st, dsn := storetest.New(t)
	t.Setenv("LIFTOFF_DATABASE_URL", dsn)
	for key := range loginEnv {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = write
	err = runCommand([]string{"machine", "add", "edge"})
	os.Stdout = stdout
	write.Close()
	out, readErr := io.ReadAll(read)
	if err != nil || readErr != nil {
		t.Fatalf("machine add: %v, %v", err, readErr)
	}
	if id, err := st.MachineByToken(t.Context(), strings.TrimSpace(string(out))); err != nil || id == 0 {
		t.Fatalf("the printed token does not belong to a machine: %d, %v", id, err)
	}
}

func testAppKey() string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func TestUserAppLimit(t *testing.T) {
	for _, v := range []string{"", "7"} {
		cfg, err := readLoginConfig(func(k string) string {
			if k == "LIFTOFF_USER_APP_LIMIT" {
				return v
			}
			return loginEnv[k]
		})
		want := map[string]int{"": 3, "7": 7}[v]
		if err != nil || cfg.limits.AppLimit != want {
			t.Fatalf("LIFTOFF_USER_APP_LIMIT=%q: limit %d, %v; want %d", v, cfg.limits.AppLimit, err, want)
		}
	}
}

func TestUserBuildLimits(t *testing.T) {
	for _, tc := range []struct {
		concurrency, minutes string
		wantC, wantM         int
	}{
		{"", "", 1, 200}, {"2", "41", 2, 41}, {"0", "1", 0, 0}, {"1", "-1", 0, 0}, {"bad", "", 0, 0},
	} {
		cfg, err := readLoginConfig(func(k string) string {
			switch k {
			case "LIFTOFF_USER_BUILD_CONCURRENCY":
				return tc.concurrency
			case "LIFTOFF_USER_BUILD_MINUTES":
				return tc.minutes
			default:
				return loginEnv[k]
			}
		})
		if (err != nil) != (tc.wantC == 0) || cfg.limits.BuildConcurrency != tc.wantC || cfg.limits.MonthlyBuildMinutes != tc.wantM {
			t.Fatalf("limits=%+v err=%v for %+v", cfg.limits, err, tc)
		}
	}
}
