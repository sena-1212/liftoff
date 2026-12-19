package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/store/storetest"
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
			if err == nil || err.Error() != c.want {
				t.Fatalf("run() = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), testClientSecret) || (c.key == "LIFTOFF_ENCRYPTION_KEY" && c.value != "" && strings.Contains(err.Error(), c.value)) {
				t.Fatalf("the error contains a secret: %v", err)
			}
		})
	}
}

// 설정이 모두 맞으면 설정 검사를 지나 DB에 연결한다. 위의 시험이 다른 까닭으로 실패한 것이 아님을 보인다.
// 이전 웹훅 비밀값 두 개는 비어 있어도, 맞는 값이 있어도 받아들인다.
func TestRunAcceptsLoginConfig(t *testing.T) {
	for _, previous := range []string{"", "old-secret"} {
		t.Run("previous="+previous, func(t *testing.T) {
			t.Setenv("LIFTOFF_DATABASE_URL", unreachableDB)
			t.Setenv("LIFTOFF_WEBHOOK_SECRET", "webhook-secret")
			t.Setenv("LIFTOFF_OPERATOR_TOKEN", secretToken)
			for key, value := range loginEnv {
				t.Setenv(key, value)
			}
			t.Setenv("LIFTOFF_WEBHOOK_SECRET_PREVIOUS", previous)
			t.Setenv("LIFTOFF_GITHUB_APP_WEBHOOK_SECRET_PREVIOUS", previous)
			if err := run(discardLogger()); err == nil || !strings.Contains(err.Error(), "store: ping") {
				t.Fatalf("run() = %v, want the database connection error", err)
			}
		})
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
		if err != nil || got.webURL != webURL || got.github.ClientID != "test-client-id" || got.github.ClientSecret != testClientSecret ||
			got.github.AppSlug != "liftoff-test" || got.secrets == nil ||
			!slices.Equal(got.adminGitHubIDs, []int64{1001, 9223372036854775807}) {
			t.Errorf("readLoginConfig() with %s = %v", webURL, err)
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
		if err != nil || v == "" && cfg.userAppLimit != 3 || v == "7" && cfg.userAppLimit != 7 {
			t.Fatal(v, err)
		}
	}
}
