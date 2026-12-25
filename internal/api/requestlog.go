package api

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"time"

	"github.com/sena-1212/liftoff/internal/logging"
)

const requestIDHeader = "X-Request-Id"

// logRequests는 요청마다 로그 한 줄을 남기고 요청 ID를 ctx와 응답 헤더에 넣는다. 헤더와 본문은 남기지 않는다.
// panic은 스택을 남기고 http.ErrAbortHandler로 다시 던져, net/http가 같은 스택을 또 남기지 않게 한다.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := requestID(r)
		w.Header().Set(requestIDHeader, id)
		ctx := logging.WithRequestID(r.Context(), id)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		defer func() {
			failure := recover()
			request := []any{slog.String("method", r.Method), slog.String("path", r.URL.Path)}
			if failure == nil || rec.written { // panic으로 끝나 아무것도 보내지 못했으면 상태가 없다
				request = append(request, slog.Int("status", rec.status))
			}
			request = append(request, slog.Duration("duration", time.Since(start)), slog.String("client_ip", s.clientIP(r)))
			if failure == http.ErrAbortHandler {
				s.log.LogAttrs(ctx, slog.LevelInfo, "request aborted", slog.Group("request", request...))
				panic(failure)
			}
			if failure != nil {
				s.log.LogAttrs(ctx, slog.LevelError, "request panicked", slog.Group("request", request...),
					slog.String("panic", fmt.Sprint(failure)), slog.String("stack", string(debug.Stack())))
				panic(http.ErrAbortHandler)
			}
			level := slog.LevelInfo
			switch {
			case r.URL.Path == "/readyz" && rec.status == http.StatusServiceUnavailable: // 정상적인 종료다
				level = slog.LevelDebug
			case rec.status >= http.StatusInternalServerError:
				level = slog.LevelError
			case rec.status < http.StatusBadRequest && routine(r.URL.Path):
				level = slog.LevelDebug
			}
			s.log.LogAttrs(ctx, level, "request handled", slog.Group("request", request...))
		}()
		next.ServeHTTP(rec, r.WithContext(ctx))
	})
}

// routine은 정상일 때 Info로 남기기에는 너무 잦은 경로인지 본다.
func routine(path string) bool {
	return path == "/healthz" || path == "/readyz" || path == "/agent/v1/poll" || path == "/agent/v1/state"
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	written bool
}

func (r *statusRecorder) WriteHeader(status int) {
	// 1xx는 최종 응답이 아니다(101은 예외).
	if !r.written && (status >= http.StatusOK || status == http.StatusSwitchingProtocols) {
		r.status, r.written = status, true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.written = true // 상태를 쓰지 않고 본문을 쓰면 200이다
	return r.ResponseWriter.Write(b)
}

// http.ResponseController와 limitBody가 안쪽 ResponseWriter를 찾을 때 쓴다.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// limitBody는 본문을 n바이트까지만 읽게 한다. http.MaxBytesReader는 Unwrap을 따라가지 않아 감싼 것을 벗겨 넘긴다.
func limitBody(w http.ResponseWriter, r *http.Request, n int64) io.ReadCloser {
	for {
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		w = wrapped.Unwrap()
	}
	return http.MaxBytesReader(w, r.Body, n)
}

// requestID는 요청이 가져온 ID다. 없거나 쓸 수 없으면 새로 만든다.
func requestID(r *http.Request) string {
	if id := r.Header.Get(requestIDHeader); validRequestID(id) {
		return id
	}
	var b [8]byte
	rand.Read(b[:]) // crypto/rand.Read는 실패하지 않는다
	return hex.EncodeToString(b[:])
}

// validRequestID는 밖에서 받은 값을 로그와 헤더에 그대로 써도 되는지 본다.
func validRequestID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

// clientIP는 요청 로그에 남길 IP다. ClientIPHeader의 값이 IP 하나일 때만 쓰고, 아니면 연결한 쪽의 IP다.
// X-Forwarded-For는 믿지 않는다.
func (s *Server) clientIP(r *http.Request) string {
	if s.ClientIPHeader != "" {
		if values := r.Header.Values(s.ClientIPHeader); len(values) == 1 {
			if addr, err := netip.ParseAddr(values[0]); err == nil && addr.Zone() == "" {
				return addr.String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// writeIfTooLarge는 err가 본문 제한을 넘겨서 난 오류이면 413으로 답하고 true를 돌려준다.
func writeIfTooLarge(w http.ResponseWriter, err error, message string) bool {
	var tooLarge *http.MaxBytesError
	if !errors.As(err, &tooLarge) {
		return false
	}
	writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", message)
	return true
}
