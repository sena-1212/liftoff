package autobuild

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// 기준 14: 버전을 적지 않은 Rust 앱은 최신판(다음부터는 마지막에 쓴 버전)으로 감지한다. 다른 언어에는 설정을 더하지 않는다.
func TestProjectSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		files, previous, want map[string]string
	}{
		"Rust":              {files: map[string]string{"Cargo.toml": ""}, want: map[string]string{rustVersion: "latest"}},
		"Rust built before": {files: map[string]string{"Cargo.toml": ""}, previous: map[string]string{"rust": "1.98.0"}, want: map[string]string{rustVersion: "1.98.0"}},
		"another language":  {files: map[string]string{"package.json": "{}"}},
		"Java":              {files: map[string]string{"pom.xml": "<properties><java.version>25</java.version></properties>"}},
	} {
		dir := t.TempDir()
		writeFiles(t, dir, tc.files)
		if got := projectSettings(dir, tc.previous); !maps.Equal(got, tc.want) {
			t.Errorf("%s: settings = %v, want %v", name, got, tc.want)
		}
	}
}

// 기준 6·10: 앱의 일반 변수가 저장소에서 읽은 설정보다 먼저고, 읽은 설정은 빌드 명령에 변수로 보이지 않는다.
func TestVariableOverridesProjectSettings(t *testing.T) {
	for name, vars := range map[string][]Var{"set by the app": {{Name: rustVersion, Value: "1.90"}}, "read from the project": nil} {
		f := &fakeDocker{detect: []step{detected("0", infoOK)}}
		f.detect[0].files["plan.json"] = `{"secrets":["` + rustVersion + `"],"steps":[]}`
		opts := newBuild(t, f)
		opts.Vars = vars
		writeFiles(t, opts.Source, map[string]string{"Cargo.toml": ""})
		if _, err := Build(t.Context(), f, opts); err != nil {
			t.Fatal(err)
		}
		args, _ := os.ReadFile(filepath.Join(opts.Dir, "args", "args"))
		var plan struct{ Secrets []string }
		data, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
		if err := json.Unmarshal(data, &plan); err != nil {
			t.Fatal(err)
		}
		want, secrets := "--env\x00"+rustVersion+"=latest\x00", []string{}
		if vars != nil {
			want, secrets = "--env\x00"+rustVersion+"=1.90\x00", []string{rustVersion}
		}
		if string(args) != want || !slices.Equal(plan.Secrets, secrets) {
			t.Errorf("%s: arguments = %q, plan secrets = %q; want %q, %q", name, args, plan.Secrets, want, secrets)
		}
	}
}

// .NET 앱은 만들어 둔 것만 실행하면 SDK 없이 런타임만 이미지에 넣는다. 다른 언어의 파일은 빼지 않는다.
func TestDropDotnetSDK(t *testing.T) {
	for start, dropped := range map[string]bool{
		"ASPNETCORE_URLS=http://0.0.0.0:${PORT:-3000} ./out/demo": true,
		"dotnet out/demo.dll --urls http://0.0.0.0:$PORT":         true,
		"dotnet run": false,
		"dotnet ef database update && ./out/demo": false,
		"./out/demo && dotnet run":                false,
		"sh start.sh":                             false,
	} {
		f := &fakeDocker{detect: []step{detected("0", infoOK)}}
		quoted, _ := json.Marshal(start)
		f.detect[0].files["plan.json"] = `{"deploy":{"startCommand":` + string(quoted) + `,"inputs":[{"step":"packages:mise","include":["/mise/installs/dotnet/10.0"]},{"step":"build","include":["out"]}]},"steps":[]}`
		opts := newBuild(t, f)
		if _, err := Build(t.Context(), f, opts); err != nil {
			t.Fatal(err)
		}
		var plan struct {
			Deploy struct{ Inputs []struct{ Exclude []string } }
		}
		data, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
		if err := json.Unmarshal(data, &plan); err != nil {
			t.Fatal(err)
		}
		if got := plan.Deploy.Inputs; slices.Contains(got[0].Exclude, "sdk") != dropped || len(got[1].Exclude) != 0 {
			t.Errorf("%q excludes %v, want the SDK dropped: %t", start, got, dropped)
		}
	}
}
