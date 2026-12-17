package main

import (
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/store/storetest"
)

const testClientSecret = "client-secret-5d1e8b"

var loginEnv = map[string]string{
	"LIFTOFF_WEB_URL":              "https://liftoff.test",
	"LIFTOFF_GITHUB_CLIENT_ID":     "test-client-id",
	"LIFTOFF_GITHUB_CLIENT_SECRET": testClientSecret,
	"LIFTOFF_ADMIN_GITHUB_IDS":     "1001,1002",
}

// 로그인 설정이 빠지거나 형식이 틀리면 DB에 연결하기 전에 그 변수 이름의 오류로 시작하지 않고, 오류에 값이 없다.
func TestRunRejectsBadLoginConfig(t *testing.T) {
	const (
		badURL = "LIFTOFF_WEB_URL must be https://<host>[:port] or http://localhost[:port], in lowercase and without a path or the default port"
		badIDs = "LIFTOFF_ADMIN_GITHUB_IDS must be numeric GitHub user IDs separated by commas"
	)
	type testCase struct{ key, value, want string }
	var cases []testCase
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
			if strings.Contains(err.Error(), testClientSecret) {
				t.Fatalf("the error contains the client secret: %v", err)
			}
		})
	}
}

// 설정이 모두 맞으면 설정 검사를 지나 DB에 연결한다. 위의 시험이 다른 까닭으로 실패한 것이 아님을 보인다.
func TestRunAcceptsLoginConfig(t *testing.T) {
	t.Setenv("LIFTOFF_DATABASE_URL", unreachableDB)
	t.Setenv("LIFTOFF_WEBHOOK_SECRET", "webhook-secret")
	t.Setenv("LIFTOFF_OPERATOR_TOKEN", secretToken)
	for key, value := range loginEnv {
		t.Setenv(key, value)
	}
	if err := run(discardLogger()); err == nil || !strings.Contains(err.Error(), "store: ping") {
		t.Fatalf("run() = %v, want the database connection error", err)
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
		if err != nil || got.webURL != webURL || got.github.ClientID != "test-client-id" || got.github.ClientSecret != testClientSecret ||
			!slices.Equal(got.adminGitHubIDs, []int64{1001, 9223372036854775807}) {
			t.Errorf("readLoginConfig() with %s = %v", webURL, err)
		}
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
