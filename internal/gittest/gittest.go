// Package gittest는 시험에서 GitHub처럼 HTTP로 저장소를 주는 Git 서버를 띄운다.
package gittest

import (
	"net/http"
	"net/http/cgi" // #nosec G504 -- Go 1.6.3에서 고친 문제이고, 시험에서만 쓴다.
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// Server는 Root 아래의 저장소를 git http-backend로 준다. 주소의 경로가 Root 안의 폴더다.
type Server struct {
	root    string
	backend string

	mu       sync.Mutex
	password string // 비어 있으면 공개 저장소다
	used     []string
}

// New는 root 아래의 저장소를 주는 서버를 만든다. password가 있으면 x-access-token과 그 값으로 인증해야 읽을 수 있다.
func New(t testing.TB, root, password string) *Server {
	t.Helper()
	path, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	return &Server{root: root, backend: strings.TrimSpace(string(path)) + "/git-http-backend", password: password}
}

// SetPassword는 받을 값을 바꾼다. 빈 값이면 공개 저장소가 된다.
func (s *Server) SetPassword(password string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.password = password
}

// Used는 지금까지 받은 인증 값(암호)이다. 인증이 없는 요청은 빈 값이다.
func (s *Server) Used() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.used...)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	user, password, _ := r.BasicAuth()
	s.mu.Lock()
	want := s.password
	s.used = append(s.used, password)
	s.mu.Unlock()
	if want != "" && (user != "x-access-token" || password != want) {
		// GitHub는 볼 수 없는 저장소에 인증을 요구하고, 틀리면 없다고 한다.
		if password != "" {
			http.Error(w, "Repository not found.", http.StatusNotFound)
			return
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	(&cgi.Handler{Path: s.backend, Env: []string{
		"GIT_PROJECT_ROOT=" + s.root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		// GitHub처럼 브랜치에서 닿지 않는 커밋도 SHA로 준다.
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=uploadpack.allowAnySHA1InWant", "GIT_CONFIG_VALUE_0=true",
	}}).ServeHTTP(w, r)
}
