package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAppAuth(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app := App{Login: Login{ClientID: "sample"}, PrivateKey: key}
	now := time.Unix(1780000000, 0)
	jwt, err := app.jwt(now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatal("expected three JWT segments")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Iat, Exp int64
		Iss      string
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Iat != now.Add(-time.Minute).Unix() || claims.Exp != now.Add(9*time.Minute).Unix() || claims.Iss != app.ClientID {
		t.Fatalf("unexpected app JWT claims: %+v", claims)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sig) != nil {
		t.Fatal("invalid signature")
	}
	for _, tc := range []struct {
		status        int
		body          string
		lost, limited bool
	}{
		{404, "", true, false}, {200, `{"id":1,"suspended_at":"today"}`, true, false}, {429, "", false, true}, {500, "", false, false}, {401, "", false, false}, {422, "", false, false}, {403, "", false, false}, {0, "", false, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/o/r/installation" {
				auth := r.Header.Get("Authorization")
				if r.Method != http.MethodGet || !strings.HasPrefix(auth, "Bearer ") || strings.Count(auth, ".") != 2 {
					t.Error("expected repository installation lookup with App JWT")
				}
			}
			if tc.status == 0 {
				<-r.Context().Done()
				return
			}
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
			if tc.status != 200 {
				fmt.Fprint(w, "SECRET", r.Header.Get("Authorization"))
			}
		}))
		app.APIURL = srv.URL
		timeout := time.Second
		if tc.status == 0 {
			timeout = 100 * time.Millisecond
		}
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		_, err := app.InstallationID(ctx, "o/r")
		var limit *RateLimitError
		if err == nil || errors.Is(err, ErrNotFound) != tc.lost || errors.As(err, &limit) != tc.limited || errors.Is(err, ErrUnauthorized) || strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("%d: %v", tc.status, err)
		}
		if tc.status == 422 || tc.status == 403 {
			_, _, err = app.RepositoryByID(ctx, 1, 2)
			if err == nil || errors.Is(err, ErrNotFound) || strings.Contains(err.Error(), "SECRET") {
				t.Fatal(err)
			}
		}
		cancel()
		srv.Close()
	}
}

// 설치 토큰을 받아 저장소의 현재 이름을 읽는다. 토큰 발급이 403이면 설치 상태를 확인해 중지와 삭제를 구분한다.
func TestRepositoryByID(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		tokenStatus  int
		installation string // 설치 조회의 응답 본문. 비어 있으면 404다.
		want         error
	}{
		{"installed", 201, "", nil},
		{"suspended", 403, `{"id":7,"suspended_at":"2026-01-01T00:00:00Z"}`, ErrSuspended},
		{"uninstalled", 403, "", ErrInstallationNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				auth := r.Header.Get("Authorization")
				switch r.Method + " " + r.URL.Path {
				case "POST /app/installations/7/access_tokens":
					w.WriteHeader(tc.tokenStatus)
					fmt.Fprint(w, `{"token":"installation-token"}`)
				case "GET /app/installations/7":
					if tc.installation == "" {
						w.WriteHeader(404)
						return
					}
					fmt.Fprint(w, tc.installation)
				case "GET /repositories/42":
					if auth != "Bearer installation-token" {
						t.Errorf("repository read used %q, want the installation token", auth)
					}
					fmt.Fprint(w, `{"id":42,"name":"blog","full_name":"octo/blog","private":true,"default_branch":"main"}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(500)
				}
			}))
			defer srv.Close()
			app := App{Login: Login{ClientID: "sample", APIURL: srv.URL}, PrivateKey: key}
			repo, token, err := app.RepositoryByID(t.Context(), 7, 42)
			if tc.want != nil {
				if !errors.Is(err, tc.want) || token != "" {
					t.Fatalf("RepositoryByID = %+v, %q, %v; want %v", repo, token, err, tc.want)
				}
				return
			}
			want := Repository{ID: 42, Name: "blog", FullName: "octo/blog", Private: true, DefaultBranch: "main"}
			if err != nil || repo != want || token != "installation-token" {
				t.Fatalf("RepositoryByID = %+v, %q, %v; want %+v with the installation token", repo, token, err, want)
			}
		})
	}
}

// 7단위 기준 14: 소스 토큰은 저장소 하나와 내용 읽기로 제한해 요청한다. 설치에서 빠진 저장소(422)는 찾을 수 없음으로 돌려준다.
func TestSourceToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for status, want := range map[int]error{201: nil, 422: ErrNotFound, 404: ErrInstallationNotFound, 500: nil} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			wantBody := map[string]any{"repository_ids": []any{42.0}, "permissions": map[string]any{"contents": "read", "metadata": "read"}}
			if r.Method+" "+r.URL.Path != "POST /app/installations/7/access_tokens" || r.Header.Get("Content-Type") != "application/json" || !reflect.DeepEqual(body, wantBody) {
				t.Errorf("%s %s %v, want a token limited to repository 42", r.Method, r.URL.Path, body)
			}
			w.WriteHeader(status)
			fmt.Fprint(w, `{"token":"source-token"}`)
		}))
		app := App{Login: Login{ClientID: "sample", APIURL: srv.URL}, PrivateKey: key}
		token, err := app.SourceToken(t.Context(), 7, 42)
		srv.Close()
		if status == 201 {
			if token != "source-token" || err != nil {
				t.Errorf("SourceToken = %q, %v", token, err)
			}
			continue
		}
		if token != "" || err == nil || (want != nil && !errors.Is(err, want)) || (want == nil && errors.Is(err, ErrNotFound)) || strings.Contains(err.Error(), "source-token") {
			t.Errorf("status %d: SourceToken = %q, %v; want %v", status, token, err, want)
		}
	}
}
