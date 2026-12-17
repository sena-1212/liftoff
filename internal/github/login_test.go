package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

const (
	testClientID     = "test-client-id"
	testClientSecret = "test-client-secret"
	testCode         = "test-login-code"
	testToken        = "test-user-token"
	testVerifier     = "test-verifier-0123456789-0123456789-0123456789"
	testRedirect     = "https://liftoff.test/api/auth/github/callback"
)

// GitHub로 보내는 주소에는 돌아올 주소, state, PKCE 값의 해시가 있고 권한 요청과 비밀값은 없다.
func TestAuthCodeURL(t *testing.T) {
	login := Login{ClientID: testClientID, ClientSecret: testClientSecret}
	raw := login.AuthCodeURL(testRedirect, "test-state", testVerifier)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Scheme + "://" + u.Host + u.Path; got != "https://github.com/login/oauth/authorize" {
		t.Errorf("address = %s", got)
	}
	query := u.Query()
	for key, want := range map[string]string{
		"client_id":             testClientID,
		"redirect_uri":          testRedirect,
		"state":                 "test-state",
		"code_challenge":        oauth2.S256ChallengeFromVerifier(testVerifier),
		"code_challenge_method": "S256",
	} {
		if got := query.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if query.Has("scope") || strings.Contains(raw, testClientSecret) || strings.Contains(raw, testVerifier) {
		t.Errorf("the address asks for a scope or shows a secret: %s", raw)
	}
}

// fetch는 token과 user로 답하는 가짜 GitHub에서 사용자를 조회한다.
func fetch(t *testing.T, timeout time.Duration, token, user http.HandlerFunc) (User, error) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/oauth/access_token", token)
	mux.HandleFunc("GET /user", user)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	login := Login{ClientID: testClientID, ClientSecret: testClientSecret, WebURL: srv.URL, APIURL: srv.URL, Timeout: timeout}
	return login.FetchUser(context.Background(), testRedirect, testCode, testVerifier)
}

func reply(status int, contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

const form, jsonType = "application/x-www-form-urlencoded; charset=utf-8", "application/json; charset=utf-8"

var (
	goodToken = reply(200, form, "access_token="+testToken+"&scope=&token_type=bearer")
	goodUser  = reply(200, jsonType, `{"id":101,"login":"octo","avatar_url":"https://avatars.test/octo","name":"Octo"}`)
)

func TestFetchUser(t *testing.T) {
	user, err := fetch(t, 0, func(w http.ResponseWriter, r *http.Request) {
		for key, want := range map[string]string{
			"client_id": testClientID, "client_secret": testClientSecret, "code": testCode,
			"redirect_uri": testRedirect, "code_verifier": testVerifier,
		} {
			if got := r.PostFormValue(key); got != want {
				t.Errorf("token request: %s = %q, want %q", key, got, want)
			}
		}
		goodToken(w, r)
	}, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
			t.Errorf("user request: Authorization = %q", got)
		}
		goodUser(w, r)
	})
	if want := (User{ID: 101, Login: "octo", AvatarURL: "https://avatars.test/octo"}); err != nil || user != want {
		t.Fatalf("user = %+v, %v, want %+v", user, err, want)
	}
}

// 실패하면 무엇이 실패했는지는 알 수 있지만, 오류에 GitHub의 응답 본문과 비밀값은 없다. 코드는 한 번만 보낸다.
func TestFetchUserErrors(t *testing.T) {
	const leak = "leaked-body " + testCode + " " + testToken + " " + testClientSecret
	query := url.QueryEscape(leak)
	for _, c := range []struct {
		name        string
		token, user http.HandlerFunc
		want        string
	}{
		{"bad code", reply(200, form, "error=bad_verification_code&error_description="+query), goodUser, "status 200, bad_verification_code"},
		{"wrong secret as JSON", reply(200, jsonType, `{"error":"incorrect_client_credentials","error_description":"`+leak+`"}`), goodUser, "incorrect_client_credentials"},
		{"unknown error code", reply(400, form, "error="+query), goodUser, "status 400, unknown error"},
		{"token server error", reply(502, "text/html", leak), goodUser, "status 502"},
		{"token not JSON", reply(200, jsonType, leak), goodUser, "exchange code: unexpected response body"},
		{"token missing", reply(200, form, "note="+query), goodUser, "exchange code: unexpected response body"},
		{"user server error", goodToken, reply(500, jsonType, leak), "get user: status 500"},
		{"user unauthorized", goodToken, reply(401, jsonType, leak), "get user: status 401"},
		{"user not JSON", goodToken, reply(200, jsonType, leak), "get user: unexpected response body"},
		{"user without ID", goodToken, reply(200, jsonType, `{"login":"`+leak+`"}`), "get user: response has no id or login"},
		{"user without login", goodToken, reply(200, jsonType, `{"id":101}`), "get user: response has no id or login"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var exchanges int
			user, err := fetch(t, 0, func(w http.ResponseWriter, r *http.Request) {
				exchanges++
				c.token(w, r)
			}, c.user)
			if err == nil || user != (User{}) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("user = %+v, %v, want an error with %q", user, err, c.want)
			}
			if exchanges != 1 {
				t.Errorf("the code was sent %d times, want once", exchanges)
			}
			for _, secret := range []string{"leaked-body", testCode, testToken, testClientSecret, testVerifier} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the error contains %q: %v", secret, err)
				}
			}
		})
	}
}

// 제한 시간은 코드 교환과 사용자 조회를 합쳐 하나다. 본문을 보내다 멈춘 응답도 끊는다.
func TestFetchUserTimeout(t *testing.T) {
	hang := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) // 본문을 읽어야 클라이언트가 끊은 것을 안다
		<-r.Context().Done()
	}
	hangInBody := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, `{"id":`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	for _, c := range []struct {
		name        string
		token, user http.HandlerFunc
	}{
		{"token", hang, goodUser},
		{"token body", hangInBody, goodUser},
		{"user", goodToken, hang},
		{"user body", goodToken, hangInBody},
	} {
		t.Run(c.name, func(t *testing.T) {
			start := time.Now()
			_, err := fetch(t, 200*time.Millisecond, c.token, c.user)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("error = %v, want a deadline error", err)
			}
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Errorf("gave up after %s", elapsed)
			}
		})
	}
	if defaultTimeout != 10*time.Second {
		t.Errorf("default timeout = %s, want 10s", defaultTimeout)
	}
}
