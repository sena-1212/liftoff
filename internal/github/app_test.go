package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	jwt, err := app.jwt(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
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
