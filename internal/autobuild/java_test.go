package autobuild

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
		if got := projectJDKs(dir); fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("Gradle %s with %q: JDKs = %+v, want %+v", tc.gradle, tc.build, got, tc.want)
		}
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
			cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
			out, err := cmd.CombinedOutput()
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
