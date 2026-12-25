package dockerrt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/network"

	"github.com/sena-1212/liftoff/internal/deploy"
)

const pemValue = "-----BEGIN TEST-----\nabcdefgh\nijklmnop\n-----END TEST-----\n"

// testEnv는 옮기다 바뀌기 쉬운 값들이다: 여러 줄, 줄바꿈으로 끝나는 값, 빈 값, 공백과 셸 문자, 빌더의 환경과 같은 이름.
var testEnv = []deploy.EnvVar{
	{Name: "API_KEY", Value: "env-secret-0123", Secret: true},
	{Name: "EMPTY", Value: "", Secret: true},
	{Name: "HOME", Value: "/nowhere", Secret: true},
	{Name: "PEM", Value: pemValue, Secret: true},
	{Name: "PATH", Value: "/plain/bin"},
	{Name: "PORT", Value: "9090"},
	{Name: "VITE_BLANK", Value: ""},
	{Name: "VITE_TEXT", Value: " $HOME `id` 'q' \"d\", a=b\nsecond\n"},
}

func fixedEnv(vars []deploy.EnvVar) func(context.Context) ([]deploy.EnvVar, error) {
	return func(context.Context) ([]deploy.EnvVar, error) { return vars, nil }
}

// recordBuild는 docker build의 인자(NUL로 나눔)와 비밀값 파일을 폴더에 남기고, 파일의 경로와 권한도 적는 시험용 docker를 둔다.
func recordBuild(t *testing.T, then string) string {
	t.Helper()
	dir := t.TempDir()
	stubCommands(t, map[string]string{"docker": `printf '%s\0' "$@" > '` + dir + `/args'
while [ $# -gt 0 ]; do
  case "$1" in
  --iidfile) printf '%s\n' 'sha256:test' > "$2" ;;
  --secret) rest=${2#id=}; name=${rest%%,*}; src=${rest#*,src=}
    cp "$src" '` + dir + `/secret-'"$name"; stat -c '%a %n' "$src" >> '` + dir + `/files' ;;
  esac
  context=$1; shift
done
ls -A "$context" > '` + dir + `/context'
` + then})
	return dir
}

func readFile(t *testing.T, parts ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(parts...))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// 기준 5·17: 일반 변수는 빌드 인자로, 비밀값은 이 빌드만 읽는 파일로 값 그대로 준다. 비밀값은 명령의 인자와 소스 폴더에 없고
// 빌드가 끝나면 파일도 없다. 비밀값이 있으면 캐시를 쓰지 않는다(기준 13).
func TestBuildPassesEnv(t *testing.T) {
	isolateGit(t)
	repo, sha := dockerfileRepo(t)
	work := t.TempDir()
	for name, vars := range map[string][]deploy.EnvVar{"both kinds": testEnv, "plain only": testEnv[4:], "none": nil} {
		t.Run(name, func(t *testing.T) {
			dir := recordBuild(t, "")
			req := deploy.BuildRequest{RepoURL: repo, Branch: "main", CommitSHA: sha, AppName: "blog", DeploymentID: 7, Env: fixedEnv(vars)}
			if _, err := (&Builder{WorkDir: work}).Build(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			args := strings.Split(readFile(t, dir, "args"), "\x00")
			var buildArgs, want []string
			for i, a := range args[1:] {
				if args[i] == "--build-arg" {
					buildArgs = append(buildArgs, a)
				}
			}
			want = append(want, "LIFTOFF_COMMIT_SHA="+sha, "LIFTOFF_DEPLOYMENT_ID=7")
			secrets := 0
			for _, v := range vars {
				if !v.Secret {
					want = append(want, v.Name+"="+v.Value)
					continue
				}
				secrets++
				if got := readFile(t, dir, "secret-"+v.Name); got != v.Value {
					t.Errorf("secret %s has %d bytes, want the %d bytes that were set", v.Name, len(got), len(v.Value))
				}
				if len(v.Value) >= 6 && strings.Contains(strings.Join(args, " "), v.Value) {
					t.Errorf("the docker arguments have the value of %s", v.Name)
				}
			}
			if !slices.Equal(buildArgs, want) {
				t.Errorf("build arguments = %q, want %q", buildArgs, want)
			}
			if got := slices.Contains(args, "--no-cache"); got != (secrets > 0) {
				t.Errorf("--no-cache = %v with %d secrets", got, secrets)
			}
			if got := readFile(t, dir, "context"); got != ".git\nDockerfile\n" {
				t.Errorf("build context has %q", got)
			}
			if secrets > 0 {
				files := strings.Split(strings.TrimSpace(readFile(t, dir, "files")), "\n")
				if len(files) != secrets || slices.ContainsFunc(files, func(f string) bool { return !strings.HasPrefix(f, "600 "+work) }) {
					t.Errorf("secret files = %q, want %d files only the agent can read", files, secrets)
				}
			}
			if left, err := os.ReadDir(work); err != nil || len(left) != 0 {
				t.Errorf("left after the build: %v, %v", left, err)
			}
		})
	}
}

// 기준 23: 비밀값을 출력하고 실패한 빌드의 사유에는 가린 값만 남는다. 여러 줄 값은 줄마다 가린다.
func TestBuildFailureHidesSecretEnv(t *testing.T) {
	isolateGit(t)
	repo, sha := dockerfileRepo(t)
	recordBuild(t, `echo "key env-secret-0123"; echo "ZW52LXNlY3JldC0wMTIz"; echo "#5 ijklmnop"; echo "plain /plain/bin"; exit 1`)
	_, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), deploy.BuildRequest{RepoURL: repo, Branch: "main", CommitSHA: sha, Env: fixedEnv(testEnv)})
	var f *deploy.Failure
	const want = "key [redacted]\n[redacted]\n#5 [redacted]\nplain /plain/bin"
	if !errors.As(err, &f) || f.Code != deploy.BuildFailed || f.Detail == nil || f.Detail.Output != want || f.Reason != "docker build failed: "+want {
		t.Fatalf("failure = %+v, want output %q", f, want)
	}
}

// 기준 26: 환경 변수를 받지 못하면 docker build를 하지 않고 그 까닭으로 실패한다.
func TestBuildStopsWithoutEnv(t *testing.T) {
	isolateGit(t)
	repo, sha := dockerfileRepo(t)
	unreachable := deploy.Failf("could not get the environment variables").WithCode(deploy.Liftoff)
	for name, env := range map[string]func(context.Context) ([]deploy.EnvVar, error){
		"not received":      func(context.Context) ([]deploy.EnvVar, error) { return nil, unreachable },
		"no way to receive": nil,
	} {
		dir := recordBuild(t, "")
		got, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), deploy.BuildRequest{RepoURL: repo, Branch: "main", CommitSHA: sha, HasEnv: true, Env: env})
		var f *deploy.Failure
		if !errors.As(err, &f) || f.Code != deploy.Liftoff || got.Image != "" || got.CommitSHA != sha {
			t.Errorf("%s: Build() = %+v, %v; want a failure of Liftoff", name, got, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "args")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: docker ran: %v", name, err)
		}
	}
}

// 기준 7·17: 컨테이너는 두 종류를 값 그대로 받고, PORT는 배포가 고정한 포트로 한 번만 받는다.
func TestStartPassesEnv(t *testing.T) {
	var fake fakeContainer
	cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method+" "+req.URL.Path == "GET /networks" {
			_ = json.NewEncoder(w).Encode([]network.Summary{{ID: "blog-net", Labels: map[string]string{LabelAppID: "42", LabelApp: "blog"}}})
			return
		}
		fake.serve(t, w, req)
	})
	var logs bytes.Buffer
	r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.NewTextHandler(&logs, nil)))
	fake.warnings = `"a warning"`
	if err := r.Start(t.Context(), deploy.ContainerSpec{Port: 9091, AppID: 42, AppName: "blog", Image: "sha256:test", Name: "blog-1", Env: testEnv}); err != nil {
		t.Fatal(err)
	}
	want := []string{"PORT=9091"}
	for _, v := range testEnv {
		if v.Name != "PORT" {
			want = append(want, v.Name+"="+v.Value)
		}
	}
	if !slices.Equal(fake.created.Env, want) {
		t.Errorf("env = %q, want %q", fake.created.Env, want)
	}
	if strings.Contains(logs.String(), "env-secret-0123") {
		t.Errorf("log = %q", logs.String())
	}
}
