package autobuild

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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

// 기준 1·14: 저장소가 요구하는 JDK와, 버전을 적지 않은 Rust 앱의 최신판(다음부터는 마지막에 쓴 버전)으로 감지한다.
func TestProjectSettings(t *testing.T) {
	jdk := func(v string) map[string]string { return map[string]string{jdkVersion: v} }
	for name, tc := range map[string]struct {
		files, previous, want map[string]string
	}{
		"Kotlin Gradle toolchain":   {files: map[string]string{"gradlew": "", "build.gradle.kts": "java {\n toolchain {\n languageVersion = JavaLanguageVersion.of(17)\n}\n}"}, want: jdk("17")},
		"Groovy Gradle toolchain":   {files: map[string]string{"gradlew": "", "build.gradle": "java { toolchain { languageVersion = JavaLanguageVersion.of('25') } }"}, want: jdk("25")},
		"Kotlin jvmToolchain":       {files: map[string]string{"gradlew": "", "build.gradle.kts": "kotlin { jvmToolchain(17) }"}, want: jdk("17")},
		"toolchain of a module":     {files: map[string]string{"gradlew": "", "build.gradle.kts": "", "app/build.gradle.kts": "kotlin { jvmToolchain(17) }"}, want: jdk("17")},
		"Gradle without toolchain":  {files: map[string]string{"gradlew": "", "build.gradle": "plugins {}"}},
		"Maven newer than default":  {files: map[string]string{"pom.xml": "<properties><java.version>25</java.version></properties>"}, want: jdk("25")},
		"Maven the default can run": {files: map[string]string{"pom.xml": "<properties><java.version>17</java.version></properties>"}},
		"Rust":                      {files: map[string]string{"Cargo.toml": ""}, want: map[string]string{rustVersion: "latest"}},
		"Rust built before":         {files: map[string]string{"Cargo.toml": ""}, previous: map[string]string{"rust": "1.98.0"}, want: map[string]string{rustVersion: "1.98.0"}},
		"another language":          {files: map[string]string{"package.json": "{}"}},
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
	for name, vars := range map[string][]Var{"set by the app": {{Name: jdkVersion, Value: "21"}}, "read from the project": nil} {
		f := &fakeDocker{detect: []step{detected("0", infoOK)}}
		f.detect[0].files["plan.json"] = `{"secrets":["` + jdkVersion + `"],"steps":[]}`
		opts := newBuild(t, f)
		opts.Vars = vars
		writeFiles(t, opts.Source, map[string]string{"gradlew": "", "build.gradle.kts": "jvmToolchain(17)"})
		if _, err := Build(t.Context(), f, opts); err != nil {
			t.Fatal(err)
		}
		args, _ := os.ReadFile(filepath.Join(opts.Dir, "args", "args"))
		var plan struct{ Secrets []string }
		data, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
		if err := json.Unmarshal(data, &plan); err != nil {
			t.Fatal(err)
		}
		want, secrets := "--env\x00"+jdkVersion+"=17\x00", []string{}
		if vars != nil {
			want, secrets = "--env\x00"+jdkVersion+"=21\x00", []string{jdkVersion}
		}
		if string(args) != want || !slices.Equal(plan.Secrets, secrets) {
			t.Errorf("%s: arguments = %q, plan secrets = %q; want %q, %q", name, args, plan.Secrets, want, secrets)
		}
	}
}

// 기준 1: Gradle 앱의 시작 명령이 모듈이 하나든 여럿이든 실행할 JAR를 찾는다. 다른 시작 명령은 그대로다.
func TestGradleStartCommand(t *testing.T) {
	const railpack = "echo $(ls -1 */build/libs/*jar | grep -v plain)"
	for _, jar := range []string{"build/libs/demo.jar", "app/build/libs/demo.jar"} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{jar: "", strings.Replace(jar, "demo", "demo-plain", 1): ""})
		cmd := exec.Command("sh", "-c", fixStartCommand(railpack))
		cmd.Dir = dir
		if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != jar {
			t.Errorf("the start command finds %q, %v; want %s", out, err, jar)
		}
	}
	if got := fixStartCommand("node server.js"); got != "node server.js" {
		t.Errorf("start command = %q", got)
	}
}
