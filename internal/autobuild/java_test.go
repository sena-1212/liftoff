package autobuild

import (
	"archive/zip"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
)

const infoJava = `{"metadata":{"providers":"java"},"resolvedPackages":{"java":{"resolvedVersion":"21.0.13+1.0.LTS","source":"railpack default"}}}`

// mise의 실제 목록에서 배포사와 변형마다 몇 개를 옮겼다.
const jdkList = "8.0.482+8\n8.0.514+1\n11.0.33+1\n17.0.9+9\n17.0.21+2\n21.0.13+1.0.LTS\n25.0.5+1.0.LTS\n" +
	"temurin-17.0.9+9\ntemurin-17.0.21+2\ntemurin-jre-17.0.21+2\ncorretto-17.0.21.1.2\ncorretto-musl-17.0.21.1.2\nzulu-crac-17.62.17\nzulu-17.62.17\n" +
	"semeru-openj9-17.0.18+8.1_openj9-0.57.0\nsemeru-openj9-17.0.21.10\nsemeru-jre-openj9-17.0.21.10\nsemeru-openj9-21.0.7+5_openj9-0.51.0-m2\n"

// javaDetected는 mise가 저장소의 버전 파일에서 file을 읽은 Java 프로젝트의 감지다.
func javaDetected(info, file string) step {
	s := detected("0", info)
	s.files["jdks"], s.files["jdk"] = jdkList, file
	s.files["plan.json"] = `{"deploy":{"startCommand":"x","inputs":[{"step":"packages:mise:runtime","include":["/mise/installs"]},{"step":"build","include":["."]}]},"steps":[{"name":"packages:mise"},{"name":"build","commands":[{"cmd":"chmod +x gradlew"},{"cmd":"./gradlew build"}]},{"name":"packages:mise:runtime"}]}`
	return s
}

func gradleWrapper(version string) map[string]string {
	return map[string]string{"gradlew": "", "gradle/wrapper/gradle-wrapper.properties": `distributionUrl=https\://services.gradle.org/distributions/gradle-` + version + "-bin.zip\n"}
}

func TestNewestJDKs(t *testing.T) {
	want := map[string]string{"8": "8.0.514+1", "11": "11.0.33+1", "17": "17.0.21+2", "21": "21.0.13+1.0.LTS", "25": "25.0.5+1.0.LTS",
		"temurin-17": "temurin-17.0.21+2", "corretto-17": "corretto-17.0.21.1.2", "zulu-17": "zulu-17.62.17", "semeru-openj9-17": "semeru-openj9-17.0.21.10"}
	if got := newestJDKs(jdkList); !maps.Equal(got, want) {
		t.Errorf("newest JDKs = %v, want %v", got, want)
	}
}

// 요구 2·6·8: 앱의 변수, 저장소의 버전 파일(적은 버전과 배포사 그대로), 이어 쓰던 버전, 기본 JDK 순서로 빌드를 시작한다.
// 빌드와 실행의 모든 단계에서 mise가 그것을 쓴다.
func TestStartJDK(t *testing.T) {
	resolved := func(version, source string) string {
		return strings.NewReplacer("21.0.13+1.0.LTS", version, "railpack default", source).Replace(infoJava)
	}
	for name, tc := range map[string]struct {
		info, file string
		files      map[string]string
		vars       []Var
		want       string
		config     string
	}{
		"nothing written":              {want: "21.0.13+1.0.LTS", config: "PINNED=\nFIXED=\n"},
		"exact version of a vendor":    {file: "temurin-17.0.9+9\n", want: "temurin-17.0.9+9", config: "PINNED=1\nFIXED=\n"},
		"vendor":                       {file: "corretto-17.0.21.1.2\n", want: "corretto-17.0.21.1.2", config: "PINNED=1\nFIXED=\n"},
		"old notation":                 {file: "1.8\n", want: "8.0.514+1", config: "PINNED=1\n"},
		"jenv notation":                {file: "openjdk64-11.0.2\n", want: "11.0.33+1", config: "PINNED=1\n"},
		"unavailable patch":            {file: "temurin-17.0.99\n", want: "temurin-17.0.21+2", config: "PINNED=1\n"},
		"patch in system.properties":   {files: map[string]string{"system.properties": "java.runtime.version=17.0.9\n"}, want: "17.0.9+9", config: "PINNED=1\n"},
		"system.properties":            {files: map[string]string{"system.properties": "java.runtime.version=17\n"}, want: "17.0.21+2", config: "PINNED=1\n"},
		"old system.properties":        {files: map[string]string{"system.properties": "java.runtime.version = 1.8\n"}, want: "8.0.514+1", config: "PINNED=1\n"},
		"system.properties of Maven":   {files: map[string]string{"system.properties": "maven.version=3.9.9\n"}, want: "21.0.13+1.0.LTS", config: "PINNED=\n"},
		"file before the last build":   {info: resolved("25.0.5+1.0.LTS", "previous installed version"), file: "17.0.9+9", want: "17.0.9+9", config: "PINNED=1\n"},
		"last build":                   {info: resolved("17.0.9+9", "previous installed version"), want: "17.0.9+9", config: "PINNED=\n"},
		"railpack.json":                {info: resolved("17.0.21+2", "custom config"), want: "17.0.21+2", config: "PINNED=1\n"},
		"app variable before the file": {info: resolved("25.0.5+1.0.LTS", jdkVersion), file: "17.0.9+9", vars: []Var{{Name: jdkVersion, Value: "25"}}, want: "25.0.5+1.0.LTS", config: "PINNED=1\nFIXED=1\n"},
		"secret is not a setting":      {file: "17.0.9+9", vars: []Var{{Name: jdkVersion, Secret: true, File: "/dev/null"}}, want: "17.0.9+9", config: "PINNED=1\nFIXED=\n"},
		"old Gradle":                   {files: gradleWrapper("7.6.4"), want: "17.0.21+2", config: "PINNED=\n"},
		"old Gradle and a file":        {files: gradleWrapper("7.6.4"), file: "21.0.13+1.0.LTS", want: "21.0.13+1.0.LTS", config: "PINNED=1\n"},
	} {
		f := &fakeDocker{detect: []step{javaDetected(cmp.Or(tc.info, infoJava), tc.file)}}
		opts := newBuild(t, f)
		opts.Vars = tc.vars
		if strings.Contains(tc.info, previousVersion) {
			opts.Previous = map[string]string{"java": "17.0.9+9"}
		}
		writeFiles(t, opts.Source, tc.files)
		if _, err := Build(t.Context(), f, opts); err != nil {
			t.Fatal(err)
		}
		plan, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
		config, _ := json.Marshal(tc.config)
		if strings.Count(string(plan), `"MISE_JAVA_VERSION":"`+tc.want+`"`) != 3 || !strings.Contains(string(plan), strings.Trim(string(config), `"`)) {
			t.Errorf("%s: plan = %s, want JDK %s with %q", name, plan, tc.want, tc.config)
		}
	}
}

// 요구 2: 저장소가 적은 버전을 그대로 쓰고, 그 버전이 없으면 같은 주 버전의 최신을 쓰며 로그에 알린다.
func TestFindJDK(t *testing.T) {
	list := jdkList + "17.0.90+1\n8.0.292+10\n21.0.5+11.0.LTS\n"
	for version, want := range map[string]struct {
		found string
		exact bool
	}{
		"17.0.9+9": {"17.0.9+9", true}, "17.0.9": {"17.0.9+9", true}, "temurin-17.0.9": {"temurin-17.0.9+9", true}, "8": {"8.0.292+10", true},
		"1.8.0_292": {"8.0.292+10", true}, "1.8.0_292-b10": {"8.0.292+10", true}, "openjdk64-1.8.0.292": {"8.0.292+10", true},
		"21.0.5+11-LTS": {"21.0.5+11.0.LTS", true}, "17.0.10": {"17.0.90+1", false}, "corretto-17.0.99": {"corretto-17.0.21.1.2", false},
		"99": {"", false}, "$(id)": {"", false},
	} {
		if found, exact := findJDK(list, version); found != want.found || exact != want.exact {
			t.Errorf("findJDK(%q) = %q, %v; want %q, %v", version, found, exact, want.found, want.exact)
		}
	}
	for version, logged := range map[string]bool{"17.0.9": false, "17.0.10": true} {
		f := &fakeDocker{detect: []step{javaDetected(infoJava, version)}}
		if _, err := Build(t.Context(), f, newBuild(t, f)); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(f.log.String(), "JDK "+version+" is not available. Using 17.0.21+2."); got != logged {
			t.Errorf("JDK %s: logs = %q, want a notice %v", version, f.log.String(), logged)
		}
	}
}

// 요구 2: Gradle이 기본 JDK에서 돌지 못하면 돌 수 있는 LTS를 준비한다.
func TestGradleJDK(t *testing.T) {
	for version, want := range map[string]int{"4.10.3": 8, "6.9": 11, "7.2": 11, "7.6.4": 17, "8.4": 17, "8.5": 21, "9.1.0": 21, "": 21} {
		dir := t.TempDir()
		if version != "" {
			writeFiles(t, dir, gradleWrapper(version))
		}
		if got := gradleJDK(dir); got != want {
			t.Errorf("Gradle %q runs on JDK %d, want %d", version, got, want)
		}
	}
}

// javaTools는 빌더에 있는 java, mise, gradlew, mvn을 흉내 낸다. Gradle과 Maven은 answer를 답으로 적고, 비었거나
// Gradle이 cannot에 적은 주 버전의 JDK에서 돌면 실패한다.
type javaTools struct {
	t        *testing.T
	dir, app string
	env      []string
}

func newJavaTools(t *testing.T, base, config, answer, broken, cannot string) *javaTools {
	t.Helper()
	dir := t.TempDir()
	const fakeJDK = `mkdir -p "$root/$v/bin"; n=${v##*-}; n=${n%%.*}
printf '#!/bin/sh\necho "    java.home = %s"\necho "    java.specification.version = %s"\necho "    java.runtime.version = %s"\n' "$root/$v" "$n" "$v" >"$root/$v/bin/java"
chmod +x "$root/$v/bin/java"
`
	const ask = `
case "$*" in *ask.gradle*|*effective-pom*) echo "asked with ${JAVA_HOME##*/}" >>"$ROOT/log"; [ -n "$ANSWER" ] || exit 1; printf '%s\n' "$ANSWER" >"$LIFTOFF_JAVA_DIR/answer"; exit;; esac
echo "built with $(basename "$(dirname "$(dirname "$(command -v java)")")") ${ASDF_DATA_DIR:-}" >>"$ROOT/log"
`
	const gradlew = `
[ "$*" != --stop ] || exit 0
n=${JAVA_HOME##*/}; n=${n##*-}
case " ${CANNOT:-none} " in *" ${n%%.*} "*) echo "failed with ${JAVA_HOME##*/}" >>"$ROOT/log"; exit 1;; esac
case "$*" in *ask.gradle*) ;; *help) exit 0;; esac
`
	writeFiles(t, dir, map[string]string{
		"java/config": config, "java/jdks": "", "java/jres": "", "java/java.sh": javaScript, "java/ask.gradle": "", "app/gradlew": gradlew + ask, "bin/mvn": "#!/bin/sh" + ask,
		"bin/mise": "#!/bin/sh\nroot=$ROOT/installs/java v=${2#java@}\ncase $1 in where) echo \"$root/$v\"; exit;; esac\n[ \"$v\" != \"$BROKEN\" ] || exit 1\n" + fakeJDK,
	})
	var jdks strings.Builder
	for name, version := range newestJDKs(jdkList) {
		fmt.Fprintf(&jdks, "%s %s\n", name, version)
	}
	writeFiles(t, dir, map[string]string{"java/jdks": jdks.String()})
	for _, tool := range []string{"mise", "mvn"} {
		if err := os.Chmod(filepath.Join(dir, "bin", tool), 0o700); err != nil { // #nosec G302 -- 시험이 실행한다.
			t.Fatal(err)
		}
	}
	tools := &javaTools{t: t, dir: dir, app: filepath.Join(dir, "app"), env: append(os.Environ(), "ROOT="+dir, "ANSWER="+answer, "BROKEN="+broken, "CANNOT="+cannot,
		"LIFTOFF_JAVA_DIR="+filepath.Join(dir, "java"), "JAVA_HOME=", "PATH="+filepath.Join(dir, "installs/java", base, "bin")+":"+filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))}
	if out, err := tools.run("mise", "install", "java@"+base); err != nil {
		t.Fatalf("install the first JDK: %v\n%s", err, out)
	}
	return tools
}

func (j *javaTools) run(args ...string) (string, error) {
	path := args[0]
	if path == "mise" {
		path = filepath.Join(j.dir, "bin", "mise")
	}
	cmd := exec.Command(path, args[1:]...)
	cmd.Dir, cmd.Env = j.app, j.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (j *javaTools) script(args ...string) (string, error) {
	return j.run(append([]string{"sh", filepath.Join(j.dir, "java", "java.sh")}, args...)...)
}

func (j *javaTools) read(name string) string {
	data, _ := os.ReadFile(filepath.Join(j.dir, name))
	return strings.TrimSpace(string(data))
}

// 요구 2: 빌드 도구가 답한 JDK를 갖춰 빌드하고, 요구한 것 가운데 가장 새것으로 앱을 띄운다. 기본 JDK로 되는 최소 버전이면 기본 JDK다.
// 묻거나 설치하지 못해도 빌드는 기본 JDK로 이어진다.
func TestJavaScript(t *testing.T) {
	const (
		gradle, maven = "GRADLE_JDK=21\nMAVEN=\n", "GRADLE_JDK=21\nMAVEN=mvn\n"
		free, pinned  = "PINNED=\nFIXED=\n", "PINNED=1\nFIXED=\n"
		fixed         = "PINNED=1\nFIXED=1\n"
		jdk17, jdk21  = "17.0.21+2", "21.0.13+1.0.LTS"
		jdk25         = "25.0.5+1.0.LTS"
	)
	gradle84 := strings.Replace(gradle, "21", "17", 1)
	for name, tc := range map[string]struct {
		base, config, answer, broken string
		cannot                       string // Gradle이 돌지 못하는 JDK
		builds, runs, records        string // 빌드하고 띄울 JDK와 이어 쓸 버전
	}{
		"no requirement":                  {base: jdk21, config: gradle + free, answer: "release 21", builds: jdk21, runs: jdk21},
		"toolchain":                       {base: jdk21, config: gradle + free, answer: "missing 17 any vendor", builds: jdk21, runs: jdk17, records: jdk17},
		"vendor":                          {base: jdk21, config: gradle + free, answer: "missing 17 Amazon Corretto", builds: jdk21, runs: "corretto-17.0.21.1.2", records: "corretto-17.0.21.1.2"},
		"unknown vendor":                  {base: jdk21, config: gradle + free, answer: "missing 17 vendor matching('acme')", builds: jdk21, runs: jdk17, records: jdk17},
		"newest of toolchains":            {base: jdk21, config: gradle + free, answer: "missing 11 any\nmissing 25 any\nmissing 8 any", builds: jdk21, runs: jdk25, records: jdk25},
		"minimum newer than the default":  {base: jdk21, config: gradle + free, answer: "release 0\nrelease 25", builds: jdk25, runs: jdk25, records: jdk25},
		"minimum newer than the last":     {base: jdk17, config: gradle + free, answer: "release 21", builds: jdk21, runs: jdk21, records: jdk21},
		"minimum Gradle cannot run on":    {base: jdk21, config: gradle + free, answer: "release 25", cannot: "25", builds: jdk21, runs: jdk21},
		"minimum above the usual JDK":     {base: jdk17, config: gradle84 + free, answer: "release 21", builds: jdk21, runs: jdk21, records: jdk21},
		"last JDK Gradle cannot run on":   {base: jdk25, config: gradle + free, answer: "missing 25 any", cannot: "25", builds: jdk21, runs: jdk25},
		"file Gradle cannot run on":       {base: jdk25, config: gradle + pinned, answer: "release 0", cannot: "25", builds: jdk21, runs: jdk25},
		"file older than Gradle runs on":  {base: "11.0.33+1", config: gradle + pinned, answer: "release 21", cannot: "11", builds: jdk21, runs: "11.0.33+1"},
		"file older than the toolchain":   {base: jdk21, config: gradle + pinned, answer: "missing 25 any", builds: jdk21, runs: jdk25, records: jdk25},
		"file newer than the toolchain":   {base: jdk25, config: gradle + pinned, answer: "missing 17 any", builds: jdk25, runs: jdk25},
		"app variable":                    {base: jdk21, config: gradle + fixed, answer: "missing 25 any\nrelease 25", builds: jdk21, runs: jdk21},
		"Gradle does not answer":          {base: jdk21, config: gradle + free, builds: jdk21, runs: jdk21},
		"old JDK does not answer":         {base: jdk17, config: gradle + free, builds: jdk17, runs: jdk17},
		"toolchain that cannot install":   {base: jdk21, config: gradle + free, answer: "missing 25 any", broken: jdk25, builds: jdk21, runs: jdk21},
		"JDK that does not exist":         {base: jdk21, config: gradle + free, answer: "missing 99 any", builds: jdk21, runs: jdk21},
		"Maven release":                   {base: jdk21, config: maven + free, answer: "<release>25</release>", builds: jdk25, runs: jdk25, records: jdk25},
		"Maven target with spaces":        {base: jdk21, config: maven + free, answer: "<target> 25 </target>", builds: jdk25, runs: jdk25, records: jdk25},
		"Maven properties of two modules": {base: jdk21, config: maven + free, answer: "<maven.compiler.release>17</maven.compiler.release>\n<maven.compiler.source>25</maven.compiler.source>", builds: jdk25, runs: jdk25, records: jdk25},
		"Maven Kotlin":                    {base: jdk21, config: maven + free, answer: "<jvmTarget>25</jvmTarget>", builds: jdk25, runs: jdk25, records: jdk25},
		"old Maven target":                {base: jdk21, config: maven + free, answer: "<source>1.8</source><target>1.8</target>", builds: jdk21, runs: jdk21},
		"Maven file older than the pom":   {base: jdk17, config: maven + pinned, answer: "<release>25</release>", builds: jdk25, runs: jdk25, records: jdk25},
		"Maven app variable":              {base: jdk21, config: maven + fixed, answer: "<release>25</release>", builds: jdk21, runs: jdk21},
		"Maven does not answer":           {base: jdk21, config: maven + free, builds: jdk21, runs: jdk21},
	} {
		// 갓 쓴 실행 파일을 함께 도는 시험의 fork가 열어 두면 실행되지 않으므로 차례로 돌린다.
		t.Run(name, func(t *testing.T) {
			j := newJavaTools(t, tc.base, tc.config, tc.answer, tc.broken, tc.cannot)
			command := []string{"build", "sh", "./gradlew", "build"}
			if strings.Contains(tc.config, "MAVEN=mvn") {
				command = []string{"build", "mvn", "install"}
			}
			for range 2 { // 두 번째 명령은 다시 묻지 않는다.
				if out, err := j.script(command...); err != nil {
					t.Fatalf("build: %v\n%s", err, out)
				}
			}
			asked := strings.Count(j.read("log"), "asked with")
			out, err := j.script("finish")
			if err != nil {
				t.Fatalf("finish: %v\n%s", err, out)
			}
			if got := strings.Count(j.read("log"), "built with "+tc.builds); got != 2 || asked > 2 || tc.answer != "" && asked != 1 {
				t.Errorf("tools ran:\n%s\nwant two builds with %s", j.read("log"), tc.builds)
			}
			copied := j.read("app/.liftoff/java/bin/java")
			if !strings.Contains(out, "Runtime JDK: "+tc.runs+"\n") || (copied != "") != (tc.runs != tc.base) || !strings.Contains(copied, strings.TrimPrefix(tc.runs, tc.base)) {
				t.Errorf("the app runs on %q with the copied JDK %q, want %s", out, copied, tc.runs)
			}
			if got := j.read("app/" + runtimeJDKFile); got != tc.records {
				t.Errorf("recorded %q, want %q", got, tc.records)
			}
		})
	}
}

// 시작한 JDK와 다른 JDK로 띄우면 같은 버전의 JRE를 넣는다. JRE가 없거나 설치하지 못하면 JDK를 넣는다. 이어 쓸 버전은 어느 쪽이든 JDK다.
func TestJavaScriptCopiesJRE(t *testing.T) {
	const jdk, jre = "17.0.21+2", "temurin-jre-17.0.21+2"
	for name, tc := range map[string]struct{ jres, broken, want string }{
		"JRE":                 {jres: "11.0.33+1 temurin-jre-11.0.33+1\n" + jdk + " " + jre + "\n", want: jre},
		"no JRE":              {jres: "11.0.33+1 temurin-jre-11.0.33+1\n", want: jdk},
		"cannot be installed": {jres: jdk + " " + jre + "\n", broken: jre, want: jdk},
	} {
		j := newJavaTools(t, "21.0.13+1.0.LTS", "GRADLE_JDK=21\nMAVEN=\nPINNED=\nFIXED=\n", "missing 17 any", tc.broken, "")
		writeFiles(t, j.dir, map[string]string{"java/jres": tc.jres})
		for _, args := range [][]string{{"build", "sh", "./gradlew", "build"}, {"finish"}} {
			if out, err := j.script(args...); err != nil {
				t.Fatalf("%s: %v: %v\n%s", name, args, err, out)
			}
		}
		if copied := j.read("app/.liftoff/java/bin/java"); !strings.Contains(copied, "java.runtime.version = "+tc.want+`"`) || j.read("app/"+runtimeJDKFile) != jdk {
			t.Errorf("%s: copied %s and recorded %q, want %s recorded as %s", name, copied, j.read("app/"+runtimeJDKFile), tc.want, jdk)
		}
	}
}

// 요구 2: 빌드 도구가 말하지 않아도 배포할 클래스가 더 새 JDK로 컴파일됐으면 그 JDK로 띄운다. 앱의 변수로 정했으면 이유를 알리고 실패한다.
func TestJavaScriptChecksClasses(t *testing.T) {
	if _, err := exec.LookPath("unzip"); err != nil {
		t.Skip("unzip is not installed")
	}
	const manifest = "Manifest-Version: 1.0\r\nMain-Class: com.example.Main\r\n"
	for name, tc := range map[string]struct {
		fixed, broken string
		class         byte
		want          string
	}{
		"same version":        {class: 21, want: "Runtime JDK: 21.0.13+1.0.LTS"},
		"older":               {class: 8, want: "Runtime JDK: 21.0.13+1.0.LTS"},
		"newer":               {class: 25, want: "Runtime JDK: 25.0.5+1.0.LTS"},
		"newer than the app":  {fixed: "1", class: 25, want: "The app is compiled for release version 25, but it would run on Java 21."},
		"cannot be installed": {broken: "25.0.5+1.0.LTS", class: 25, want: "The app is compiled for release version 25, but it would run on Java 21."},
	} {
		j := newJavaTools(t, "21.0.13+1.0.LTS", "FIXED="+tc.fixed+"\n", "", tc.broken, "")
		writeJAR(t, filepath.Join(j.app, "target/app.jar"), manifest, 1, "com/example/Main.class", "\xca\xfe\xba\xbe\x00\x00\x00"+string([]byte{tc.class + 44}))
		writeFiles(t, j.app, map[string]string{".liftoff-start-jar": "target/app.jar\n"})
		out, err := j.script("finish")
		if !strings.Contains(out, tc.want) || (err != nil) != strings.HasPrefix(tc.want, "The app") {
			t.Errorf("%s: finish = %v, %s; want %q", name, err, out, tc.want)
		}
	}
}

// 기준 9: 고를 JDK의 목록은 Liftoff가 정해 받아 오는 것이라, 받지 못하면 다시 시도하고 끝내 안 되면 Liftoff의 실패다.
// JDK를 설치하지 못한 것은 다른 언어의 설치 실패처럼 빌드 실패다(요구 7).
func TestJDKDownloadFailures(t *testing.T) {
	const install = "#13 mise ERROR HTTP status client error (404 Not Found)\nERROR: failed to build: failed to solve: process \"mise install\" did not complete successfully: exit code: 1"
	missing := detected("0", infoJava)
	for name, tc := range map[string]struct {
		detect, image []step
		code          deploy.ReasonCode
		detects       int
	}{
		"list unreachable":  {detect: []step{missing}, code: deploy.Liftoff, detects: 5},
		"list comes back":   {detect: []step{missing, javaDetected(infoJava, "")}, detects: 2},
		"JDK not installed": {detect: []step{javaDetected(infoJava, "")}, image: []step{built(install)}, code: deploy.BuildFailed, detects: 1},
	} {
		f := &fakeDocker{detect: tc.detect, image: tc.image}
		_, err := Build(t.Context(), f, newBuild(t, f))
		var code deploy.ReasonCode
		var failure *deploy.Failure
		if errors.As(err, &failure) {
			code = failure.Code
		}
		if code != tc.code || (err != nil) != (tc.code != "") || count(f.calls, "detect") != tc.detects {
			t.Errorf("%s: Build = %v after %q, want code %q after %d detections", name, err, f.calls, tc.code, tc.detects)
		}
	}
}

// 요구 8: 이어 쓰던 JDK와 짝인 JRE의 설치 파일이 없어졌으면 버전을 다시 골라 한 번 더 빌드한다.
func TestBuildReplacesJDKWithoutItsJRE(t *testing.T) {
	const gone = "1.2 core:java@temurin-jre-17.0.21+2: HTTP status client error (404 Not Found) for url (https://github.com/adoptium)\n" +
		"ERROR: failed to build: failed to solve: process \"mise install\" did not complete successfully: exit code: 1"
	last := strings.NewReplacer("21.0.13+1.0.LTS", "17.0.21+2", "railpack default", previousVersion).Replace(infoJava)
	f := &fakeDocker{detect: []step{javaDetected(last, ""), javaDetected(infoJava, "")}, image: []step{built(gone), {}}}
	opts := newBuild(t, f)
	opts.Previous = map[string]string{"java": "17.0.21+2"}
	packages, err := Build(t.Context(), f, opts)
	if err != nil || packages["java"] != "21.0.13+1.0.LTS" || count(f.calls, "image") != 2 {
		t.Errorf("Build = %v, %v after %q; want a second build with the default JDK", packages, err, f.calls)
	}
}

// 요구 8: 고친 것 없이 다시 빌드하면 Gradle에 맞춰 고른 JDK와 배포사를 그대로 쓴다.
func TestSameSourceKeepsJDK(t *testing.T) {
	for name, tc := range map[string]struct {
		files   map[string]string
		runtime string
		want    string
	}{
		"JDK for an old Gradle":  {gradleWrapper("7.6.4"), "", "17.0.21+2"},
		"toolchain of a vendor":  {gradleWrapper("8.14.3"), "corretto-17.0.21.1.2\n", "corretto-17.0.21.1.2"},
		"JDK Gradle downloaded":  {gradleWrapper("8.14.3"), "17.0.9+9\n", "17.0.9+9"},
		"Java 8 Gradle provides": {gradleWrapper("8.14.3"), "1.8.0_482-b08\n", "8.0.482+8"},
	} {
		first := &fakeDocker{detect: []step{javaDetected(infoJava, "")}, jdk: []step{{files: map[string]string{runtimeJDKFile: tc.runtime}}}}
		opts := newBuild(t, first)
		writeFiles(t, opts.Source, tc.files)
		previous, err := Build(t.Context(), first, opts)
		if err != nil || previous["java"] != tc.want {
			t.Fatalf("%s: first Build = %v, %v; want Java %s", name, previous, err, tc.want)
		}
		second := &fakeDocker{detect: []step{javaDetected(strings.Replace(infoJava, "railpack default", previousVersion, 1), "")}}
		opts = newBuild(t, second)
		opts.Previous = previous
		writeFiles(t, opts.Source, tc.files)
		again, err := Build(t.Context(), second, opts)
		plan, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
		if err != nil || again["java"] != tc.want || strings.Count(string(plan), `"MISE_JAVA_VERSION":"`+tc.want+`"`) != 3 {
			t.Errorf("%s: second Build = %v, %v with %s; want Java %s", name, again, err, plan, tc.want)
		}
	}
}

// 요구 8: 앱을 띄운 JDK의 버전을 이어 쓴다. 시작한 JDK로 띄웠거나 읽지 못했으면 시작한 JDK의 버전이다.
func TestBuildRecordsRuntimeJDK(t *testing.T) {
	for name, tc := range map[string]struct {
		jdk  step
		want string
	}{
		"another JDK":     {step{files: map[string]string{runtimeJDKFile: "25.0.5+1.0.LTS\n"}}, "25.0.5+1.0.LTS"},
		"default JDK":     {step{files: map[string]string{runtimeJDKFile: ""}}, "21.0.13+1.0.LTS"},
		"not a version":   {step{files: map[string]string{runtimeJDKFile: "$(id)\n"}}, "21.0.13+1.0.LTS"},
		"cannot be found": {built("not found"), "21.0.13+1.0.LTS"},
	} {
		f := &fakeDocker{detect: []step{javaDetected(infoJava, "")}, jdk: []step{tc.jdk}}
		got, err := Build(t.Context(), f, newBuild(t, f))
		if err != nil || got["java"] != tc.want {
			t.Errorf("%s: Build = %v, %v; want Java %s", name, got, err, tc.want)
		}
	}
}

// writeJAR의 extra는 더 넣을 파일의 이름과 내용이다.
func writeJAR(t *testing.T, path, manifest string, size int, extra ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z := zip.NewWriter(file)
	files := map[string]string{"META-INF/MANIFEST.MF": manifest, "data": ""}
	for i := 0; i < len(extra); i += 2 {
		files[extra[i]] = extra[i+1]
	}
	for name, content := range files {
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if name == "data" {
			content = strings.Repeat("x", size)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
}

// 기준 1: Maven과 Gradle에서 같은 규칙으로, Main-Class가 있는 JAR 가운데 얕은 모듈, 이름순, 큰 파일 순서로 고른다.
func TestStartJAR(t *testing.T) {
	if _, err := exec.LookPath("unzip"); err != nil {
		t.Skip("unzip is not installed")
	}
	const library, runnable = "Manifest-Version: 1.0\r\n", "Manifest-Version: 1.0\r\nMain-Class: Main\r\n"
	for _, output := range []string{"target", "build/libs"} {
		for name, tc := range map[string]struct {
			jars map[string]string // 모듈과 이름 → 매니페스트
			want string
		}{
			"one module":              {map[string]string{"./demo.jar": runnable, "./demo-plain.jar": library}, "./demo.jar"},
			"library and app modules": {map[string]string{"core/core.jar": library, "server/server.jar": runnable}, "server/server.jar"},
			"empty root JAR":          {map[string]string{"./demo.jar": library, "web/web.jar": runnable}, "web/web.jar"},
			"module in a folder":      {map[string]string{"libs/core/core.jar": library, "services/my api/api.jar": runnable}, "services/my api/api.jar"},
			"two apps":                {map[string]string{"beta/beta.jar": runnable, "alpha/alpha.jar": runnable}, "alpha/alpha.jar"},
			"app above another":       {map[string]string{"a/b/tool.jar": runnable, "server/server.jar": runnable}, "server/server.jar"},
			"shaded JAR":              {map[string]string{"./original-web.jar": runnable, "./web.jar": runnable}, "./web.jar"},
			"nothing runnable":        {map[string]string{"./demo.jar": library}, ""},
		} {
			dir := t.TempDir()
			place := func(jar string) string { return filepath.Join(filepath.Dir(jar), output, filepath.Base(jar)) }
			for jar, manifest := range tc.jars {
				size := 1000
				if strings.HasPrefix(filepath.Base(jar), "original-") {
					size = 10
				}
				writeJAR(t, filepath.Join(dir, place(jar)), manifest, size)
			}
			writeJAR(t, filepath.Join(dir, "gradle/wrapper/gradle-wrapper.jar"), runnable, 1)
			cmd := exec.Command("sh", "-c", startJARScript)
			cmd.Dir = dir
			temp := t.TempDir()
			cmd.Env = append(os.Environ(), "TMPDIR="+temp)
			out, err := cmd.CombinedOutput()
			if left, _ := os.ReadDir(temp); len(left) != 0 {
				t.Errorf("%s in %s: left %v", name, output, left)
			}
			if tc.want == "" {
				if err == nil || !strings.Contains(string(out), noExecutableJAR) {
					t.Errorf("%s in %s: %v, %s; want a failure that says %q", name, output, err, out, noExecutableJAR)
				}
				continue
			}
			got, _ := os.ReadFile(filepath.Join(dir, ".liftoff-start-jar"))
			if want := place(tc.want); err != nil || strings.TrimSpace(string(got)) != want || !strings.Contains(string(out), "Start JAR: "+want) {
				t.Errorf("%s in %s: chose %q, %v, want %q\n%s", name, output, got, err, want, out)
			}
			for jar, manifest := range tc.jars {
				if manifest == runnable && !strings.Contains(string(out), place(jar)) {
					t.Errorf("%s in %s: the log does not show %s:\n%s", name, output, jar, out)
				}
			}
		}
	}
}

// 기준 1·6: Railpack이 정한 시작 명령만 고른 JAR로 바꾸고 사용자가 정한 것은 그대로 둔다. 모든 모듈은 늘 이미지에 들어간다.
func TestJavaPlan(t *testing.T) {
	const chosen = `$JAVA_OPTS -jar "$(cat .liftoff-start-jar)"`
	for start, want := range map[string]string{
		"java  $JAVA_OPTS -jar target/*jar":                                                   "java -Dserver.port=$PORT " + chosen,
		"java $JAVA_OPTS -jar target/*jar":                                                    "java -Dserver.port=$PORT " + chosen,
		"java -Dserver.port=$PORT $JAVA_OPTS -jar target/*jar":                                "java -Dserver.port=$PORT " + chosen,
		"java -Dswarm.http.port=$PORT $JAVA_OPTS -jar target/*jar":                            "java -Dswarm.http.port=$PORT " + chosen,
		"java $JAVA_OPTS -jar  $(ls -1 */build/libs/*jar | grep -v plain)":                    "java -Dserver.port=$PORT " + chosen,
		"java $JAVA_OPTS -jar -Dserver.port=$PORT $(ls -1 */build/libs/*jar | grep -v plain)": "java -Dserver.port=$PORT " + chosen,
		"java -jar server/target/server.jar":                                                  "java -jar server/target/server.jar",
	} {
		f := &fakeDocker{detect: []step{javaDetected(infoJava, "")}}
		quoted, _ := json.Marshal(start)
		f.detect[0].files["plan.json"] = fmt.Sprintf(`{"deploy":{"startCommand":%s,"inputs":[{"step":"build","include":["target/."]}]},"steps":[{"name":"build","commands":[{"cmd":"mvn install"}]}]}`, quoted)
		opts := newBuild(t, f)
		if _, err := Build(t.Context(), f, opts); err != nil {
			t.Fatal(err)
		}
		var plan struct {
			Deploy struct {
				StartCommand string
				Inputs       []struct{ Include []string }
				Paths        []string
			}
			Steps []struct{ Commands []struct{ Cmd string } }
		}
		data, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
		if err := json.Unmarshal(data, &plan); err != nil {
			t.Fatal(err)
		}
		var commands []string
		for _, c := range plan.Steps[0].Commands {
			if c.Cmd != "" {
				commands = append(commands, c.Cmd)
			}
		}
		wantCommands := []string{"sh /liftoff/java/java.sh build mvn install", "sh /liftoff/start-jar.sh", "sh /liftoff/java/java.sh finish"}
		if start == want {
			wantCommands = slices.Delete(wantCommands, 1, 2)
		}
		if plan.Deploy.StartCommand != want || plan.Deploy.Inputs[0].Include[0] != "." || !slices.Equal(commands, wantCommands) || plan.Deploy.Paths[0] != "/app/.liftoff/java/bin" {
			t.Errorf("%q becomes %+v, want start command %q with every module", start, plan, want)
		}
	}
}

// 만들어 둔 앱만 실행하는 Java 앱은 JDK로 빌드하고 같은 배포사와 버전의 JRE로 띄운다. 명령에 빌드 도구가 필요할 수 있거나,
// JRE가 없거나, 앱의 변수로 JDK를 정했으면 JDK로 띄운다.
func TestJavaRunsOnJRE(t *testing.T) {
	const jar = "java -jar server.jar"
	for name, tc := range map[string]struct {
		start, file, fixed, builds, runs string
		layer                            string // railpack.json의 deploy.inputs로 정한 언어 층
	}{
		"Temurin":            {start: jar, file: "temurin-17.0.21+2", builds: "temurin-17.0.21+2", runs: "temurin-jre-17.0.21+2"},
		"no vendor":          {start: jar, file: "17.0.21", builds: "17.0.21+2", runs: "temurin-jre-17.0.21+2"},
		"Railpack's command": {start: "java $JAVA_OPTS -jar target/*jar", file: "17", builds: "17.0.21+2", runs: "temurin-jre-17.0.21+2"},
		"exec":               {start: "exec " + jar, file: "17", builds: "17.0.21+2", runs: "temurin-jre-17.0.21+2"},
		"Semeru":             {start: jar, file: "semeru-openj9-17", builds: "semeru-openj9-17.0.21.10", runs: "semeru-jre-openj9-17.0.21.10"},
		"source file":        {start: "java -cp lib Main.java", file: "17", builds: "17.0.21+2", runs: "17.0.21+2"},
		"second line":        {start: jar + `\n./gradlew run`, file: "17", builds: "17.0.21+2", runs: "17.0.21+2"},
		"JDK of the build":   {start: jar, file: "17", layer: "packages:mise", builds: "17.0.21+2", runs: "17.0.21+2"},
		"vendor without JRE": {start: jar, file: "corretto-17", builds: "corretto-17.0.21.1.2", runs: "corretto-17.0.21.1.2"},
		"patch without JRE":  {start: jar, file: "17.0.9", builds: "17.0.9+9", runs: "17.0.9+9"},
		"build tool":         {start: "./gradlew bootRun", file: "17", builds: "17.0.21+2", runs: "17.0.21+2"},
		"app variable":       {start: jar, fixed: "17", builds: "17.0.21+2", runs: "17.0.21+2"},
	} {
		info := infoJava
		if tc.fixed != "" {
			info = strings.Replace(info, "21.0.13+1.0.LTS", tc.builds, 1)
		}
		f := &fakeDocker{detect: []step{javaDetected(info, tc.file)}}
		f.detect[0].files["plan.json"] = strings.Replace(f.detect[0].files["plan.json"], `"x"`, `"`+tc.start+`"`, 1)
		if tc.layer != "" { // Railpack은 쓰지 않는 실행 단계를 계획에서 뺀다.
			f.detect[0].files["plan.json"] = strings.NewReplacer(`,{"name":"packages:mise:runtime"}`, "", "packages:mise:runtime", tc.layer).Replace(f.detect[0].files["plan.json"])
		}
		opts := newBuild(t, f)
		if tc.fixed != "" {
			opts.Vars = []Var{{Name: jdkVersion, Value: tc.fixed}}
		}
		packages, err := Build(t.Context(), f, opts)
		if err != nil {
			t.Fatal(err)
		}
		type variables struct {
			Name      string
			Variables map[string]string
		}
		var plan struct {
			Deploy variables
			Steps  []variables
		}
		data, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
		if err := json.Unmarshal(data, &plan); err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, s := range plan.Steps {
			got[s.Name] = s.Variables["MISE_JAVA_VERSION"]
		}
		// 실행할 때의 변수를 정하지 않으면 build 단계의 것이 남는다.
		runs := cmp.Or(plan.Deploy.Variables["MISE_JAVA_VERSION"], got["build"])
		want := map[string]string{"packages:mise": tc.builds, "build": tc.builds, "packages:mise:runtime": tc.runs}
		if tc.layer != "" {
			delete(want, "packages:mise:runtime")
		}
		if !maps.Equal(got, want) || runs != tc.runs || packages["java"] != tc.builds {
			t.Errorf("%s: steps use %v, the app runs on %q and %v is recorded; want %v and %s", name, got, runs, packages, want, tc.runs)
		}
	}
}
