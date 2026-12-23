package awsbuild

import (
	"bytes"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sena-1212/liftoff/internal/buildscript"
)

// buildScript는 처리기를 받은 빌드의 build 단계가 실행하는 스크립트다. 로그를 끈 빌드의 단계만 보는 시험이 쓴다.
var buildScript = identityAdapter + buildAdapter + buildscript.Script("build")

func TestBuildScript(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	gitScriptTest(t, "", "init", "-q", "--initial-branch=main", repo)
	noDocker := commitScriptTest(t, repo)
	gitScriptTest(t, repo, "tag", "tag-only")
	gitScriptTest(t, repo, "branch", "no-docker")
	writeScriptFile(t, repo, "Dockerfile", "FROM scratch\n", 0o600)
	writeScriptFile(t, repo, ".gitattributes", "Dockerfile filter=outside\nexample.bin filter=lfs\n", 0o600)
	writeScriptFile(t, repo, ".gitmodules", "[submodule \"example\"]\n path = example\n url = ext::false\n update = !false\n", 0o600)
	wanted := commitScriptTest(t, repo)
	// SHA가 배포 브랜치에서 사라져도 원격이 가지고 있으면 받을 수 있다.
	gitScriptTest(t, repo, "branch", "kept", wanted)
	gitScriptTest(t, repo, "reset", "--hard", noDocker)
	writeScriptFile(t, repo, "Dockerfile", "FROM scratch\n# current\n", 0o600)
	current := commitScriptTest(t, repo)

	// 브랜치마다 링크 하나를 두고 나머지는 빌드할 수 있는 상태로 둔다.
	linkBranch := func(branch, path, target string) string {
		gitScriptTest(t, repo, "checkout", "-qb", branch, current)
		if err := os.Mkdir(filepath.Join(repo, "docker"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeScriptFile(t, repo, "docker/target", "FROM scratch\n# linked\n", 0o600)
		if err := os.Symlink("target", filepath.Join(repo, "docker/chain")); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(repo, path)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(repo, path)); err != nil {
			t.Fatal(err)
		}
		return commitScriptTest(t, repo)
	}
	inside := linkBranch("link-inside", "Dockerfile", "docker/chain")
	insideIgnore := linkBranch("link-inside-ignore", ".dockerignore", "docker/target")
	outside := linkBranch("link-outside", "Dockerfile", "/etc/passwd")
	outsideIgnore := linkBranch("link-outside-ignore", ".dockerignore", "/etc/passwd")
	outsideNamed := linkBranch("link-outside-named", "Dockerfile.dockerignore", "/etc/passwd")
	// 체크아웃 폴더 src와 이름의 앞부분만 같은 폴더다.
	sibling := linkBranch("link-sibling", "Dockerfile", "../src-other/Dockerfile")
	missing := linkBranch("link-missing", "Dockerfile", "docker/absent")
	missingIgnore := linkBranch("link-missing-ignore", ".dockerignore", "docker/absent")
	success := []string{"ssm", "hub-login", "build", "ecr", "ecr-login", "push"}

	for _, tc := range []struct {
		name, branch, commit, mode string
		sha, reason                string
		calls                      []string
	}{
		{"no Dockerfile", "no-docker", "", "", noDocker, "Dockerfile not found at commit", nil},
		{"missing branch", "absent", "", "", "", `branch "absent" not found on remote`, nil},
		{"same name tag", "tag-only", "", "", "", `branch "tag-only" not found on remote`, nil},
		{"missing commit", "main", strings.Repeat("1", 40), "", "", "fetch commit " + strings.Repeat("1", 40) + " failed:", nil},
		{"force push", "main", wanted, "", wanted, "", success},
		{"latest", "main", "", "", current, "", success},
		{"build failure", "main", "", "fail", current, "docker build failed:", []string{"ssm", "hub-login", "build"}},
		{"build failure with socket stderr", "main", "", "socket-fail", current, "docker build failed:", []string{"ssm", "hub-login", "build"}},
		{"socket stderr", "main", "", "socket", current, "", success},
		{"build timeout", "main", "", "timeout", current, "docker build timed out after 5s", []string{"ssm", "hub-login", "build"}},
		{"build timeout ignoring TERM", "main", "", "timeout-kill", current, "docker build timed out after 5s", []string{"ssm", "hub-login", "build"}},
		{"build killed early", "main", "", "killed", current, "docker build failed: build output\nout of memory", []string{"ssm", "hub-login", "build"}},
		{"build failure without output", "main", "", "silent", current, "docker build failed: (no output)", []string{"ssm", "hub-login", "build"}},
		{"build failure with untruncated output", "main", "", "full", current,
			"docker build failed: build output\n" + strings.Repeat("0", 1986), []string{"ssm", "hub-login", "build"}},
		{"login failure", "main", "", "login", current, "Docker Hub 인증 실패: 로그인", []string{"ssm", "hub-login"}},
		{"login recovers", "main", "", "login-once", current, "", success},
		{"token unavailable", "main", "", "ssm", current, "Docker Hub 인증 실패: SSM", []string{"ssm"}},
		{"ECR login failure", "main", "", "ecr", current, "ECR authentication failed", []string{"ssm", "hub-login", "build", "ecr", "ecr-login"}},
		{"ECR login recovers", "main", "", "ecr-once", current, "", success},
		{"push failure", "main", "", "push", current, "docker push failed: push refused", success},
		{"link inside", "link-inside", "", "", inside, "", success},
		{"ignore link inside", "link-inside-ignore", "", "", insideIgnore, "", success},
		{"link outside", "link-outside", "", "", outside, "Dockerfile must not be a symbolic link to a file outside", nil},
		{"ignore link outside", "link-outside-ignore", "", "", outsideIgnore, ".dockerignore must not be a symbolic link to a file outside", nil},
		{"named ignore link outside", "link-outside-named", "", "", outsideNamed, "Dockerfile.dockerignore must not be a symbolic link to a file outside", nil},
		{"link to sibling with same prefix", "link-sibling", "", "sibling", sibling, "Dockerfile must not be a symbolic link to a file outside", nil},
		{"link to missing file", "link-missing", "", "", missing, "Dockerfile is a symbolic link to a missing file", nil},
		{"ignore link to missing file", "link-missing-ignore", "", "", missingIgnore, ".dockerignore is a symbolic link to a missing file", nil},
		{"isolation failure", "main", "", "iptables", "", "build network isolation failed", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stubDir := filepath.Join(dir, "bin")
			if err := os.Mkdir(stubDir, 0o700); err != nil {
				t.Fatal(err)
			}
			writeScriptFile(t, dir, "mode", tc.mode, 0o600)
			writeScriptFile(t, stubDir, "iptables", `#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >> "$(dirname "$0")/../rules"
mode="$(cat "$(dirname "$0")/../mode")"
if [[ "$mode" == sibling ]]; then
    for work in "$TMPDIR"/tmp.*; do
        mkdir -p "$work/src-other"
        echo 'FROM scratch' > "$work/src-other/Dockerfile"
    done
fi
[[ "$mode" != iptables ]]
`, 0o700)
			// 다시 시도하기 전의 대기는 건너뛴다.
			writeScriptFile(t, stubDir, "sleep", "#!/bin/sh\n", 0o700)
			writeScriptFile(t, stubDir, "aws", `#!/usr/bin/env bash
set -eu
if [[ "$1" == ssm ]]; then
    [[ "$*" == 'ssm get-parameter --name /hub/readonly --with-decryption --query Parameter.Value --output text' ]]
    echo ssm >> "$(dirname "$0")/../calls"
    if [[ "$(cat "$(dirname "$0")/../mode")" == ssm ]]; then
        echo dummy-ssm-error >&2
        exit 1
    fi
    echo dummy-hub-token
else
    [[ "$*" == 'ecr get-login-password --region ap-southeast-2' ]]
    [[ "$(tail -n 1 "$(dirname "$0")/../rules")" == '-w 5 -D OUTPUT -d 169.254.170.2 -j DROP' ]]
    echo ecr >> "$(dirname "$0")/../calls"
    echo dummy-ecr-token
fi
`, 0o700)
			writeScriptFile(t, stubDir, "docker", `#!/usr/bin/env bash
set -eu
dir="$(dirname "$0")/.."
mode="$(cat "$dir/mode")"
case "$1" in
    login)
        read -r token
        if [[ "$token" == dummy-hub-token ]]; then
            echo hub-login >> "$dir/calls"
            [[ "$mode" != login ]]
            if [[ "$mode" == login-once && ! -e "$dir/login-failed" ]]; then
                touch "$dir/login-failed"
                exit 1
            fi
            [[ "$2" == '--username=$(literal)' ]]
            echo hub > "$DOCKER_CONFIG/auth"
        else
            echo ecr-login >> "$dir/calls"
            # 게시 자격 증명은 빌드가 쓴 설정 폴더에 두지 않는다.
            [[ "$token" == dummy-ecr-token && "$DOCKER_CONFIG" != "$(cat "$dir/build-config")" ]]
            [[ "$5" == 'registry.example.com' ]]
            [[ "$mode" != ecr ]]
            if [[ "$mode" == ecr-once && ! -e "$dir/login-failed" ]]; then
                touch "$dir/login-failed"
                exit 1
            fi
            echo ecr > "$DOCKER_CONFIG/auth"
        fi ;;
    build)
        echo build >> "$dir/calls"
        [[ -z "${AWS_REGION+x}${AWS_CONTAINER_CREDENTIALS_RELATIVE_URI+x}${LIFTOFF_DOCKERHUB_TOKEN_PARAMETER+x}${LIFTOFF_IMAGE+x}" ]]
        [[ "$(cat "$DOCKER_CONFIG/auth")" == hub ]]
        printf '%s' "$DOCKER_CONFIG" > "$dir/build-config"
        [[ "$(tail -n 1 "$dir/rules")" == '-w 5 -I OUTPUT -d 169.254.170.2 -j DROP' ]]
        [[ -d "${!#}/.git" ]]
        if grep -qx ecr-login "$dir/calls"; then exit 1; fi # 빌드 전에는 게시 인증을 하지 않는다.
        cp -a "${!#}" "$dir/context"
        if [[ "$mode" == silent ]]; then
            printf ' \n\n' >&2
            exit 1
        fi
        echo "build output" >&2
        printf '%s\n' "$@" > "$dir/build-args"
        if [[ "$mode" == *fail ]]; then
            printf '%02010d\nlast line\n' 0 >&2
            exit 1
        fi
        if [[ "$mode" == full ]]; then
            printf '%01986d\n' 0 >&2 # 앞의 출력과 합해 2000바이트다
            exit 1
        fi
        if [[ "$mode" == killed ]]; then
            echo "out of memory" >&2
            kill -KILL $$
        fi
        if [[ "$mode" == timeout-kill ]]; then trap '' TERM; fi
        if [[ "$mode" == timeout* ]]; then exec tail -f /dev/null; fi ;;
    push)
        echo push >> "$dir/calls"
        [[ "$(cat "$DOCKER_CONFIG/auth")" == ecr ]]
        [[ "$2" == 'registry.example.com/prefix/2-app:1-test' ]]
        if [[ "$mode" == push ]]; then
            echo "push refused" >&2
            exit 1
        fi ;;
    *) exit 1 ;;
esac
`, 0o700)
			writeScriptFile(t, dir, "filter", "#!/bin/sh\nexit 1\n", 0o700)
			writeScriptFile(t, dir, "gitconfig", "[filter \"outside\"]\n required = true\n smudge = "+filepath.Join(dir, "filter")+"\n", 0o600)
			cmd := exec.CommandContext(t.Context(), "bash", "-c", buildScript+`
# CodeBuild처럼 export한 값만 보이게 자식 프로세스에서 읽는다.
bash -c 'printf "\nRESULT:%s:%s:%s\n" "${LIFTOFF_RESULT:-}" "${LIFTOFF_COMMIT:-}" "${LIFTOFF_FAILURE:-}"'
`)
			buildSeconds, buildDuration := "1200s", "20m0s"
			if strings.HasPrefix(tc.mode, "timeout") {
				// 시험용 docker가 할 일을 마치기 전에 시간이 끝나지 않을 만큼 넉넉히 준다.
				buildSeconds, buildDuration = "5s", "5s"
			}
			cmd.Env = append(os.Environ(), "PATH="+stubDir+":"+os.Getenv("PATH"),
				"TMPDIR="+dir, "GIT_CONFIG_GLOBAL="+filepath.Join(dir, "gitconfig"),
				"LIFTOFF_REPO_URL=file://"+repo, "LIFTOFF_BRANCH="+tc.branch, "LIFTOFF_REQUEST_COMMIT="+tc.commit,
				"LIFTOFF_APP_ID=2", "LIFTOFF_APP_NAME=app", "LIFTOFF_DEPLOYMENT_ID=1",
				"LIFTOFF_BUILD_SECONDS="+buildSeconds, "LIFTOFF_BUILD_DURATION="+buildDuration,
				"LIFTOFF_IMAGE=registry.example.com/prefix/2-app:1-test", "LIFTOFF_REGISTRY_HOST=registry.example.com",
				"LIFTOFF_DOCKERHUB_USERNAME=$(literal)", "LIFTOFF_DOCKERHUB_TOKEN_PARAMETER=/hub/readonly",
				"AWS_REGION=ap-southeast-2", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI=/dummy",
			)
			raw, err := runScriptTest(t, cmd, strings.HasPrefix(tc.mode, "socket"))
			if err != nil {
				t.Fatalf("script exited: %v\n%s", err, raw)
			}
			_, status, found := strings.Cut(string(raw), "\nRESULT:")
			fields := strings.Split(strings.TrimSpace(status), ":")
			if !found || len(fields) != 3 {
				t.Fatalf("no script result:\n%s", raw)
			}
			reason, err := base64.StdEncoding.DecodeString(fields[2])
			wantStatus := "succeeded"
			if tc.reason != "" {
				wantStatus = "failed"
			}
			if err != nil || fields[0] != wantStatus || fields[1] != tc.sha || !strings.HasPrefix(string(reason), tc.reason) ||
				strings.Contains(string(raw), "dummy-hub-token") || strings.Contains(string(raw), "dummy-ecr-token") ||
				strings.Contains(string(raw), "dummy-ssm-error") {
				t.Fatalf("status = %q, reason = %q (%v)\n%s", fields, reason, err, raw)
			}
			if len(reason) > 2200 {
				t.Fatalf("reason is %d bytes; the server accepts 2200", len(reason))
			}
			// 로그의 끝 2000바이트에서 마지막 줄바꿈이 빠지고 잘렸다는 표시가 붙는다.
			if strings.HasSuffix(tc.mode, "fail") && string(reason) != "docker build failed: ..."+strings.Repeat("0", 1989)+"\nlast line" {
				t.Fatalf("failure tail length = %d, reason = %q", len(reason), reason)
			}
			calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
			// 다시 시도한 횟수는 보지 않고, 어느 단계까지 어떤 순서로 갔는지만 본다.
			var reached []string
			for _, call := range strings.Fields(string(calls)) {
				if !slices.Contains(reached, call) {
					reached = append(reached, call)
				}
			}
			if !slices.Equal(reached, tc.calls) {
				t.Fatalf("calls = %s, want %v\n%s", calls, tc.calls, raw)
			}
			if wantStatus == "succeeded" {
				args, err := os.ReadFile(filepath.Join(dir, "build-args"))
				if err != nil {
					t.Fatal(err)
				}
				for _, want := range []string{"--provenance=false", "LIFTOFF_COMMIT_SHA=" + tc.sha, "LIFTOFF_DEPLOYMENT_ID=1",
					"dev.liftoff.app=app", "dev.liftoff.app-id=2", "dev.liftoff.deployment-id=1"} {
					if !slices.Contains(strings.Fields(string(args)), want) {
						t.Fatalf("docker build arguments = %s, missing %s", args, want)
					}
				}
				rules, err := os.ReadFile(filepath.Join(dir, "rules"))
				if err != nil {
					t.Fatal(err)
				}
				for _, want := range []string{
					"-I DOCKER-USER -d 169.254.169.254 -j DROP", "-I DOCKER-USER -d 169.254.170.2 -j DROP",
					"-I INPUT -i docker0 -m conntrack --ctstate NEW -j DROP", "-I OUTPUT -d 169.254.169.254 -j DROP",
					"-I OUTPUT -p tcp --dport 2375 -m addrtype --dst-type LOCAL -j DROP",
				} {
					if !slices.Contains(strings.Split(string(rules), "\n"), "-w 5 "+want) {
						t.Fatalf("iptables rules = %s, missing %s", rules, want)
					}
				}
				if strings.Contains(string(raw), "build output") {
					t.Fatalf("raw build output leaked to the log:\n%s", raw)
				}
				// 원래 폴더가 지워진 뒤 다른 경로의 사본에서도 버전을 계산할 수 있다.
				got := gitScriptTest(t, filepath.Join(dir, "context"), "describe", "--tags")
				if want := gitScriptTest(t, repo, "describe", "--tags", tc.sha); got != want {
					t.Fatalf("git describe in the copied context = %q, want %q", got, want)
				}
			}
		})
	}
}

// runScriptTest는 표준 출력과 오류를 함께 돌려준다. socket이면 표준 오류로 소켓을 준다.
func runScriptTest(t *testing.T, cmd *exec.Cmd, socket bool) ([]byte, error) {
	t.Helper()
	if !socket {
		return cmd.CombinedOutput()
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	syscall.CloseOnExec(fds[0])
	syscall.CloseOnExec(fds[1])
	reader, writer := os.NewFile(uintptr(fds[0]), "reader"), os.NewFile(uintptr(fds[1]), "writer")
	defer reader.Close()
	var stdout bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, writer
	err = cmd.Start()
	writer.Close()
	if err != nil {
		t.Fatal(err)
	}
	stderr, readErr := io.ReadAll(reader)
	if err := cmd.Wait(); err != nil {
		return append(stderr, stdout.Bytes()...), err
	}
	return append(stderr, stdout.Bytes()...), readErr
}

func writeScriptFile(t *testing.T, dir, name, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}

func commitScriptTest(t *testing.T, repo string) string {
	t.Helper()
	gitScriptTest(t, repo, "add", "-A")
	gitScriptTest(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "test", "--allow-empty")
	return gitScriptTest(t, repo, "rev-parse", "HEAD")
}

func gitScriptTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestBuildScriptRedactsLoginValues(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	gitScriptTest(t, "", "init", "-q", "--initial-branch=main", repo)
	writeScriptFile(t, repo, "Dockerfile", "FROM scratch\n", 0o600)
	commitScriptTest(t, repo)
	const hub = "fake+hub/value="
	const ecr = "fake+ecr/pass="
	variants := func(user, value string) []string {
		return []string{value, base64.StdEncoding.EncodeToString([]byte(value)), base64.StdEncoding.EncodeToString([]byte(user + ":" + value))}
	}
	for _, stage := range []string{"build", "push"} {
		t.Run(stage, func(t *testing.T) {
			bin := t.TempDir()
			writeScriptFile(t, bin, "iptables", "#!/bin/sh\nexit 0\n", 0700)
			writeScriptFile(t, bin, "aws", "#!/bin/sh\ncase $1 in ssm) echo '"+hub+"';; ecr) echo '"+ecr+"';; esac\n", 0700)
			values := variants("tester", hub)
			if stage == "push" {
				values = append(values, variants("AWS", ecr)...)
			}
			writeScriptFile(t, bin, "docker", `#!/bin/sh
case "$1" in
login) cat >/dev/null ;;
`+stage+`) echo '`+strings.Join(values, " ")+`'
echo 'last error'
exit 1 ;;
esac
`, 0700)
			cmd := exec.CommandContext(t.Context(), "bash", "-c", buildScript+"\nprintf '%s' \"$LIFTOFF_FAILURE\"")
			cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "LIFTOFF_REPO_URL=file://" + repo, "LIFTOFF_BRANCH=main", "LIFTOFF_DOCKERHUB_USERNAME=tester", "LIFTOFF_BUILD_SECONDS=60s", "LIFTOFF_BUILD_DURATION=1m0s"}
			raw, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, raw)
			}
			reason, err := base64.StdEncoding.DecodeString(string(raw))
			want := "docker " + stage + " failed: " + strings.TrimSpace(strings.Repeat("[redacted] ", len(values))) + "\nlast error"
			if err != nil || string(reason) != want {
				t.Fatalf("reason = %q (%v), want %q", reason, err, want)
			}
		})
	}
}
