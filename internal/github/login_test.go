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
	"testing/synctest"
	"time"

	"golang.org/x/oauth2"
)

const (
	testClientID     = "test-client-id"
	testClientSecret = "test-client-secret"
	testCode         = "test-login-code"
	testToken        = "test-user-token"
	testRefresh      = "test-refresh-token"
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

// signIn은 token과 user로 답하는 가짜 GitHub에 로그인한다.
func signIn(t *testing.T, timeout time.Duration, token, user http.HandlerFunc) (User, Token, error) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/oauth/access_token", token)
	mux.HandleFunc("GET /user", user)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	login := Login{ClientID: testClientID, ClientSecret: testClientSecret, WebURL: srv.URL, APIURL: srv.URL, Timeout: timeout}
	return login.SignIn(context.Background(), testRedirect, testCode, testVerifier)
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

// 만료되는 토큰과, App의 토큰 만료 설정이 꺼져 있을 때의 토큰을 모두 받는다. GitHub는 form으로 답하지만 JSON도 읽는다.
func TestSignIn(t *testing.T) {
	for _, c := range []struct {
		name  string
		token http.HandlerFunc
		want  Token
	}{
		{"expiring", reply(200, form, "access_token="+testToken+"&expires_in=28800&refresh_token="+testRefresh+"&refresh_token_expires_in=15897600&scope=&token_type=bearer"),
			Token{AccessToken: testToken, RefreshToken: testRefresh, ExpiresIn: 8 * time.Hour}},
		{"expiring as JSON", reply(200, jsonType, `{"access_token":"`+testToken+`","expires_in":28800,"refresh_token":"`+testRefresh+`","token_type":"bearer"}`),
			Token{AccessToken: testToken, RefreshToken: testRefresh, ExpiresIn: 8 * time.Hour}},
		{"not expiring", goodToken, Token{AccessToken: testToken}},
	} {
		t.Run(c.name, func(t *testing.T) {
			user, token, err := signIn(t, 0, func(w http.ResponseWriter, r *http.Request) {
				for key, want := range map[string]string{
					"client_id": testClientID, "client_secret": testClientSecret, "code": testCode,
					"redirect_uri": testRedirect, "code_verifier": testVerifier,
				} {
					if got := r.PostFormValue(key); got != want {
						t.Errorf("token request: %s = %q, want %q", key, got, want)
					}
				}
				c.token(w, r)
			}, func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
					t.Errorf("user request: Authorization = %q", got)
				}
				goodUser(w, r)
			})
			if want := (User{ID: 101, Login: "octo", AvatarURL: "https://avatars.test/octo"}); err != nil || user != want {
				t.Fatalf("user = %+v, %v, want %+v", user, err, want)
			}
			wantToken(t, token, c.want)
		})
	}
}

// wantToken은 만료까지 남은 시간이 1분 안의 차이로 같은지 본다.
func wantToken(t *testing.T, got, want Token) {
	t.Helper()
	if got.AccessToken != want.AccessToken || got.RefreshToken != want.RefreshToken || (got.ExpiresIn == 0) != (want.ExpiresIn == 0) ||
		got.ExpiresIn > want.ExpiresIn || got.ExpiresIn < want.ExpiresIn-time.Minute {
		t.Fatalf("token = %+v, want %+v", got, want)
	}
}

// 실패하면 무엇이 실패했는지는 알 수 있지만, 오류에 GitHub의 응답 본문과 비밀값은 없다. 코드는 한 번만 보낸다.
func TestSignInErrors(t *testing.T) {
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
			user, token, err := signIn(t, 0, func(w http.ResponseWriter, r *http.Request) {
				exchanges++
				c.token(w, r)
			}, c.user)
			if err == nil || user != (User{}) || token != (Token{}) || !strings.Contains(err.Error(), c.want) {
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

// stalledBody는 head까지만 보내고 요청이 끊길 때까지 멈춘 응답 본문이다.
type stalledBody struct {
	ctx  context.Context
	head io.Reader
}

func (b stalledBody) Read(p []byte) (int, error) {
	if n, _ := b.head.Read(p); n > 0 {
		return n, nil
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (stalledBody) Close() error { return nil }

// 제한 시간은 코드 교환과 사용자 조회를 합쳐 하나이고 정하지 않으면 10초다. 본문을 보내다 멈춘 응답도 끊는다.
func TestSignInTimeout(t *testing.T) {
	type step func(*http.Request) (*http.Response, error)
	after := func(delay time.Duration, handler http.HandlerFunc) step {
		return func(r *http.Request) (*http.Response, error) {
			select {
			case <-time.After(delay):
				return answer(r, handler), nil
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
	}
	hang := step(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	hangInBody := step(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {jsonType}},
			Body: stalledBody{r.Context(), strings.NewReader(`{"id":`)}, Request: r}, nil
	})
	for _, c := range []struct {
		name          string
		timeout, want time.Duration
		token, user   step
		userAsked     bool
	}{
		{"token", 0, 10 * time.Second, hang, after(0, goodUser), false},
		{"token body", 0, 10 * time.Second, hangInBody, after(0, goodUser), false},
		{"user", 0, 10 * time.Second, after(0, goodToken), hang, true},
		{"user body", 0, 10 * time.Second, after(0, goodToken), hangInBody, true},
		// 두 단계 모두 혼자서는 제한 시간 안이지만 합하면 넘는다.
		{"both steps together", 0, 10 * time.Second, after(6*time.Second, goodToken), after(6*time.Second, goodUser), true},
		{"configured timeout", 3 * time.Second, 3 * time.Second, hang, after(0, goodUser), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var tokenAsked, userAsked bool
			useTransport(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/user" {
					userAsked = true
					return c.user(r)
				}
				tokenAsked = true
				return c.token(r)
			})
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				login := Login{ClientID: testClientID, ClientSecret: testClientSecret, Timeout: c.timeout}
				_, _, err := login.SignIn(t.Context(), testRedirect, testCode, testVerifier)
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("error = %v, want a deadline error", err)
				}
				if elapsed := time.Since(start); elapsed != c.want {
					t.Errorf("gave up after %s, want %s", elapsed, c.want)
				}
			})
			if !tokenAsked || userAsked != c.userAsked {
				t.Errorf("token asked = %t, user asked = %t; want true, %t", tokenAsked, userAsked, c.userAsked)
			}
		})
	}
}

// refresh는 token으로 답하는 가짜 GitHub에서 토큰을 갱신한다.
func refresh(t *testing.T, ctx context.Context, token http.HandlerFunc) (Token, error) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/oauth/access_token", token)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return Login{ClientID: testClientID, ClientSecret: testClientSecret, WebURL: srv.URL}.Refresh(ctx, testRefresh)
}

func TestRefresh(t *testing.T) {
	token, err := refresh(t, t.Context(), func(w http.ResponseWriter, r *http.Request) {
		for key, want := range map[string]string{
			"client_id": testClientID, "client_secret": testClientSecret, "grant_type": "refresh_token", "refresh_token": testRefresh,
		} {
			if got := r.PostFormValue(key); got != want {
				t.Errorf("refresh request: %s = %q, want %q", key, got, want)
			}
		}
		reply(200, form, "access_token=new-access&expires_in=28800&refresh_token=new-refresh&token_type=bearer")(w, r)
	})
	if err != nil {
		t.Fatal(err)
	}
	wantToken(t, token, Token{AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresIn: 8 * time.Hour})
}

// GitHub가 refresh token을 거절한 것만 ErrRefreshRejected다. 상태 코드가 무엇이든 오류 이름으로 구분한다.
// 다른 오류에는 응답 본문과 비밀값이 없고, refresh token은 한 번만 보낸다.
func TestRefreshErrors(t *testing.T) {
	const leak = "leaked-body " + testRefresh + " " + testClientSecret
	query := url.QueryEscape(leak)
	for _, c := range []struct {
		name     string
		answer   http.HandlerFunc
		rejected bool
		want     string
	}{
		{"rejected with 200", reply(200, form, "error=bad_refresh_token&error_description="+query), true, ""},
		{"rejected with 400", reply(400, form, "error=bad_refresh_token&error_description="+query), true, ""},
		{"rejected as JSON", reply(400, jsonType, `{"error":"bad_refresh_token"}`), true, ""},
		{"wrong client secret", reply(200, form, "error=incorrect_client_credentials&error_description="+query), false, "refresh token: status 200, incorrect_client_credentials"},
		{"another 400", reply(400, form, "error="+query), false, "status 400, unknown error"},
		{"unauthorized", reply(401, "text/html", leak), false, "status 401"},
		{"server error", reply(502, "text/html", leak), false, "status 502"},
		{"token missing", reply(200, form, "note="+query), false, "unexpected response body"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var calls int
			token, err := refresh(t, t.Context(), func(w http.ResponseWriter, r *http.Request) {
				calls++
				c.answer(w, r)
			})
			if err == nil || token != (Token{}) || errors.Is(err, ErrRefreshRejected) != c.rejected || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("token = %+v, %v, want rejected = %t and an error with %q", token, err, c.rejected, c.want)
			}
			if calls != 1 {
				t.Errorf("the refresh token was sent %d times, want once", calls)
			}
			for _, secret := range []string{"leaked-body", testRefresh, testClientSecret} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the error contains %q: %v", secret, err)
				}
			}
		})
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := refresh(t, ctx, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRefreshRejected) {
		t.Errorf("no answer: %v, want a deadline error", err)
	}
}
