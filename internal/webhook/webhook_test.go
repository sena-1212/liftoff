package webhook

import (
	"errors"
	"strings"
	"testing"
)

func TestVerify(t *testing.T) {
	secret := []byte("s3cret")
	body := []byte(`{"ref":"refs/heads/main"}`)
	valid := Sign(secret, body)

	tests := []struct {
		name      string
		signature string
		body      []byte
		want      error
	}{
		{"valid", valid, body, nil},
		{"missing", "", body, ErrMissingSignature},
		{"wrong secret", Sign([]byte("other"), body), body, ErrInvalidSignature},
		{"body changed", valid, []byte(`{"ref":"refs/heads/dev"}`), ErrInvalidSignature},
		{"no prefix", valid[len("sha256="):], body, ErrInvalidSignature},
		{"sha1 prefix", "sha1=" + valid[len("sha256="):], body, ErrInvalidSignature},
		{"not hex", "sha256=zz", body, ErrInvalidSignature},
		{"truncated", valid[:len(valid)-2], body, ErrInvalidSignature},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Verify(secret, tt.body, tt.signature); !errors.Is(got, tt.want) {
				t.Fatalf("Verify() = %v, want %v", got, tt.want)
			}
		})
	}
}

// GitHub 문서의 예시와 같은 값으로 서명 형식을 확인한다.
// https://docs.github.com/en/webhooks/using-webhooks/validating-webhook-deliveries
func TestSignMatchesGitHubExample(t *testing.T) {
	got := Sign([]byte("It's a Secret to Everybody"), []byte("Hello, World!"))
	want := "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"
	if got != want {
		t.Fatalf("Sign() = %s, want %s", got, want)
	}
}

func TestPushBranch(t *testing.T) {
	const sha = "1111111111111111111111111111111111111111"
	tests := []struct {
		name       string
		body       string
		wantBranch string
		wantOK     bool
	}{
		{"branch push", `{"ref":"refs/heads/main","after":"` + sha + `"}`, "main", true},
		{"branch with slash", `{"ref":"refs/heads/release/1.0","after":"` + sha + `"}`, "release/1.0", true},
		{"tag push", `{"ref":"refs/tags/v1","after":"` + sha + `"}`, "", false},
		{"branch deleted", `{"ref":"refs/heads/main","after":"` + sha + `","deleted":true}`, "", false},
		{"zero after", `{"ref":"refs/heads/main","after":"` + strings.Repeat("0", 40) + `"}`, "", false},
		{"zero sha256 after", `{"ref":"refs/heads/main","after":"` + strings.Repeat("0", 64) + `"}`, "", false},
		{"missing after", `{"ref":"refs/heads/main"}`, "", false},
		{"after is not a commit id", `{"ref":"refs/heads/main","after":"--upload-pack=x"}`, "", false},
		{"short after", `{"ref":"refs/heads/main","after":"abc123"}`, "", false},
		{"sha256 after", `{"ref":"refs/heads/main","after":"` + sha + sha[:24] + `"}`, "main", true},
		{"missing ref", `{"after":"` + sha + `"}`, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			push, err := ParsePush([]byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			branch, ok := push.Branch()
			if branch != tt.wantBranch || ok != tt.wantOK {
				t.Fatalf("Branch() = %q, %v, want %q, %v", branch, ok, tt.wantBranch, tt.wantOK)
			}
		})
	}
}

func TestParsePush(t *testing.T) {
	push, err := ParsePush([]byte(`{"ref":"refs/heads/main","after":"abc","repository":{"clone_url":"https://github.com/o/r.git"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if push.CloneURL != "https://github.com/o/r.git" || push.After != "abc" {
		t.Fatalf("unexpected push: %+v", push)
	}
	if _, err := ParsePush([]byte(`not json`)); err == nil {
		t.Fatal("ParsePush(invalid) returned nil error")
	}
}

func TestAccessTargets(t *testing.T) {
	for _, action := range []string{"deleted", "suspend", "unsuspend", "created", "new_permissions_accepted"} {
		id, repos, err := AccessTargets("installation", []byte(`{"action":"`+action+`","installation":{"id":8},"repositories":[{"id":2}]}`))
		if err != nil || id != 8 || len(repos) != 1 || repos[0] != 2 {
			t.Fatal(action, id, repos, err)
		}
	}
	for _, action := range []string{"added", "removed"} {
		id, repos, err := AccessTargets("installation_repositories", []byte(`{"action":"`+action+`","installation":{"id":8},"repositories_`+action+`":[{"id":2}]}`))
		if err != nil || id != 0 || len(repos) != 1 || repos[0] != 2 {
			t.Fatal(action, id, repos, err)
		}
	}
}
