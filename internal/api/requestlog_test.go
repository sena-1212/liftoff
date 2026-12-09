package api

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sena-1212/liftoff/internal/logging"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// logged는 요청 하나를 logRequests로 감싼 handler에 보내고, 남은 로그 줄들과 응답을 돌려준다.
func logged(t *testing.T, req *http.Request, handler func(s *Server) http.HandlerFunc) ([]map[string]any, *httptest.ResponseRecorder) {
	t.Helper()
	var buf bytes.Buffer
	log, err := logging.New(&buf, "debug", "json")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{log: log}
	resp := httptest.NewRecorder()
	s.logRequests(handler(s)).ServeHTTP(resp, req)

	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("log line is not JSON: %v\n%s", err, raw)
		}
		lines = append(lines, line)
	}
	return lines, resp
}

func respond(status int) func(*Server) http.HandlerFunc {
	return func(*Server) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }
	}
}

func TestRequestLogLine(t *testing.T) {
	req := httptest.NewRequest("POST", "/apps/blog/rollbacks?token=in-query", strings.NewReader(`{"password":"in-body"}`))
	req.Header.Set("Authorization", "Bearer in-header")
	lines, resp := logged(t, req, func(s *Server) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			s.log.InfoContext(r.Context(), "rollback accepted", "app", "blog")
			writeJSON(w, http.StatusAccepted, map[string]int{"id": 3})
		}
	})
	if len(lines) != 2 {
		t.Fatalf("%d log lines, want the handler's line and the request line: %v", len(lines), lines)
	}
	line := lines[1]
	request, _ := line["request"].(map[string]any)
	if line["msg"] != "request handled" || line["level"] != "INFO" ||
		request["method"] != "POST" || request["path"] != "/apps/blog/rollbacks" ||
		request["status"] != float64(http.StatusAccepted) || request["client_ip"] != "192.0.2.1" {
		t.Errorf("request line = %v", line)
	}
	if _, ok := request["duration"].(float64); !ok {
		t.Errorf("request line has no duration: %v", request)
	}
	// 요청을 처리하며 남긴 로그와 요청 로그가 같은 요청 ID로 묶이고, 응답 헤더로도 돌려준다.
	id, _ := line["request_id"].(string)
	if id == "" || lines[0]["request_id"] != id || resp.Header().Get("X-Request-Id") != id {
		t.Errorf("request ids: handler line %v, request line %q, response header %q",
			lines[0]["request_id"], id, resp.Header().Get("X-Request-Id"))
	}
	// 쿼리, 헤더, 본문은 남기지 않는다.
	raw, _ := json.Marshal(lines)
	for _, secret := range []string{"in-query", "in-header", "in-body"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("log contains %q: %s", secret, raw)
		}
	}
}

func TestRequestLogLevel(t *testing.T) {
	for _, c := range []struct {
		path   string
		status int
		want   string
	}{
		{"/apps/blog", http.StatusOK, "INFO"},
		{"/apps/missing", http.StatusNotFound, "INFO"},
		{"/apps/blog", http.StatusInternalServerError, "ERROR"},
		// 쉬지 않고 되풀이되는 요청은 실패하지 않았을 때만 Debug다.
		{"/healthz", http.StatusOK, "DEBUG"},
		{"/agent/v1/poll", http.StatusOK, "DEBUG"},
		{"/agent/v1/poll", http.StatusUnauthorized, "INFO"},
		{"/healthz", http.StatusServiceUnavailable, "ERROR"},
	} {
		lines, _ := logged(t, httptest.NewRequest("GET", c.path, nil), respond(c.status))
		request, _ := lines[0]["request"].(map[string]any)
		if lines[0]["level"] != c.want || request["status"] != float64(c.status) {
			t.Errorf("%s with status %d: logged %v, want level %s", c.path, c.status, lines[0], c.want)
		}
	}
	// 상태를 쓰지 않고 본문만 쓰면 200이다.
	lines, _ := logged(t, httptest.NewRequest("GET", "/apps/blog", nil), func(*Server) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }
	})
	if request, _ := lines[0]["request"].(map[string]any); request["status"] != float64(http.StatusOK) {
		t.Errorf("status of a response without WriteHeader = %v, want 200", request["status"])
	}
}

// 1xx 뒤에 보낸 상태가 그 요청의 결과다. httptest.ResponseRecorder는 1xx를 최종 상태로 기억하므로 실제 서버로 본다.
func TestRequestLogUsesFinalStatusAfterInformational(t *testing.T) {
	var buf bytes.Buffer
	log, err := logging.New(&buf, "debug", "json")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{log: log}
	srv := httptest.NewServer(s.logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusInternalServerError)
	})))
	resp, err := http.Get(srv.URL + "/apps/blog")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	srv.Close() // 핸들러가 끝나 로그를 남길 때까지 기다린다

	var line map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &line); err != nil {
		t.Fatalf("want one JSON log line: %v\n%s", err, buf.String())
	}
	request, _ := line["request"].(map[string]any)
	if resp.StatusCode != http.StatusInternalServerError || line["level"] != "ERROR" ||
		request["status"] != float64(http.StatusInternalServerError) {
		t.Errorf("response %d, logged %v, want 500 logged as an error", resp.StatusCode, line)
	}
}

// 핸들러가 panic해도 요청 로그가 요청 ID와 함께 남고, panic은 net/http까지 그대로 올라간다.
func TestRequestLogOnPanic(t *testing.T) {
	var buf bytes.Buffer
	log, err := logging.New(&buf, "debug", "json")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{log: log}
	handler := s.logRequests(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	resp := httptest.NewRecorder()
	func() {
		defer func() {
			if got := recover(); got != http.ErrAbortHandler {
				t.Errorf("recovered %v, want http.ErrAbortHandler", got)
			}
		}()
		handler.ServeHTTP(resp, httptest.NewRequest("GET", "/apps/blog", nil))
	}()

	var line map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &line); err != nil {
		t.Fatalf("want one JSON log line: %v\n%s", err, buf.String())
	}
	request, _ := line["request"].(map[string]any)
	stack, _ := line["stack"].(string)
	if line["level"] != "ERROR" || line["msg"] != "request panicked" || line["panic"] != "boom" ||
		request["path"] != "/apps/blog" || !strings.Contains(stack, "TestRequestLogOnPanic") {
		t.Errorf("panic line = %v", line)
	}
	if id, _ := line["request_id"].(string); id == "" || resp.Header().Get("X-Request-Id") != id {
		t.Errorf("request_id %q, response header %q", id, resp.Header().Get("X-Request-Id"))
	}
	if _, ok := request["status"]; ok {
		t.Errorf("a status was logged though no response was written: %v", request)
	}
}

// lockedBuffer는 서버 고루틴이 쓰고 시험이 읽는 버퍼다.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// panic으로 끝난 요청은 요청 로그에 한 번만 스택이 남고, net/http의 ErrorLog에는 남지 않아야 한다.
func TestRequestLogPanicOnRealServer(t *testing.T) {
	for _, c := range []struct {
		name      string
		value     any
		wantStack bool
	}{
		{"panic", "boom", true},
		{"abort", http.ErrAbortHandler, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var requestLog, serverLog lockedBuffer
			logger, err := logging.New(&requestLog, "debug", "json")
			if err != nil {
				t.Fatal(err)
			}
			s := &Server{log: logger}
			srv := httptest.NewUnstartedServer(s.logRequests(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				panic(c.value)
			})))
			srv.Config.ErrorLog = log.New(&serverLog, "", 0)
			srv.Start()
			defer srv.Close()

			req, _ := http.NewRequest("GET", srv.URL+"/apps/blog", nil)
			req.Header.Set("X-Request-Id", "req-1")
			resp, err := srv.Client().Do(req)
			if err == nil {
				resp.Body.Close()
				t.Fatalf("got response %s, want a connection error", resp.Status)
			}
			srv.Close() // 핸들러 고루틴이 끝난 뒤에 로그를 읽는다

			if got := serverLog.String(); got != "" {
				t.Errorf("server ErrorLog should be empty, got:\n%s", got)
			}
			var panicked int
			for _, raw := range strings.Split(strings.TrimSpace(requestLog.String()), "\n") {
				var line map[string]any
				if err := json.Unmarshal([]byte(raw), &line); err != nil {
					t.Fatalf("log line is not JSON: %v\n%s", err, raw)
				}
				if line["msg"] != "request panicked" {
					continue
				}
				panicked++
				stack, _ := line["stack"].(string)
				if line["level"] != "ERROR" || line["request_id"] != "req-1" || line["panic"] != "boom" || !strings.Contains(stack, "goroutine") {
					t.Errorf("panic line = %v", line)
				}
			}
			if want := map[bool]int{true: 1, false: 0}[c.wantStack]; panicked != want {
				t.Errorf("%d \"request panicked\" lines, want %d\n%s", panicked, want, requestLog.String())
			}
		})
	}
}

// 요구 6: ClientIPHeader를 설정했고 그 헤더가 zone 없는 IP 하나일 때만 client_ip가 그 값이다. 아니면 연결한 쪽의 IP다.
func TestRequestLogClientIP(t *testing.T) {
	const header = "CF-Connecting-IP"
	const peer = "192.0.2.1" // httptest.NewRequest의 RemoteAddr
	for _, c := range []struct {
		name   string
		config string   // ClientIPHeader
		values []string // 요청이 보내는 헤더 값. 비어 있으면 헤더를 보내지 않는다.
		want   string
	}{
		{"not configured", "", []string{"203.0.113.7"}, peer},
		{"no header", header, nil, peer},
		{"empty", header, []string{""}, peer},
		{"not an IP", header, []string{"not-an-ip"}, peer},
		{"zone", header, []string{"fe80::1%eth0"}, peer},
		{"repeated", header, []string{"203.0.113.7", "203.0.113.8"}, peer},
		{"list", header, []string{"203.0.113.7, 203.0.113.8"}, peer},
		{"IPv4", header, []string{"203.0.113.7"}, "203.0.113.7"},
		{"IPv6", header, []string{"2001:db8::1"}, "2001:db8::1"},
		{"configured name in another case", "cf-connecting-ip", []string{"203.0.113.7"}, "203.0.113.7"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger, err := logging.New(&buf, "debug", "json")
			if err != nil {
				t.Fatal(err)
			}
			s := &Server{log: logger, ClientIPHeader: c.config}
			req := httptest.NewRequest("GET", "/apps/blog", nil)
			for _, v := range c.values {
				req.Header.Add(header, v)
			}
			s.logRequests(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), req)

			var line map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &line); err != nil {
				t.Fatalf("want one JSON log line: %v\n%s", err, buf.String())
			}
			request, _ := line["request"].(map[string]any)
			if request["client_ip"] != c.want {
				t.Errorf("client_ip = %v, want %s", request["client_ip"], c.want)
			}
			// 쓸 수 없는 헤더 값은 로그에 남지 않는다.
			for _, v := range c.values {
				if v != "" && v != c.want && strings.Contains(buf.String(), v) {
					t.Errorf("the log contains the header value %q:\n%s", v, buf.String())
				}
			}
		})
	}
}

// 설정한 이름의 헤더만 읽는다. 다른 프록시 헤더에 다른 IP가 있어도 따르지 않는다.
func TestRequestLogClientIPUsesConfiguredHeader(t *testing.T) {
	for _, c := range []struct {
		name    string
		headers map[string]string
		want    string
	}{
		{"configured header", map[string]string{"X-Real-IP": "198.51.100.4", "CF-Connecting-IP": "203.0.113.7"}, "198.51.100.4"},
		{"only another header", map[string]string{"CF-Connecting-IP": "203.0.113.7"}, "192.0.2.1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger, err := logging.New(&buf, "debug", "json")
			if err != nil {
				t.Fatal(err)
			}
			s := &Server{log: logger, ClientIPHeader: "X-Real-IP"}
			req := httptest.NewRequest("GET", "/apps/blog", nil)
			for k, v := range c.headers {
				req.Header.Set(k, v)
			}
			s.logRequests(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), req)

			var line map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &line); err != nil {
				t.Fatalf("want one JSON log line: %v\n%s", err, buf.String())
			}
			request, _ := line["request"].(map[string]any)
			if request["client_ip"] != c.want {
				t.Errorf("client_ip = %v, want %s", request["client_ip"], c.want)
			}
		})
	}
}

func TestRequestIDFromHeader(t *testing.T) {
	for _, c := range []struct {
		header string
		kept   bool
	}{
		{"deploy-7f3a.01_x", true},
		{"", false},
		{"has space", false},
		{"line\tbreak", false},
		{strings.Repeat("a", 65), false},
	} {
		req := httptest.NewRequest("GET", "/apps/blog", nil)
		if c.header != "" {
			req.Header.Set("X-Request-Id", c.header)
		}
		lines, resp := logged(t, req, respond(http.StatusOK))
		got, _ := lines[0]["request_id"].(string)
		if got == "" || resp.Header().Get("X-Request-Id") != got {
			t.Errorf("header %q: request_id %q, response header %q", c.header, got, resp.Header().Get("X-Request-Id"))
		}
		if kept := got == c.header; kept != c.kept {
			t.Errorf("header %q: request_id %q, kept = %t, want %t", c.header, got, kept, c.kept)
		}
	}
}

// 요구 6: 운영자 토큰은 성공한 요청과 인증에 실패한 요청의 로그 어디에도 남지 않는다. 인증에 실패한 요청은
// 응답의 X-Request-Id로 상태 401의 요청 로그를 찾을 수 있다.
func TestRequestLogOmitsOperatorToken(t *testing.T) {
	const token = "operator-token-in-log-test"
	st, _ := storetest.New(t)
	var buf lockedBuffer
	logger, err := logging.New(&buf, "debug", "json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(st, []byte("webhook-secret"), token, logger).Handler())
	defer srv.Close()

	send := func(method, path, body, auth string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if resp := send("POST", "/apps", `{"name":"blog","repo_url":"https://example.com/r","branch":"main"}`, "Bearer "+token); resp.StatusCode != http.StatusCreated {
		t.Fatalf("create app: status %d", resp.StatusCode)
	}
	if resp := send("GET", "/apps/blog", "", "Bearer "+token); resp.StatusCode != http.StatusOK {
		t.Fatalf("get app: status %d", resp.StatusCode)
	}
	// 틀린 토큰에 맞는 토큰을 이어 붙인 값도 남지 않아야 한다.
	failed := send("GET", "/apps/blog", "", "Bearer wrong-"+token)
	if failed.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token: status %d", failed.StatusCode)
	}
	srv.Close() // 핸들러가 끝나 로그를 남길 때까지 기다린다

	id := failed.Header.Get(requestIDHeader)
	var found bool
	for _, raw := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("log line is not JSON: %v\n%s", err, raw)
		}
		request, _ := line["request"].(map[string]any)
		if line["request_id"] == id && line["msg"] == "request handled" && request["status"] == float64(http.StatusUnauthorized) {
			found = true
		}
	}
	if id == "" || !found {
		t.Errorf("no request log with status 401 for request ID %q:\n%s", id, buf.String())
	}
	if strings.Contains(buf.String(), token) {
		t.Errorf("the log contains the operator token:\n%s", buf.String())
	}
}
