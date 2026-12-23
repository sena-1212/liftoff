//go:build e2e

package e2e

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/gittest"
)

// sourceHost는 https://github.com/o/r로 시험 저장소를 주는 서버다. 비공개일 때는 credential로 인증해야 받을 수 있다.
type sourceHost struct {
	t                  *testing.T
	credential         string
	git                *gittest.Server
	private, ownerLost atomic.Bool
}

func newSourceHost(t *testing.T, repo *gitRepo) *sourceHost {
	t.Helper()
	// 새 형식의 설치 토큰처럼 길고 점과 -가 있다.
	random := make([]byte, 180)
	rand.Read(random)
	credential := "ghs_" + base64.RawURLEncoding.EncodeToString(random[:90]) + "." + base64.RawURLEncoding.EncodeToString(random[90:]) + "-e2e"
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "o"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo.dir, filepath.Join(root, "o", "r")); err != nil {
		t.Fatal(err)
	}
	return &sourceHost{t: t, credential: credential, git: gittest.New(t, root, "")}
}

func (h *sourceHost) setPrivate(private bool) {
	h.private.Store(private)
	if private {
		h.git.SetPassword(h.credential)
	} else {
		h.git.SetPassword("")
	}
}

// forms는 자격 증명이 남을 수 있는 모양이다.
func (h *sourceHost) forms() []string {
	return []string{h.credential, base64.StdEncoding.EncodeToString([]byte(deploy.SourceUser + ":" + h.credential))}
}

// searchArgs의 값은 base32다. Dockerfile과 빌드 로그에 그대로 남으므로, 아래에서 찾는 모양(원문, basic, bytea의 16진수)과 달라야 한다.
func (h *sourceHost) searchArgs() []string {
	args := []string{"search", "/src/.git/HEAD"}
	for _, form := range h.forms() {
		args = append(args, base32.StdEncoding.EncodeToString([]byte(form)))
	}
	return args
}

// makePrivate은 저장소를 비공개로 바꾸고, .git까지 이미지에 넣은 뒤 RUN에서 자격 증명을 찾는 앱을 커밋한다. 에이전트의 git은
// https://github.com 주소를 그대로 쓰고, 프록시를 거쳐 이 서버에 닿는다.
func (h *sourceHost) makePrivate(repo *gitRepo) string {
	h.t.Helper()
	h.setPrivate(true)
	dockerfile, err := os.ReadFile(filepath.Join(repo.dir, "Dockerfile"))
	if err != nil {
		h.t.Fatal(err)
	}
	repo.write("Dockerfile", string(dockerfile)+"\nCOPY . /src\nRUN [\"/sampleapp\", \""+strings.Join(h.searchArgs(), "\", \"")+"\"]\n")

	cert, ca := githubCertificate(h.t)
	site := httptest.NewUnstartedServer(h.git)
	site.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	site.StartTLS()
	h.t.Cleanup(site.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "github.com:443" {
			h.t.Errorf("git asked the proxy for %s %s", r.Method, r.Host)
			http.Error(w, "only github.com", http.StatusForbidden)
			return
		}
		upstream, err := net.Dial("tcp", site.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		w.WriteHeader(http.StatusOK)
		client, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			h.t.Error(err)
			return
		}
		defer client.Close()
		go func() {
			_, _ = io.Copy(upstream, buffered)
			_ = upstream.(*net.TCPConn).CloseWrite()
		}()
		_, _ = io.Copy(client, upstream)
	}))
	h.t.Cleanup(proxy.Close)
	caFile := filepath.Join(h.t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, ca, 0o600); err != nil {
		h.t.Fatal(err)
	}
	for name, value := range map[string]string{"GIT_CONFIG_COUNT": "2",
		"GIT_CONFIG_KEY_0": "http.proxy", "GIT_CONFIG_VALUE_0": proxy.URL,
		"GIT_CONFIG_KEY_1": "http.sslCAInfo", "GIT_CONFIG_VALUE_1": caFile} {
		h.t.Setenv(name, value)
	}
	return repo.commit("private")
}

// githubCertificate는 github.com 이름의 자체 서명 인증서다.
func githubCertificate(t *testing.T) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "github.com"}, DNSNames: []string{"github.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// wantNoCredential은 자격 증명으로 받은 뒤에 DB의 모든 표, 에이전트 로그, 서비스 중인 이미지와 text에 자격 증명이 없는지 본다.
func (h *sourceHost) wantNoCredential(s *system, app, text string) {
	h.t.Helper()
	if used := h.git.Used(); !slices.Contains(used, h.credential) {
		h.t.Fatal("the repository was never read with the credential")
	}
	agentLog, err := os.ReadFile(s.agent.log)
	if err != nil {
		h.t.Fatal(err)
	}
	places := map[string]string{"server log or API response": text, "agent log": string(agentLog)}

	running := containers(h.t, app)
	if len(running) == 0 {
		h.t.Fatal("no app container")
	}
	for _, name := range running {
		image := docker(h.t, "inspect", "--format", "{{.Image}}", name)
		places["image history"] += docker(h.t, "history", "--no-trunc", image)
		places["image and container settings"] += docker(h.t, "inspect", image, name)
		docker(h.t, append([]string{"run", "--rm", "--network", "none", "--entrypoint", "/sampleapp", image}, h.searchArgs()...)...)
	}
	for place, content := range places {
		for _, form := range h.forms() {
			if strings.Contains(content, form) {
				h.t.Errorf("the credential is in the %s", place)
			}
		}
	}

	ctx, db := testContext(h.t), s.st.Pool()
	rows, err := db.Query(ctx, `SELECT quote_ident(table_schema) || '.' || quote_ident(table_name) FROM information_schema.tables
		WHERE table_type = 'BASE TABLE' AND table_schema NOT IN ('pg_catalog', 'information_schema')`)
	if err != nil {
		h.t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.ContainsFunc(tables, func(name string) bool { return strings.HasSuffix(name, ".deployments") }) {
		h.t.Fatalf("tables = %q, %v", tables, err)
	}
	for _, table := range tables {
		for _, form := range h.forms() {
			// bytea는 글자로 바꾸면 16진수다.
			var n int
			if err := db.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s AS row WHERE strpos(row::text, $1) > 0 OR strpos(row::text, $2) > 0`, table),
				form, hex.EncodeToString([]byte(form))).Scan(&n); err != nil {
				h.t.Fatalf("%s: %v", table, err)
			}
			if n != 0 {
				h.t.Errorf("the credential is in %d rows of %s", n, table)
			}
		}
	}
}
