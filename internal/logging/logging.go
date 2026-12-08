// Package logging은 서버와 에이전트가 함께 쓰는 로그 설정이다. 로그는 표준 log/slog로 남긴다.
package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
)

// New는 w에 쓰는 logger를 만든다. level은 slog가 읽는 레벨 이름이다: debug, info, warn, error
// (빈 값이면 info. slog처럼 warn+1 같은 표기도 받는다). format은 json이나 text(빈 값이면 json)다.
//
// 만든 logger는 민감한 키의 값을 가리고(redact), 요청 ID가 든 ctx로 남긴 로그에 request_id를 붙인다.
func New(w io.Writer, level, format string) (*slog.Logger, error) {
	var min slog.Level // 0은 info다
	if level != "" {
		if err := min.UnmarshalText([]byte(level)); err != nil {
			return nil, fmt.Errorf("log level %q: want debug, info, warn or error", level)
		}
	}
	opts := &slog.HandlerOptions{Level: min, ReplaceAttr: redact}
	var handler slog.Handler
	switch strings.ToLower(format) {
	case "", "json":
		handler = slog.NewJSONHandler(w, opts)
	case "text":
		handler = slog.NewTextHandler(w, opts)
	default:
		return nil, fmt.Errorf("log format %q: want json or text", format)
	}
	return slog.New(&contextHandler{handler}), nil
}

// redacted는 가린 값 자리에 남기는 글자다.
const redacted = "***"

// sensitiveWords가 키에 그대로 들어 있으면 그 값을 가린다. 대소문자는 구별하지 않지만, 낱말 사이에 -나 _가
// 낀 키(pass_word, to-ken)는 가리지 않는다.
var sensitiveWords = [...]string{"authorization", "cookie", "password", "secret", "token"}

// redact는 민감할 수 있는 키의 값을 가린다. 토큰이나 시크릿은 처음부터 로그에 넘기지 않는 것이 원칙이고,
// 이것은 실수로 넘겼을 때를 위한 보조 장치다. 메시지나 오류 문자열에 섞인 값은 가리지 못한다.
// 그룹은 이 함수에 오지 않고 그 안의 속성만 오므로, 속성이 든 그룹의 이름도 함께 본다.
func redact(groups []string, a slog.Attr) slog.Attr {
	if sensitiveKey(a.Key) || slices.ContainsFunc(groups, sensitiveKey) {
		a.Value = slog.StringValue(redacted)
	}
	return a
}

func sensitiveKey(key string) bool {
	key = strings.ToLower(key)
	for _, word := range sensitiveWords {
		if strings.Contains(key, word) {
			return true
		}
	}
	return false
}

type requestIDKey struct{}

// WithRequestID는 요청 ID를 넣은 ctx를 돌려준다. 그 ctx로 남긴 로그(InfoContext 등)에는 request_id가 붙는다.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID는 ctx에 든 요청 ID다. 없으면 빈 값이다.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// contextHandler는 ctx에 든 요청 ID를 로그에 붙인다.
type contextHandler struct{ slog.Handler }

func (h *contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if id := RequestID(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs와 WithGroup은 안쪽 handler의 것을 다시 감싼다. 그러지 않으면 With로 만든 logger에서 요청 ID가 빠진다.
func (h *contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &contextHandler{h.Handler.WithAttrs(attrs)}
}

func (h *contextHandler) WithGroup(name string) slog.Handler {
	return &contextHandler{h.Handler.WithGroup(name)}
}
