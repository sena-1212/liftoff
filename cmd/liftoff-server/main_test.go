package main

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/queue"
)

// 시험에서 쓰는 식별 가능한 토큰 값. 오류에 이 값이 들어 있으면 안 된다.
const secretToken = "operator-token-7f3a9c"

// unreachableDB는 연결하면 실패하는 주소다. 설정 검사가 DB 연결 전에 끝나면 이 주소의 오류가 나오지 않는다.
const unreachableDB = "postgres://liftoff:liftoff@127.0.0.1:1/liftoff?sslmode=disable&connect_timeout=1"

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// 요구 1·6: 운영 토큰이 없거나, 비었거나, 앞뒤에 공백·개행이 있으면 DB에 연결하기 전에 그 이름의 오류로
// 시작하지 않고, 오류에 토큰 값이 없다.
func TestRunRejectsBadOperatorToken(t *testing.T) {
	for _, c := range []struct {
		name  string
		value *string
		want  string
	}{
		{"missing", nil, "LIFTOFF_OPERATOR_TOKEN is required"},
		{"empty", ptr(""), "LIFTOFF_OPERATOR_TOKEN is required"},
		{"trailing newline", ptr(secretToken + "\n"), "LIFTOFF_OPERATOR_TOKEN must not have leading or trailing whitespace"},
		{"leading space", ptr(" " + secretToken), "LIFTOFF_OPERATOR_TOKEN must not have leading or trailing whitespace"},
		{"middle CR", ptr("abc\rdef"), "LIFTOFF_OPERATOR_TOKEN must not contain control characters"},
		{"middle LF", ptr("abc\ndef"), "LIFTOFF_OPERATOR_TOKEN must not contain control characters"},
		{"middle tab", ptr("abc\tdef"), "LIFTOFF_OPERATOR_TOKEN must not contain control characters"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("LIFTOFF_DATABASE_URL", unreachableDB)
			t.Setenv("LIFTOFF_WEBHOOK_SECRET", "webhook-secret")
			// 127.0.0.1:0이면 설정 검사를 지나쳐 서버가 떠도 포트가 겹치지 않는다(그 전에 DB 연결에서 실패한다).
			t.Setenv("LIFTOFF_LISTEN_ADDR", "127.0.0.1:0")
			// t.Setenv가 시험 뒤에 원래 값을 되돌린다. 값이 없는 경우는 그 뒤에 변수를 지운다.
			t.Setenv("LIFTOFF_OPERATOR_TOKEN", "")
			if c.value == nil {
				os.Unsetenv("LIFTOFF_OPERATOR_TOKEN")
			} else {
				t.Setenv("LIFTOFF_OPERATOR_TOKEN", *c.value)
			}
			err := run(discardLogger())
			if err == nil || !strings.HasPrefix(err.Error(), "LIFTOFF_OPERATOR_TOKEN ") {
				t.Fatalf("run() = %v, want an LIFTOFF_OPERATOR_TOKEN error like %q", err, c.want)
			}
			if strings.Contains(err.Error(), secretToken) {
				t.Fatalf("the error contains the token: %v", err)
			}
		})
	}
}

// 교체 기간에 쓰는 저장소별 웹훅의 이전 비밀값에 앞뒤 공백이나 제어 문자가 있으면 시작하지 않는다.
// GitHub App 웹훅의 이전 비밀값과 받아들이는 경우는 login_test.go에 있다.
func TestRunRejectsBadPreviousWebhookSecret(t *testing.T) {
	const key = "LIFTOFF_WEBHOOK_SECRET_PREVIOUS"
	for _, c := range []struct{ name, value, want string }{
		{"trailing newline", "old-secret\n", key + " must not have leading or trailing whitespace"},
		{"leading space", " old-secret", key + " must not have leading or trailing whitespace"},
		{"middle tab", "old\tsecret", key + " must not contain control characters"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("LIFTOFF_DATABASE_URL", unreachableDB)
			t.Setenv("LIFTOFF_WEBHOOK_SECRET", "webhook-secret")
			t.Setenv("LIFTOFF_LISTEN_ADDR", "127.0.0.1:0")
			t.Setenv("LIFTOFF_OPERATOR_TOKEN", secretToken)
			t.Setenv(key, c.value)
			err := run(discardLogger())
			if err == nil || !strings.HasPrefix(err.Error(), key+" ") {
				t.Fatalf("run() = %v, want an %s error like %q", err, key, c.want)
			}
		})
	}
}

// 요구 6: 운영 토큰을 설정한 채 다른 필수 설정이 없어 시작에 실패해도, 오류에 토큰 값이 없다.
func TestRunFailureDoesNotShowOperatorToken(t *testing.T) {
	t.Setenv("LIFTOFF_DATABASE_URL", "")
	t.Setenv("LIFTOFF_WEBHOOK_SECRET", "webhook-secret")
	t.Setenv("LIFTOFF_OPERATOR_TOKEN", secretToken)
	err := run(discardLogger())
	if err == nil || !strings.Contains(err.Error(), "LIFTOFF_DATABASE_URL") {
		t.Fatalf("run() = %v, want the missing database URL error", err)
	}
	if strings.Contains(err.Error(), secretToken) {
		t.Fatalf("the error contains the token: %v", err)
	}
}

// 요구 6: 실제 클라이언트 IP 헤더 이름으로 쓸 수 없는 값이면 DB에 연결하기 전에 그 변수 이름의 오류로 시작하지 않는다.
func TestRunRejectsBadClientIPHeader(t *testing.T) {
	for _, bad := range []string{"CF Connecting IP", " CF-Connecting-IP", "CF-Connecting-IP ", "CF-Connecting-IP\n", "CF\tIP", "CF:IP", "CF,IP", "CF(IP)", "CF/IP", "CF\x7fIP", "\u00c9IP"} {
		t.Run(strconv.Quote(bad), func(t *testing.T) {
			t.Setenv("LIFTOFF_DATABASE_URL", unreachableDB)
			t.Setenv("LIFTOFF_WEBHOOK_SECRET", "webhook-secret")
			t.Setenv("LIFTOFF_OPERATOR_TOKEN", secretToken)
			t.Setenv("LIFTOFF_LISTEN_ADDR", "127.0.0.1:0")
			t.Setenv("LIFTOFF_CLIENT_IP_HEADER", bad)
			if err := run(discardLogger()); err == nil || !strings.HasPrefix(err.Error(), "LIFTOFF_CLIENT_IP_HEADER ") {
				t.Fatalf("run() = %v, want an LIFTOFF_CLIENT_IP_HEADER error", err)
			}
		})
	}
}

// 요구 7·10: 동시 작업 상한과 이미지 보관, 시간 설정이 잘못됐으면 DB에 연결하기 전에(스키마를 바꾸지 않고) 그 변수 이름의 오류로 시작하지 않는다.
func TestRunRejectsBadLimits(t *testing.T) {
	for _, c := range []struct{ key, value, want string }{
		{"LIFTOFF_MAX_DEPLOYMENTS", "0", "LIFTOFF_MAX_DEPLOYMENTS must be an integer of at least 1"},
		{"LIFTOFF_MAX_DEPLOYMENTS", "many", "LIFTOFF_MAX_DEPLOYMENTS must be an integer of at least 1"},
		{"LIFTOFF_MAX_MAINTENANCE", "-1", "LIFTOFF_MAX_MAINTENANCE must be an integer of at least 1"},
		{"LIFTOFF_MAX_MAINTENANCE", "1.5", "LIFTOFF_MAX_MAINTENANCE must be an integer of at least 1"},
		{"LIFTOFF_IMAGE_RETAIN", "-1", "LIFTOFF_IMAGE_RETAIN must be an integer of at least 0"},
		{"LIFTOFF_IMAGE_PRUNE_INTERVAL", "1h30", "LIFTOFF_IMAGE_PRUNE_INTERVAL must be a duration of at least 1s"},
		{"LIFTOFF_IMAGE_PRUNE_INTERVAL", "500ms", "LIFTOFF_IMAGE_PRUNE_INTERVAL must be a duration of at least 1s"},
		{"LIFTOFF_SHUTDOWN_DRAIN", "-1s", "LIFTOFF_SHUTDOWN_DRAIN must be a duration of at least 0s"},
		{"LIFTOFF_SHUTDOWN_DRAIN", "soon", "LIFTOFF_SHUTDOWN_DRAIN must be a duration of at least 0s"},
		{"LIFTOFF_LEASE", "500ms", "LIFTOFF_LEASE must be a duration of at least 1s"},
		{"LIFTOFF_COMMAND_SILENCE", "20", "LIFTOFF_COMMAND_SILENCE must be a duration of at least 1s"},
		{"LIFTOFF_PROXY_CHECK_INTERVAL", "0s", "LIFTOFF_PROXY_CHECK_INTERVAL must be a duration of at least 1s"},
		{"LIFTOFF_SHUTDOWN_GRACE", "-2m", "LIFTOFF_SHUTDOWN_GRACE must be a duration of at least 1s"},
	} {
		t.Run(c.key+"="+c.value, func(t *testing.T) {
			t.Setenv("LIFTOFF_DATABASE_URL", unreachableDB)
			t.Setenv("LIFTOFF_WEBHOOK_SECRET", "webhook-secret")
			t.Setenv("LIFTOFF_OPERATOR_TOKEN", secretToken)
			t.Setenv("LIFTOFF_LISTEN_ADDR", "127.0.0.1:0")
			t.Setenv(c.key, c.value)
			if err := run(discardLogger()); err == nil || !strings.HasPrefix(err.Error(), c.key+" ") {
				t.Fatalf("run() = %v, want an %s error like %q", err, c.key, c.want)
			}
		})
	}
}

// 요구 7·10: 설정하지 않으면 기본값(배포 16, 유지보수 16, 보관 5, 정리 주기 1시간)이고, 설정하면 그 값이다. 보관은 0도 된다.
func TestReadLimits(t *testing.T) {
	for _, key := range []string{"LIFTOFF_MAX_DEPLOYMENTS", "LIFTOFF_MAX_MAINTENANCE", "LIFTOFF_IMAGE_RETAIN", "LIFTOFF_IMAGE_PRUNE_INTERVAL"} {
		t.Setenv(key, "")
	}
	got, err := readLimits()
	if want := (limits{16, 16, 5, time.Hour}); err != nil || got != want {
		t.Fatalf("readLimits() = %+v, %v; want %+v", got, err, want)
	}
	t.Setenv("LIFTOFF_MAX_DEPLOYMENTS", "1")
	t.Setenv("LIFTOFF_MAX_MAINTENANCE", "3")
	t.Setenv("LIFTOFF_IMAGE_RETAIN", "0")
	t.Setenv("LIFTOFF_IMAGE_PRUNE_INTERVAL", "10m")
	got, err = readLimits()
	if want := (limits{1, 3, 0, 10 * time.Minute}); err != nil || got != want {
		t.Fatalf("readLimits() = %+v, %v; want %+v", got, err, want)
	}
}

// 요구 7·10: 서버가 돌리는 Runner는 설정한 동시 작업 상한과 이미지 보관 개수를 쓴다.
func TestNewRunnerUsesConfiguredLimits(t *testing.T) {
	// 기본값(16, 16, 5)과도 0과도 다른 값이라 대입이 빠지면 드러난다.
	q := &queue.Queue{}
	r := newRunner(q, nil, discardLogger(), "", limits{maxDeployments: 1, maxMaintenance: 3, imageRetain: 2, pruneInterval: time.Hour},
		timings{checkInterval: 7 * time.Second, grace: 9 * time.Second})
	if r.MaxDeployments != 1 || r.MaxMaintenance != 3 || r.ImageRetain != 2 {
		t.Fatalf("runner limits = deployments %d, maintenance %d, retain %d; want 1, 3, 2", r.MaxDeployments, r.MaxMaintenance, r.ImageRetain)
	}
	if r.CheckInterval != 7*time.Second || q.CheckInterval != r.CheckInterval || r.Grace != 9*time.Second {
		t.Fatalf("check interval = %s in the runner and %s in the queue, grace = %s; want 7s, 7s, 9s", r.CheckInterval, q.CheckInterval, r.Grace)
	}
}

func TestClientIPHeader(t *testing.T) {
	for _, ok := range []string{"", "CF-Connecting-IP", "X-Real-IP", "True-Client-IP", "x_y.z!#$%&'*+^`|~9"} {
		if got, err := clientIPHeader(func(string) string { return ok }); err != nil || got != ok {
			t.Errorf("clientIPHeader(%q) = %q, %v, want the value as given", ok, got, err)
		}
	}
}

func TestAppDomain(t *testing.T) {
	longLabel := strings.Repeat("a", 63)
	longDomain := strings.Repeat(longLabel+".", 3) + strings.Repeat("a", 28)
	for _, ok := range []string{"", "app-1.mainship.site", "localhost", longDomain} {
		t.Setenv("LIFTOFF_APP_DOMAIN", ok)
		if got, err := appDomain(os.Getenv); err != nil || got != ok {
			t.Errorf("appDomain(%q) = %q, %v, want the value as given", ok, got, err)
		}
	}
}

// 잘못된 앱 도메인은 DB에 연결하기 전에 값이 담긴 오류로 시작을 막는다.
func TestRunRejectsBadAppDomain(t *testing.T) {
	longLabel := strings.Repeat("a", 63)
	for _, bad := range []string{
		"Mainship.site", "mainship.site.", strings.Repeat("a", 64),
		strings.Repeat(longLabel+".", 3) + strings.Repeat("a", 29),
		"mainship..site", "-mainship.site", "mainship-.site", "main_ship.site",
		"127.0.0.1", "::1", "mainship.123",
	} {
		t.Run(bad, func(t *testing.T) {
			t.Setenv("LIFTOFF_DATABASE_URL", unreachableDB)
			t.Setenv("LIFTOFF_WEBHOOK_SECRET", "webhook-secret")
			t.Setenv("LIFTOFF_OPERATOR_TOKEN", secretToken)
			t.Setenv("LIFTOFF_CLIENT_IP_HEADER", "")
			t.Setenv("LIFTOFF_APP_DOMAIN", bad)
			if err := run(discardLogger()); err == nil || !strings.Contains(err.Error(), "LIFTOFF_APP_DOMAIN "+strconv.Quote(bad)) {
				t.Fatalf("run() = %v, want an LIFTOFF_APP_DOMAIN error with %q", err, bad)
			}
		})
	}
}

func TestOperatorToken(t *testing.T) {
	env := map[string]string{"LIFTOFF_OPERATOR_TOKEN": secretToken}
	got, err := operatorToken(func(key string) string { return env[key] })
	if err != nil || got != secretToken {
		t.Fatalf("operatorToken() = %q, %v, want the token as given", got, err)
	}
	for _, bad := range []string{"\t" + secretToken, secretToken + " ", secretToken + "\r\n", " ", secretToken[:4] + "\r" + secretToken[4:], secretToken[:4] + "\n" + secretToken[4:],
		secretToken[:4] + "\t" + secretToken[4:], secretToken[:4] + "\x00" + secretToken[4:], secretToken[:4] + "\x7f" + secretToken[4:]} {
		env["LIFTOFF_OPERATOR_TOKEN"] = bad
		if got, err := operatorToken(func(key string) string { return env[key] }); err == nil || got != "" {
			t.Errorf("operatorToken(%q) = %q, %v, want an error and no value", bad, got, err)
		} else if strings.Contains(err.Error(), secretToken) {
			t.Errorf("operatorToken(%q) error contains the token: %v", bad, err)
		}
	}
}

// 요구 11: 서버 구성의 읽기 상한은 헤더 10초, 헤더와 본문을 합쳐 20초다.
func TestHTTPServerReadTimeouts(t *testing.T) {
	srv := newHTTPServer("127.0.0.1:0", http.NotFoundHandler(), nil)
	if srv.WriteTimeout <= srv.ReadTimeout {
		t.Fatalf("write timeout %v leaves no room after reading the request", srv.WriteTimeout)
	}
	if srv.ReadHeaderTimeout != 10*time.Second || srv.ReadTimeout != 20*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, ReadTimeout = %v, want 10s and 20s", srv.ReadHeaderTimeout, srv.ReadTimeout)
	}
}

func ptr(s string) *string { return &s }

const testHelperRepository = "123456789012.dkr.ecr.ap-southeast-2.amazonaws.com/liftoff-buildlog"

// setTestHelper는 AWS 빌드에 필요한 처리기 이미지 설정을 넣는다.
func setTestHelper(t *testing.T) {
	t.Helper()
	t.Setenv("LIFTOFF_AWS_BUILD_LOG_HELPER_REPOSITORY", testHelperRepository)
	t.Setenv("LIFTOFF_BUILD_LOG_HELPER_DIGEST", "sha256:"+strings.Repeat("a", 64))
}

func TestAWSBuilderConfiguration(t *testing.T) {
	const registry = "123456789012.dkr.ecr.ap-southeast-2.amazonaws.com/liftoff-apps"
	for _, tc := range []struct {
		name, setting, region, project, registry, timeout, wantErr string
		// helper와 digest가 nil이면 바른 값이다.
		helper, digest *string
	}{
		{name: "default", timeout: "ignored", helper: ptr(""), digest: ptr("")},
		{name: "missing helper repository", setting: "aws", region: "ap-southeast-2", project: "liftoff", registry: registry, timeout: "30m", helper: ptr(""), wantErr: "LIFTOFF_AWS_BUILD_LOG_HELPER_REPOSITORY"},
		{name: "helper repository with a tag", setting: "aws", region: "ap-southeast-2", project: "liftoff", registry: registry, timeout: "30m", helper: ptr(testHelperRepository + ":latest"), wantErr: "LIFTOFF_AWS_BUILD_LOG_HELPER_REPOSITORY"},
		{name: "missing helper digest", setting: "aws", region: "ap-southeast-2", project: "liftoff", registry: registry, timeout: "30m", digest: ptr(""), wantErr: "LIFTOFF_BUILD_LOG_HELPER_DIGEST"},
		{name: "bad helper digest", setting: "aws", region: "ap-southeast-2", project: "liftoff", registry: registry, timeout: "30m", digest: ptr("sha256:abc"), wantErr: "LIFTOFF_BUILD_LOG_HELPER_DIGEST"},
		{name: "unknown", setting: "other", wantErr: "LIFTOFF_BUILDER"},
		{name: "missing region", setting: "aws", wantErr: "AWS_REGION"},
		{name: "missing project", setting: "aws", region: "ap-southeast-2", wantErr: "LIFTOFF_AWS_BUILD_PROJECT"},
		{name: "missing registry", setting: "aws", region: "ap-southeast-2", project: "liftoff", wantErr: "LIFTOFF_AWS_APP_REGISTRY"},
		{name: "bad timeout", setting: "aws", region: "ap-southeast-2", project: "liftoff", registry: registry, timeout: "36h", wantErr: "LIFTOFF_BUILD_TIMEOUT"},
		{name: "valid without token yet", setting: "aws", region: "ap-southeast-2", project: "liftoff", registry: registry, timeout: "30m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestHelper(t)
			if tc.helper != nil {
				t.Setenv("LIFTOFF_AWS_BUILD_LOG_HELPER_REPOSITORY", *tc.helper)
			}
			if tc.digest != nil {
				t.Setenv("LIFTOFF_BUILD_LOG_HELPER_DIGEST", *tc.digest)
			}
			t.Setenv("LIFTOFF_BUILDER", tc.setting)
			t.Setenv("AWS_REGION", tc.region)
			t.Setenv("LIFTOFF_AWS_BUILD_PROJECT", tc.project)
			t.Setenv("LIFTOFF_AWS_APP_REGISTRY", tc.registry)
			t.Setenv("LIFTOFF_BUILD_TIMEOUT", tc.timeout)
			t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::123456789012:role/test")
			dir := t.TempDir()
			t.Setenv("AWS_CONFIG_FILE", dir+"/aws-config")
			t.Setenv("AWS_SHARED_CREDENTIALS_FILE", dir+"/aws-credentials")
			t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", dir+"/not-written-yet")
			builder, err := awsBuilder(t.Context(), discardLogger())
			if tc.wantErr != "" {
				if builder != nil || err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("builder present = %t, error = %v; want %s", builder != nil, err, tc.wantErr)
				}
				return
			}
			if err != nil || (builder != nil) != (tc.setting == "aws") {
				t.Fatalf("builder present = %t, error = %v", builder != nil, err)
			}
		})
	}
}

// 7단위 기준 20: 공개 주소 없이 CodeBuild를 쓰면 비공개 저장소를 받지 못한다고 시작할 때 알린다.
func TestAWSBuilderWarnsWithoutPublicURL(t *testing.T) {
	setTestHelper(t)
	t.Setenv("LIFTOFF_BUILDER", "aws")
	t.Setenv("AWS_REGION", "ap-southeast-2")
	t.Setenv("LIFTOFF_AWS_BUILD_PROJECT", "liftoff")
	t.Setenv("LIFTOFF_AWS_APP_REGISTRY", "123456789012.dkr.ecr.ap-southeast-2.amazonaws.com/liftoff-apps")
	dir := t.TempDir()
	t.Setenv("AWS_CONFIG_FILE", dir+"/aws-config")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", dir+"/aws-credentials")
	for publicURL, want := range map[string]bool{"": true, "https://liftoff.example.com": false} {
		t.Setenv("LIFTOFF_PUBLIC_URL", publicURL)
		var out strings.Builder
		if _, err := awsBuilder(t.Context(), slog.New(slog.NewTextHandler(&out, nil))); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), "cannot fetch private repositories"); got != want {
			t.Errorf("LIFTOFF_PUBLIC_URL %q: warned = %t, want %t\n%s", publicURL, got, want, out.String())
		}
	}
}

// 포트 0이면 OS가 고른 포트로 받고, 주소 파일에 실제로 받는 주소를 쓴다. 파일을 지정하지 않으면 아무것도 쓰지 않는다.
func TestListenWritesActualAddress(t *testing.T) {
	file := filepath.Join(t.TempDir(), "addr")
	ln, err := listen("127.0.0.1:0", file)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != ln.Addr().String() || strings.HasSuffix(got, ":0") {
		t.Fatalf("address file = %q, listener = %s", got, ln.Addr())
	}
	conn, err := net.Dial("tcp", string(data))
	if err != nil {
		t.Fatalf("dial the written address: %v", err)
	}
	conn.Close()

	other, err := listen("127.0.0.1:0", "")
	if err != nil {
		t.Fatal(err)
	}
	other.Close()
	if entries, _ := os.ReadDir(filepath.Dir(file)); len(entries) != 1 {
		t.Fatalf("files next to the address file: %v", entries)
	}
}

// 주소를 이미 다른 쪽이 쓰고 있으면 오류이고 주소 파일을 만들지 않는다.
func TestListenFailsWithoutWritingAddress(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	file := filepath.Join(t.TempDir(), "addr")
	if ln, err := listen(busy.Addr().String(), file); err == nil {
		ln.Close()
		t.Fatal("listen on a busy address succeeded")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("address file exists after a failed listen: %v", err)
	}
}
