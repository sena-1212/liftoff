package autobuild

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 기준 1: 프로젝트가 요구하는 JDK로 컴파일하고 실행하며, Gradle이 그 JDK에서 돌 수 없으면 돌 수 있는 JDK를 함께 쓴다.
// Gradle과 JDK의 짝은 Gradle 문서의 호환표에서 가져왔다.
func TestProjectJDKs(t *testing.T) {
	for _, tc := range []struct {
		gradle, build string
		want          jdks
	}{
		{"10.0", "jvmToolchain(17)", jdks{main: 17, others: []int{21}, gradle: 21}},
		{"9.9.4", "", jdks{}},
		{"9.9.4", "jvmToolchain(17)", jdks{main: 17}},
		{"9.9.4", "jvmToolchain(25)", jdks{main: 25}},
		{"9.9.4", "jvmToolchain(11)", jdks{main: 11, others: []int{21}, gradle: 21}},
		{"9.9.4", "jvmToolchain(8)\njvmToolchain(21)", jdks{main: 21, others: []int{8}}},
		{"9.9.4", "jvmToolchain(11)\njvmToolchain(8)", jdks{main: 11, others: []int{8, 21}, gradle: 21}},
		{"8.14.3", "jvmToolchain(25)", jdks{main: 25, others: []int{21}, gradle: 21}},
		{"8.14.3", "jvmToolchain(11)", jdks{main: 11}},
		{"8.4", "", jdks{main: 17}},
		{"7.6.4", "jvmToolchain(21)", jdks{main: 21, others: []int{17}, gradle: 17}},
		{"6.9", "", jdks{main: 11}},
	} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"gradlew": "", "build.gradle.kts": tc.build,
			"gradle/wrapper/gradle-wrapper.properties": `distributionUrl=https\://services.gradle.org/distributions/gradle-` + tc.gradle + "-bin.zip\n"})
		if got := projectJDKs(dir, "", jdkNeeds{}); fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("Gradle %s with %q: JDKs = %+v, want %+v", tc.gradle, tc.build, got, tc.want)
		}
	}
}

// 요구 2: JDK를 적는 흔한 표기를 읽는다. 여럿이면 가장 새것이다.
// 최소 버전만 적은 프로젝트는 기본 JDK(21)로 되면 그것을 쓴다(main이 0).
func TestReadsDeclaredJDK(t *testing.T) {
	const wrapper = `distributionUrl=https\://services.gradle.org/distributions/gradle-9.9.4-bin.zip`
	property := func(name, v string) string { return "<properties><" + name + ">" + v + "</" + name + "></properties>" }
	for name, tc := range map[string]struct {
		file, content string
		main          int
	}{
		"Spring":                          {"pom.xml", property("java.version", "25"), 25},
		"compiler release":                {"pom.xml", property("maven.compiler.release", "25"), 25},
		"compiler source":                 {"pom.xml", property("maven.compiler.source", "25"), 25},
		"compiler target":                 {"pom.xml", property("maven.compiler.target", " 25 "), 25},
		"old compiler target":             {"pom.xml", property("maven.compiler.target", "1.8"), 0},
		"older than the default":          {"pom.xml", property("maven.compiler.release", "17"), 0},
		"Maven property reference":        {"pom.xml", property("maven.compiler.release", "${jdk}"), 0},
		"toolchain":                       {"build.gradle.kts", "java { toolchain { languageVersion = JavaLanguageVersion.of(17) } }", 17},
		"toolchain with set":              {"build.gradle", "java { toolchain { languageVersion.set(JavaLanguageVersion.of('17')) } }", 17},
		"Kotlin toolchain":                {"build.gradle.kts", "kotlin { jvmToolchain(17) }", 17},
		"toolchain and compatibility":     {"build.gradle.kts", "jvmToolchain(17)\nsourceCompatibility = JavaVersion.VERSION_17", 17},
		"compatibility constant":          {"build.gradle", "java { sourceCompatibility = JavaVersion.VERSION_25 }", 25},
		"compatibility string":            {"build.gradle", "sourceCompatibility = '25'", 25},
		"compatibility number":            {"build.gradle", "targetCompatibility = 25", 25},
		"compatibility without equals":    {"build.gradle", "sourceCompatibility 25", 25},
		"compatibility toVersion":         {"build.gradle.kts", `sourceCompatibility = JavaVersion.toVersion("25")`, 25},
		"old compatibility":               {"build.gradle", "sourceCompatibility = JavaVersion.VERSION_1_8", 0},
		"old compatibility string":        {"build.gradle", "sourceCompatibility = '1.8'", 0},
		"options.release":                 {"build.gradle", "tasks.withType(JavaCompile) { options.release = 25 }", 25},
		"options.release with set":        {"build.gradle.kts", "options.release.set(25)", 25},
		"Kotlin jvmTarget":                {"build.gradle.kts", "compilerOptions { jvmTarget.set(JvmTarget.JVM_25) }", 25},
		"old Kotlin jvmTarget":            {"build.gradle.kts", `kotlinOptions { jvmTarget = "1.8" }`, 0},
		".java-version":                   {".java-version", "17\n", 17},
		".java-version of a vendor":       {".java-version", "temurin-17.0.9+9", 17},
		".java-version of jenv":           {".java-version", "openjdk64-11.0.2", 11},
		"old .java-version":               {".java-version", "1.8", 8},
		".sdkmanrc":                       {".sdkmanrc", "# sdk env\njava=17.0.9-tem\n", 17},
		".tool-versions":                  {".tool-versions", "maven 3.9.9\njava temurin-17.0.9+9\n", 17},
		"mise.toml":                       {"mise.toml", "[tools]\nnode = \"24\"\njava = \"temurin-17\"\n", 17},
		"mise.toml with a table":          {"mise.toml", "[tools]\njava = { version = \"17\" }\n", 17},
		"mise.toml without Java":          {"mise.toml", "[tools]\nnode = \"24\"\n", 0},
		"system.properties":               {"system.properties", "java.runtime.version=17\n", 17},
		"system.properties without a JDK": {"system.properties", "maven.version=3.9.9\n", 0},
	} {
		files := map[string]string{tc.file: tc.content}
		if strings.Contains(tc.file, "gradle") {
			files["gradlew"], files["gradle/wrapper/gradle-wrapper.properties"] = "", wrapper
		} else if tc.file != "pom.xml" {
			files["pom.xml"] = property("java.version", "8")
		}
		dir := t.TempDir()
		writeFiles(t, dir, files)
		if got := projectJDKs(dir, "", jdkNeeds{}); got.main != tc.main {
			t.Errorf("%s: JDKs = %+v, want main %d", name, got, tc.main)
		}
	}
}

// 요구 2·6: 버전 파일보다 toolchain이 새로우면 그 JDK로, 앱의 변수로 정했으면 그 값으로 mise가 버전 파일 대신 고르게 한다.
func TestJDKFileAndBuildFile(t *testing.T) {
	for _, tc := range []struct {
		file, build string
		vars        []Var
		want        string
	}{
		{"21", "jvmToolchain(25)", nil, "25"},
		{"25", "jvmToolchain(17)", nil, "25"},
		{"17", "sourceCompatibility = JavaVersion.VERSION_25", nil, "25"},
		{"17", "sourceCompatibility = JavaVersion.VERSION_11", nil, "17"},
		{"17", "", []Var{{Name: jdkVersion, Value: "21"}}, "21"},
	} {
		f := &fakeDocker{detect: []step{detected("0", infoOK)}}
		f.detect[0].files["plan.json"] = `{"deploy":{"startCommand":"x"},"steps":[{"name":"packages:mise"},{"name":"build"},{"name":"packages:mise:runtime"}]}`
		opts := newBuild(t, f)
		opts.Vars = tc.vars
		writeFiles(t, opts.Source, map[string]string{"gradlew": "", "build.gradle.kts": tc.build, ".java-version": tc.file})
		if _, err := Build(t.Context(), f, opts); err != nil {
			t.Fatal(err)
		}
		args, _ := os.ReadFile(filepath.Join(opts.Dir, "args", "args"))
		plan, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
		if !strings.Contains(string(args), jdkVersion+"="+tc.want+"\x00") || strings.Count(string(plan), `"MISE_JAVA_VERSION":"`+tc.want+`"`) != 3 {
			t.Errorf("%+v: arguments = %q, plan = %s", tc, args, plan)
		}
	}
}

// 요구 2: 파일에서 읽지 못한 JDK는 빌드 도구가 실패하며 알려 준 것으로 다시 빌드한다. 문구는 실제 도구가 낸 것이다.
// 앱이 변수로 정했거나 알려 준 것이 새롭지 않으면 다시 하지 않는다.
func TestBuildLearnsJDK(t *testing.T) {
	const stepFailed = "\nERROR: failed to build: failed to solve: process \"sh -c build\" did not complete successfully: exit code: 1"
	const wrapper = `distributionUrl=https\://services.gradle.org/distributions/gradle-9.9.4-bin.zip`
	for name, tc := range map[string]struct {
		output, want string
		vars         []Var
	}{
		"javac release":     {"Fatal error compiling: error: release version 25 not supported", jdkVersion + "=25", nil},
		"javac target":      {"Fatal error compiling: error: invalid target release: 25", jdkVersion + "=25", nil},
		"javac source":      {"error: invalid source release: 25", jdkVersion + "=25", nil},
		"Gradle toolchain":  {"Cannot find a Java installation on your machine (Linux 6.18 amd64) matching: {languageVersion=17, vendor=any vendor, implementation=vendor-specific, nativeImageCapable=false}.", jdkVersion + "=17", nil},
		"start JAR":         {"The app is compiled for release version 25, but it would run on Java 21.", jdkVersion + "=25", nil},
		"too old for javac": {"error: release version 7 not supported", "", nil},
		"another failure":   {"error: cannot find symbol", "", nil},
		"set by the app":    {"error: release version 25 not supported", "", []Var{{Name: jdkVersion, Value: "21"}}},
	} {
		f := &fakeDocker{detect: []step{detected("0", infoOK)}, image: []step{built(tc.output + stepFailed), {}}}
		opts := newBuild(t, f)
		opts.Vars = tc.vars
		writeFiles(t, opts.Source, map[string]string{"gradlew": "", "gradle/wrapper/gradle-wrapper.properties": wrapper})
		_, err := Build(t.Context(), f, opts)
		args, _ := os.ReadFile(filepath.Join(opts.Dir, "args", "args"))
		if tc.want == "" {
			var failure *deploy.Failure
			if !errors.As(err, &failure) || failure.Code != deploy.BuildFailed || count(f.calls, "image") != 1 {
				t.Errorf("%s: Build = %v after %q, want one failed build", name, err, f.calls)
			}
		} else if err != nil || count(f.calls, "image") != 2 || !strings.Contains(string(args), tc.want+"\x00") {
			t.Errorf("%s: Build = %v after %q with %q, want a second build with %s", name, err, f.calls, args, tc.want)
		}
	}

	f := &fakeDocker{detect: []step{detected("0", infoOK)}, image: []step{built("error: release version 25 not supported" + stepFailed)}}
	opts := newBuild(t, f)
	writeFiles(t, opts.Source, map[string]string{"pom.xml": ""})
	if _, err := Build(t.Context(), f, opts); err == nil || count(f.calls, "image") != 2 {
		t.Errorf("Build that keeps failing = %v after %q, want two builds", err, f.calls)
	}
}

// 요구 8: 알려 준 JDK로 성공한 앱은 다음부터 그 버전을 이어 써 바로 빌드된다. Gradle이 거기서 돌 수 없으면 돌 JDK를 더한다.
func TestPreviousJDK(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"gradlew": "",
		"gradle/wrapper/gradle-wrapper.properties": `distributionUrl=https\://services.gradle.org/distributions/gradle-8.14.3-bin.zip`})
	if got := projectJDKs(dir, "25.0.3+9.0.LTS", jdkNeeds{}); got.main != 0 || got.gradle != 21 {
		t.Errorf("JDKs after a build with 25 = %+v, want Gradle on 21 and the previous version kept", got)
	}
	if got := projectJDKs(dir, "17.0.21+9", jdkNeeds{}); fmt.Sprint(got) != fmt.Sprint(jdks{}) {
		t.Errorf("JDKs after a build with 17 = %+v, want the previous version kept", got)
	}
}

func writeJAR(t *testing.T, path, manifest string, size int) {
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
	for name, content := range map[string]string{"META-INF/MANIFEST.MF": manifest, "data": ""} {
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
		f := &fakeDocker{detect: []step{detected("0", infoOK)}}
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
			}
			Steps []struct{ Commands []struct{ Cmd string } }
		}
		data, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
		if err := json.Unmarshal(data, &plan); err != nil {
			t.Fatal(err)
		}
		commands := plan.Steps[0].Commands
		finds := commands[len(commands)-1].Cmd != "mvn install"
		if plan.Deploy.StartCommand != want || plan.Deploy.Inputs[0].Include[0] != "." || finds != (start != want) {
			t.Errorf("%q becomes %+v, want start command %q with every module", start, plan, want)
		}
	}
}
