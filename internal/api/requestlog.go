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

// requestIDHeader는 요청 ID를 받고 돌려주는 헤더다.
const requestIDHeader = "X-Request-Id"

// logRequests는 요청 하나가 끝날 때마다 로그 한 줄을 남긴다. 요청 ID를 ctx에 넣어, 그 요청을 처리하며 남긴
// 다른 로그와 같은 request_id로 묶이게 하고, 응답 헤더로도 돌려준다.
//
// 서버 오류(5xx)는 Error로, 나머지는 Info로 남긴다. 쉬지 않고 되풀이되는 요청(헬스체크, 에이전트의 poll)은
// 실패하지 않았으면 Debug로 남긴다. 헤더와 본문은 남기지 않는다.
//
// 핸들러가 panic하면 그 값과 스택을 같은 request_id로 남긴 뒤 http.ErrAbortHandler로 다시 던진다. 연결은
// net/http가 끊고, 이 값이면 스택을 서버의 ErrorLog에 또 남기지 않아 같은 스택이 두 번 남지 않는다. 핸들러가
// 처음부터 http.ErrAbortHandler로 중단한 것은 의도한 일이므로 오류와 스택 없이 Info로 한 줄만 남기고 그대로 던진다.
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
	return path == "/healthz" || path == "/agent/v1/poll"
}

// statusRecorder는 핸들러가 쓴 응답 상태를 기억한다.
type statusRecorder struct {
	http.ResponseWriter
	status  int
	written bool
}

func (r *statusRecorder) WriteHeader(status int) {
	// 1xx는 최종 응답이 아니다(101은 예외). 그 뒤에 쓰는 상태가 이 요청의 결과다.
	if !r.written && (status >= http.StatusOK || status == http.StatusSwitchingProtocols) {
		r.status, r.written = status, true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.written = true // 상태를 쓰지 않고 본문을 쓰면 200이다
	return r.ResponseWriter.Write(b)
}

// Unwrap은 http.ResponseController와 limitBody가 안쪽 ResponseWriter를 찾을 때 쓴다.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// limitBody는 요청 본문을 n바이트까지만 읽게 한다. http.MaxBytesReader는 제한을 넘기면 응답 뒤에 연결을 닫게 하는데,
// 그때 net/http의 ResponseWriter를 직접 찾고 Unwrap은 따라가지 않는다. 그래서 미들웨어가 감싼 것을 벗겨서 넘긴다.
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

// requestID는 요청이 가져온 ID를 쓰고, 없거나 쓸 수 없는 값이면 새로 만든다.
func requestID(r *http.Request) string {
	if id := r.Header.Get(requestIDHeader); validRequestID(id) {
		return id
	}
	var b [8]byte
	rand.Read(b[:]) // crypto/rand.Read는 실패하지 않는다
	return hex.EncodeToString(b[:])
}

// validRequestID는 밖에서 받은 값을 로그와 응답 헤더에 그대로 써도 되는지 본다.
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

// clientIP는 요청 로그에 남길 클라이언트 IP다. ClientIPHeader가 설정됐고 그 헤더가 하나뿐이며 값이 zone 없는
// IP 하나이면 그 값이다. 아니면 연결한 쪽의 IP이고, 앞에 프록시가 있으면 그 프록시의 IP다(X-Forwarded-For는
// 믿지 않는다). 헤더 값은 로그에 그대로 남기지 않고 IP로 해석한 값만 남긴다.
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

// writeIfTooLarge는 err가 본문 제한(limitBody)을 넘겨서 난 오류이면 413으로 답하고 true를 돌려준다.
// 본문을 읽는 모든 핸들러가 한도 초과를 같은 응답으로 알리게 하는 한곳이다.
func writeIfTooLarge(w http.ResponseWriter, err error, message string) bool {
	var tooLarge *http.MaxBytesError
	if !errors.As(err, &tooLarge) {
		return false
	}
	writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", message)
	return true
}
