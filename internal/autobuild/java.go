package autobuild

import (
	_ "embed"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// 이 파일은 Java 프로젝트의 JDK와 시작할 JAR를 보완한다(railpack 이슈 736). Railpack을 올릴 때 아직 필요한지 본다.

const defaultJDK = 21 // Railpack의 기본 JDK

//go:embed start-jar.sh
var startJARScript string

// noExecutableJAR는 start-jar.sh가 실행할 JAR를 찾지 못했을 때 쓰는 말이다.
const noExecutableJAR = "No executable JAR found: "

var (
	gradleJDK     = regexp.MustCompile(`(?:JavaLanguageVersion\.of|jvmToolchain)\(\s*["']?(\d+)`)
	mavenJDK      = regexp.MustCompile(`<(?:java\.version|maven\.compiler\.release)>\s*(\d+)\s*<`)
	gradleVersion = regexp.MustCompile(`(?m)^\s*distributionUrl\s*=.*gradle-(\d+)(?:\.(\d+))?`)
	// Railpack이 스스로 정한 시작 명령. 사용자가 정한 것은 건드리지 않는다.
	defaultJavaStart = regexp.MustCompile(`^java\s+(-D\S+=\$PORT )?\s*\$JAVA_OPTS -jar\s+(-D\S+=\$PORT )?\s*(?:target/\*jar|\$\(ls -1 \*/build/libs/\*jar \| grep -v plain\))$`)
)

// jdks는 프로젝트를 빌드할 때 쓸 JDK다. 0이면 Railpack이 정한 것을 쓴다.
type jdks struct {
	main   int   // 앱을 컴파일하고 실행한다
	others []int // Gradle이 toolchain으로 찾게 함께 설치한다
	gradle int   // main으로 Gradle을 돌릴 수 없을 때 대신 돌린다. others에 들어 있다
}

func projectJDKs(source string) jdks {
	if !exists(source, "gradlew") {
		declared := declaredJDKs(source, mavenJDK, func(name string) bool { return name == "pom.xml" })
		if len(declared) == 0 || declared[0] <= defaultJDK {
			return jdks{}
		}
		return jdks{main: declared[0]}
	}
	declared := declaredJDKs(source, gradleJDK, func(name string) bool {
		return strings.HasSuffix(name, ".gradle") || strings.HasSuffix(name, ".gradle.kts")
	})
	oldest, newest := gradleRunsOn(source)
	runner := min(newest, defaultJDK)
	if len(declared) == 0 {
		if runner == defaultJDK {
			return jdks{}
		}
		return jdks{main: runner}
	}
	j := jdks{main: declared[0], others: declared[1:]}
	if j.main < oldest || j.main > newest {
		j.gradle = runner
		if !slices.Contains(j.others, runner) {
			j.others = append(j.others, runner)
		}
	}
	return j
}

// gradleRunsOn은 저장소의 Gradle이 돌 수 있는 JDK의 범위다(Gradle 문서의 호환표에서 LTS만).
// 표보다 새 Gradle은 더 새 JDK에서도 돌지만, 그때는 JDK를 하나 더 받을 뿐이다.
func gradleRunsOn(source string) (oldest, newest int) {
	data, _ := readFile(filepath.Join(source, "gradle", "wrapper", "gradle-wrapper.properties"))
	m := gradleVersion.FindSubmatch(data)
	if m == nil {
		return 17, 25
	}
	major, _ := strconv.Atoi(string(m[1]))
	minor, _ := strconv.Atoi(string(m[2]))
	since := func(wantMajor, wantMinor int) bool {
		return major > wantMajor || major == wantMajor && minor >= wantMinor
	}
	oldest = 8
	switch {
	case since(10, 0):
		oldest = 21
	case since(9, 0):
		oldest = 17
	}
	switch {
	case since(9, 1):
		return oldest, 25
	case since(8, 5):
		return oldest, 21
	case since(7, 3):
		return oldest, 17
	case since(5, 0):
		return oldest, 11
	}
	return oldest, 8
}

// declaredJDKs는 모든 모듈의 빌드 파일에 적힌 JDK를 새것부터 돌려준다.
func declaredJDKs(source string, pattern *regexp.Regexp, isBuildFile func(string) bool) []int {
	var versions []int
	_ = filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil // 읽을 수 없는 폴더는 건너뛴다.
		}
		if entry.IsDir() {
			if path != source && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !isBuildFile(entry.Name()) {
			return nil
		}
		data, _ := readFile(path)
		for _, m := range pattern.FindAllSubmatch(data, -1) {
			if v, err := strconv.Atoi(string(m[1])); err == nil && !slices.Contains(versions, v) {
				versions = append(versions, v)
			}
		}
		return nil
	})
	slices.Sort(versions)
	slices.Reverse(versions)
	return versions
}

// fixJavaPlan은 모든 모듈의 JAR를 이미지에 넣어 그 가운데 실행할 것을 고르게 하고, Gradle을 따로 정한 JDK로 돌린다.
func (b *build) fixJavaPlan(plan map[string]any) {
	deployment, _ := plan["deploy"].(map[string]any)
	step := planStep(plan, "build")
	if deployment == nil || step == nil {
		return
	}
	inputs, _ := deployment["inputs"].([]any)
	for _, input := range inputs {
		if layer, _ := input.(map[string]any); layer["step"] == "build" {
			if include, _ := layer["include"].([]any); len(include) == 1 && include[0] == "target/." {
				layer["include"] = []any{"."}
			}
		}
	}
	if !b.hasSetting(jdkVersion) {
		if j := projectJDKs(b.Source); len(j.others) > 0 {
			useJDKs(planStep(plan, "packages:mise"), step, j)
		}
	}
	start, _ := deployment["startCommand"].(string)
	m := defaultJavaStart.FindStringSubmatch(start)
	if m == nil {
		return
	}
	// 앱 모듈이 Spring Boot인지 Railpack은 루트의 빌드 파일로만 본다. 다른 앱은 이 속성을 읽지 않는다.
	port := "-Dserver.port=$PORT"
	if given := strings.TrimSpace(m[1] + m[2]); given != "" {
		port = given
	}
	deployment["startCommand"] = "java " + port + ` $JAVA_OPTS -jar "$(cat .liftoff-start-jar)"`
	commands, _ := step["commands"].([]any)
	step["commands"] = append(commands,
		addFile(step, "/liftoff/start-jar.sh", startJARScript),
		map[string]any{"cmd": "sh /liftoff/start-jar.sh", "customName": "find the start JAR"})
}

// useJDKs는 JDK를 함께 설치하고, 빌드 명령의 Gradle이 그것을 쓰게 한다. 실행 이미지에는 main만 들어간다.
func useJDKs(install, build map[string]any, j jdks) {
	assets, _ := install["assets"].(map[string]any)
	config, _ := assets["generated-mise-toml"].(string)
	fixed := miseJava.ReplaceAllStringFunc(config, func(line string) string {
		line = strings.Replace(line, `"`, `["`, 1)
		for _, v := range j.others {
			line += `, "` + strconv.Itoa(v) + `"`
		}
		return line + "]"
	})
	if fixed == config {
		return
	}
	assets["generated-mise-toml"] = fixed
	// Gradle은 asdf의 폴더에서 toolchain을 찾고, mise는 같은 구조로 설치한다.
	env := "env ASDF_DATA_DIR=/mise "
	if j.gradle != 0 {
		env += "JAVA_HOME=/mise/installs/java/" + strconv.Itoa(j.gradle) + " "
	}
	commands, _ := build["commands"].([]any)
	for _, command := range commands {
		if c, _ := command.(map[string]any); c["cmd"] != nil {
			if cmd, ok := c["cmd"].(string); ok {
				c["cmd"] = env + cmd
			}
		}
	}
}

var miseJava = regexp.MustCompile(`(?m)^\s*java = "[^"\n]*"`)

func planStep(plan map[string]any, name string) map[string]any {
	steps, _ := plan["steps"].([]any)
	for _, s := range steps {
		if step, _ := s.(map[string]any); step["name"] == name {
			return step
		}
	}
	return nil
}
