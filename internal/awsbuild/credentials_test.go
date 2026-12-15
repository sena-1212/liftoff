package awsbuild

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
)

type stsRoundTrip func(*http.Request) (*http.Response, error)

func (f stsRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWebIdentityReloadsTokenFile(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "identity-token")
	t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::123456789012:role/liftoff-test")
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", tokenPath)
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "empty-config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "empty-credentials"))
	for _, key := range []string{"AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY", "AWS_SECRET_ACCESS_KEY", "AWS_SECRET_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE"} {
		t.Setenv(key, "")
	}
	synctest.Test(t, func(t *testing.T) {
		var tokens []string
		httpClient := &http.Client{Transport: stsRoundTrip(func(r *http.Request) (*http.Response, error) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			form, err := url.ParseQuery(string(raw))
			if err != nil || form.Get("Action") != "AssumeRoleWithWebIdentity" {
				t.Errorf("unexpected STS request: %v, action=%q", err, form.Get("Action"))
				return nil, fmt.Errorf("invalid STS request")
			}
			tokens = append(tokens, form.Get("WebIdentityToken"))
			body := fmt.Sprintf(`<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult>
<Credentials><AccessKeyId>test-access-%d</AccessKeyId><SecretAccessKey>test-secret</SecretAccessKey>
<SessionToken>test-session</SessionToken><Expiration>%s</Expiration>
</Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`,
				len(tokens), time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/xml"}},
				Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		cfg, err := loadAWSConfig(t.Context(), "ap-southeast-2", config.WithHTTPClient(httpClient))
		if err != nil || len(tokens) != 0 {
			t.Fatalf("AWS config = %v, STS calls = %d", err, len(tokens))
		}
		writeScriptFile(t, dir, "identity-token", "first-identity", 0o600)
		first, err := cfg.Credentials.Retrieve(t.Context())
		if err != nil || len(tokens) != 1 || tokens[0] != "first-identity" || first.AccessKeyID != "test-access-1" {
			t.Fatalf("first retrieval: credential = %q, tokens = %v, err = %v", first.AccessKeyID, tokens, err)
		}
		writeScriptFile(t, dir, "next-identity-token", "second-identity", 0o600)
		if err := os.Rename(filepath.Join(dir, "next-identity-token"), tokenPath); err != nil {
			t.Fatal(err)
		}
		cached, err := cfg.Credentials.Retrieve(t.Context())
		if err != nil || len(tokens) != 1 || cached.AccessKeyID != first.AccessKeyID {
			t.Fatalf("cached retrieval: credential = %q, tokens = %v, err = %v", cached.AccessKeyID, tokens, err)
		}
		time.Sleep(time.Until(first.Expires) + time.Second)
		second, err := cfg.Credentials.Retrieve(t.Context())
		if err != nil || len(tokens) != 2 || tokens[1] != "second-identity" || second.AccessKeyID != "test-access-2" {
			t.Fatalf("refreshed credential = %q, tokens = %v, err = %v", second.AccessKeyID, tokens, err)
		}
	})
}
