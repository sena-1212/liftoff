package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
	"github.com/sena-1212/liftoff/internal/webhook"
)

// 시험에서 쓰는 식별 가능한 토큰 값. 오류에 이 값이 들어 있으면 안 된다.
const secretToken = "operator-token-7f3a9c"

// unreachableDB는 연결하면 실패하는 주소다. 설정 검사가 DB 연결 전에 끝나면 이 주소의 오류가 나오지 않는다.
const unreachableDB = "postgres://liftoff:liftoff@127.0.0.1:1/liftoff?sslmode=disable&connect_timeout=1"

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// 요구 1·6: 운영자 토큰이 없거나, 비었거나, 앞뒤에 공백·개행이 있으면 DB에 연결하기 전에 그 이름의 오류로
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
			if err == nil || err.Error() != c.want {
				t.Fatalf("run() = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), secretToken) {
				t.Fatalf("the error contains the token: %v", err)
			}
		})
	}
}

// 요구 6: 운영자 토큰을 설정한 채 다른 필수 설정이 없어 시작에 실패해도, 오류에 토큰 값이 없다.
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
			const want = "LIFTOFF_CLIENT_IP_HEADER must be an HTTP header name"
			if err := run(discardLogger()); err == nil || err.Error() != want {
				t.Fatalf("run() = %v, want %q", err, want)
			}
		})
	}
}

// 요구 7·10: 동시 작업 상한과 이미지 보관 설정이 잘못됐으면 DB에 연결하기 전에 그 변수 이름의 오류로 시작하지 않는다.
func TestRunRejectsBadLimits(t *testing.T) {
	for _, c := range []struct{ key, value, want string }{
		{"LIFTOFF_MAX_DEPLOYMENTS", "0", "LIFTOFF_MAX_DEPLOYMENTS must be an integer of at least 1"},
		{"LIFTOFF_MAX_DEPLOYMENTS", "many", "LIFTOFF_MAX_DEPLOYMENTS must be an integer of at least 1"},
		{"LIFTOFF_MAX_MAINTENANCE", "-1", "LIFTOFF_MAX_MAINTENANCE must be an integer of at least 1"},
		{"LIFTOFF_MAX_MAINTENANCE", "1.5", "LIFTOFF_MAX_MAINTENANCE must be an integer of at least 1"},
		{"LIFTOFF_IMAGE_RETAIN", "-1", "LIFTOFF_IMAGE_RETAIN must be an integer of at least 0"},
		{"LIFTOFF_IMAGE_PRUNE_INTERVAL", "1h30", "LIFTOFF_IMAGE_PRUNE_INTERVAL must be a duration of at least 1s"},
		{"LIFTOFF_IMAGE_PRUNE_INTERVAL", "500ms", "LIFTOFF_IMAGE_PRUNE_INTERVAL must be a duration of at least 1s"},
	} {
		t.Run(c.key+"="+c.value, func(t *testing.T) {
			t.Setenv("LIFTOFF_DATABASE_URL", unreachableDB)
			t.Setenv("LIFTOFF_WEBHOOK_SECRET", "webhook-secret")
			t.Setenv("LIFTOFF_OPERATOR_TOKEN", secretToken)
			t.Setenv("LIFTOFF_LISTEN_ADDR", "127.0.0.1:0")
			t.Setenv(c.key, c.value)
			if err := run(discardLogger()); err == nil || err.Error() != c.want {
				t.Fatalf("run() = %v, want %q", err, c.want)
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
	if srv.ReadHeaderTimeout != 10*time.Second || srv.ReadTimeout != 20*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, ReadTimeout = %v, want 10s and 20s", srv.ReadHeaderTimeout, srv.ReadTimeout)
	}
}

// 요구 11: 상한보다 느리게 보낸 웹훅 본문은 상한 근처에서 끊기고 배포 기록이 남지 않는다. 같은 서버가 정상 속도의
// 웹훅은 받아 202로 답하므로, 앞의 결과가 서버가 웹훅을 못 받는 탓이 아님을 보인다.
func TestSlowWebhookBodyIsCutOff(t *testing.T) {
	const (
		secret   = "webhook-secret"
		cloneURL = "https://github.com/acme/blog.git"
		slowSHA  = "1111111111111111111111111111111111111111"
		fastSHA  = "2222222222222222222222222222222222222222"
		limit    = 500 * time.Millisecond
	)
	st, _ := storetest.New(t)
	app, err := st.CreateApp(context.Background(), store.NewApp{
		Name: "blog", RepoURL: cloneURL, RepoKey: webhook.RepoKey(cloneURL), Branch: "main", HealthPath: "/", Port: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := newHTTPServer("", api.New(st, []byte(secret), "operator-token", discardLogger()).Handler(), nil)
	srv.ReadTimeout = limit
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	// 헤더와 본문 앞부분을 바로 보낸 뒤 pause까지 서버의 응답을 기다린다. 서버가 그 안에 연결을 끊거나 답하면 거기서
	// 끝나고, 아니면 나머지 본문을 보내 응답을 받는다. 보낸 때부터 응답이나 끊김까지의 시간도 돌려준다.
	send := func(sha string, pause time.Duration) (status int, elapsed time.Duration, err error) {
		body := fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"deleted":false,"repository":{"clone_url":%q}}`, sha, cloneURL)
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		start := time.Now()
		fmt.Fprintf(conn, "POST /webhooks/github HTTP/1.1\r\nHost: liftoff\r\nContent-Length: %d\r\n%s: push\r\n%s: delivery-%s\r\n%s: %s\r\n\r\n",
			len(body), webhook.HeaderEvent, webhook.HeaderDelivery, sha, webhook.HeaderSignature, webhook.Sign([]byte(secret), []byte(body)))
		half := len(body) / 2
		io.WriteString(conn, body[:half])
		r := bufio.NewReader(conn)
		conn.SetReadDeadline(start.Add(pause))
		resp, err := http.ReadResponse(r, nil)
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			io.WriteString(conn, body[half:])
			conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			resp, err = http.ReadResponse(r, nil)
		}
		elapsed = time.Since(start)
		if err != nil {
			return 0, elapsed, err
		}
		defer resp.Body.Close()
		return resp.StatusCode, elapsed, nil
	}

	// 본문이 절반만 온 채 멈추면 서버는 상한 근처에서 끊는다(상한의 두 배 안).
	status, elapsed, err := send(slowSHA, 2*limit)
	if err == nil && status == http.StatusAccepted {
		t.Fatal("the slow webhook was accepted")
	}
	// 상한에 닿기 전에 다른 이유로 끊기거나 답한 것이면 상한을 시험한 것이 아니다.
	if elapsed < limit*3/4 || elapsed >= 2*limit {
		t.Fatalf("the connection was cut off after %v (status %d, error %v), want between %v and %v", elapsed, status, err, limit*3/4, 2*limit)
	}
	if status, _, err := send(fastSHA, 0); err != nil || status != http.StatusAccepted {
		t.Fatalf("the webhook sent at a normal speed = %d, %v, want 202", status, err)
	}
	deployments, err := st.ListDeployments(context.Background(), app.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(deployments) != 1 || deployments[0].CommitSHA != fastSHA {
		t.Fatalf("deployments = %+v, want only the one for %s", deployments, fastSHA)
	}
}

func ptr(s string) *string { return &s }

func TestAWSBuilderConfiguration(t *testing.T) {
	const registry = "123456789012.dkr.ecr.ap-southeast-2.amazonaws.com/liftoff-apps"
	for _, tc := range []struct {
		name, setting, region, project, registry, timeout, wantErr string
	}{
		{name: "default", timeout: "ignored"},
		{name: "unknown", setting: "other", wantErr: "LIFTOFF_BUILDER"},
		{name: "missing region", setting: "aws", wantErr: "AWS_REGION"},
		{name: "missing project", setting: "aws", region: "ap-southeast-2", wantErr: "LIFTOFF_AWS_BUILD_PROJECT"},
		{name: "missing registry", setting: "aws", region: "ap-southeast-2", project: "liftoff", wantErr: "LIFTOFF_AWS_APP_REGISTRY"},
		{name: "bad timeout", setting: "aws", region: "ap-southeast-2", project: "liftoff", registry: registry, timeout: "36h", wantErr: "LIFTOFF_BUILD_TIMEOUT"},
		{name: "valid without token yet", setting: "aws", region: "ap-southeast-2", project: "liftoff", registry: registry, timeout: "30m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
