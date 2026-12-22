package awsbuild

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// 사용자의 빌드 단계가 도는 동안에는 두 자격 증명 주소가 모두 막혀 있고, 빌더의 로그인과 게시 때는 169.254.170.2만 풀린다.
func TestBuildScriptCredentialBlocksAtEachStep(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	gitScriptTest(t, "", "init", "-q", "--initial-branch=main", repo)
	writeScriptFile(t, repo, "Dockerfile", "FROM scratch\n", 0o600)
	commitScriptTest(t, repo)

	bin := t.TempDir()
	rules, seen := filepath.Join(bin, "rules"), filepath.Join(bin, "seen")
	writeScriptFile(t, bin, "iptables", "#!/bin/sh\nshift 2\necho \"$*\" >> '"+rules+"'\n", 0o700)
	writeScriptFile(t, bin, "aws", "#!/bin/sh\necho dummy-token\n", 0o700)
	// docker 명령마다 그때까지의 규칙을 남긴다.
	writeScriptFile(t, bin, "docker", `#!/bin/sh
case "$1" in login) cat >/dev/null ;; esac
{ echo "== $1"; cat '`+rules+`'; } >> '`+seen+`'
`, 0o700)
	cmd := exec.CommandContext(t.Context(), "bash", "-c", buildScript+"\nprintf '%s' \"$LIFTOFF_RESULT\"")
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "LIFTOFF_REPO_URL=file://" + repo,
		"LIFTOFF_BRANCH=main", "LIFTOFF_DOCKERHUB_USERNAME=tester", "LIFTOFF_BUILD_SECONDS=60s", "LIFTOFF_BUILD_DURATION=1m0s"}
	if raw, err := cmd.CombinedOutput(); err != nil || string(raw) != "succeeded" {
		t.Fatalf("result = %q (%v)", raw, err)
	}

	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, step := range strings.Split(string(raw), "== ")[1:] {
		lines := strings.Split(strings.TrimSpace(step), "\n")
		blocked := map[string]bool{}
		for _, rule := range lines[1:] {
			fields := strings.Fields(rule)
			if len(fields) != 6 || fields[2] != "-d" {
				continue
			}
			key := fields[1] + " " + fields[3]
			switch fields[0] {
			case "-I":
				blocked[key] = true
			case "-D":
				delete(blocked, key)
			}
		}
		got = append(got, lines[0]+": "+strings.Join(slices.Sorted(maps.Keys(blocked)), ", "))
	}
	const always = "DOCKER-USER 169.254.169.254, DOCKER-USER 169.254.170.2, OUTPUT 169.254.169.254"
	want := []string{
		"login: " + always,
		"build: " + always + ", OUTPUT 169.254.170.2",
		"login: " + always,
		"push: " + always,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("blocked addresses at each docker command:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
