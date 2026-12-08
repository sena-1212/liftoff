package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

// line은 buf에 남은 JSON 로그 한 줄을 읽는다.
func line(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("log output is not one JSON object: %v\n%s", err, buf.String())
	}
	buf.Reset()
	return got
}

func TestRedactsSensitiveKeys(t *testing.T) {
	var buf bytes.Buffer
	log, err := New(&buf, "", "")
	if err != nil {
		t.Fatal(err)
	}
	log.Info("agent connected",
		"token", "tok-123", "agent_token", "tok-456", "Authorization", "Bearer tok-789",
		"Set-Cookie", "session=abc", "webhook_secret", "s3cr3t", "password", "hunter2",
		slog.Group("request", "cookie", "session=abc", "path", "/apps"),
		"app", "blog", "error", errors.New("boom"))
	out := buf.String()
	for _, leaked := range []string{"tok-123", "tok-456", "tok-789", "session=abc", "s3cr3t", "hunter2"} {
		if strings.Contains(out, leaked) {
			t.Errorf("log output contains %q:\n%s", leaked, out)
		}
	}
	got := line(t, &buf)
	for _, key := range []string{"token", "agent_token", "Authorization", "Set-Cookie", "webhook_secret", "password"} {
		if got[key] != redacted {
			t.Errorf("%s = %v, want %s", key, got[key], redacted)
		}
	}
	request, _ := got["request"].(map[string]any)
	if request["cookie"] != redacted || request["path"] != "/apps" {
		t.Errorf("request group = %v", request)
	}
	// 다른 값과 기본 항목은 그대로다.
	if got["app"] != "blog" || got["error"] != "boom" || got["msg"] != "agent connected" || got["level"] != "INFO" {
		t.Errorf("other attributes changed: %v", got)
	}
}

func TestRequestIDFollowsContext(t *testing.T) {
	var buf bytes.Buffer
	log, err := New(&buf, "", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithRequestID(context.Background(), "req-1")

	log.InfoContext(ctx, "rollback accepted", "app", "blog")
	if got := line(t, &buf); got["request_id"] != "req-1" || got["app"] != "blog" {
		t.Errorf("log = %v, want request_id req-1", got)
	}
	// With로 만든 logger에서도 붙는다.
	log.With("component", "api").ErrorContext(ctx, "request failed")
	if got := line(t, &buf); got["request_id"] != "req-1" || got["component"] != "api" {
		t.Errorf("log from a derived logger = %v, want request_id req-1", got)
	}
	// 묶음 안에서 남긴 로그에도 붙는다(그 묶음 안에 들어간다).
	log.WithGroup("deploy").InfoContext(ctx, "started", "stage", "build")
	group, _ := line(t, &buf)["deploy"].(map[string]any)
	if group["request_id"] != "req-1" || group["stage"] != "build" {
		t.Errorf("log from a grouped logger = %v, want request_id req-1 in the group", group)
	}
	// 요청 ID가 없는 ctx에서는 붙지 않는다.
	log.InfoContext(context.Background(), "runner started")
	if got := line(t, &buf); got["request_id"] != nil {
		t.Errorf("log = %v, want no request_id", got)
	}
}

func TestNewLevelAndFormat(t *testing.T) {
	var buf bytes.Buffer
	log, err := New(&buf, "warn", "text")
	if err != nil {
		t.Fatal(err)
	}
	log.Info("not shown")
	log.Warn("shown", "app", "blog")
	if out := buf.String(); strings.Contains(out, "not shown") || !strings.Contains(out, "level=WARN") || !strings.Contains(out, "app=blog") {
		t.Errorf("output = %q, want only the warn line in text format", out)
	}
	if _, err := New(&buf, "verbose", ""); err == nil {
		t.Error("an unknown level was accepted")
	}
	if _, err := New(&buf, "", "xml"); err == nil {
		t.Error("an unknown format was accepted")
	}
}

// 이름이 민감한 그룹 안의 값은 그 키 이름이 평범해도 가린다. JSON과 text 출력 모두 같다.
func TestRedactsValuesUnderSensitiveGroups(t *testing.T) {
	for _, format := range []string{"json", "text"} {
		t.Run(format, func(t *testing.T) {
			var buf bytes.Buffer
			log, err := New(&buf, "", format)
			if err != nil {
				t.Fatal(err)
			}
			log.Info("agent connected",
				slog.Group("agent_token", "value", "tok-123", slog.Group("inner", "raw", "tok-456")),
				slog.Group("request", "path", "/apps"))
			out := buf.String()
			for _, leaked := range []string{"tok-123", "tok-456"} {
				if strings.Contains(out, leaked) {
					t.Errorf("log output contains %q:\n%s", leaked, out)
				}
			}
			if !strings.Contains(out, "/apps") {
				t.Errorf("a value under an ordinary group was changed:\n%s", out)
			}
		})
	}
}
