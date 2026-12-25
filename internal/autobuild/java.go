package autobuild

import (
	"cmp"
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
	// 정확히 그 JDK가 있어야 하는 표기(toolchain).
	gradleToolchain = regexp.MustCompile(`(?:JavaLanguageVersion\.of|jvmToolchain)\(\s*["']?(\d+)`)
	// 그 버전 이상이면 되는 표기.
	mavenRelease  = regexp.MustCompile(`<(?:java\.version|maven\.compiler\.(?:release|source|target))>\s*(?:1\.)?(\d+)\s*<`)
	gradleRelease = regexp.MustCompile(`(?:(?:source|target)Compatibility|options\.release|jvmTarget)[\s=.(]*(?:set\()?(?:JavaVersion\.VERSION_|JavaVersion\.toVersion\(|JvmTarget\.JVM_)?["']?(?:1[._])?(\d+)`)
	// 빌드가 실패하며 알려 주는 JDK. 앞은 Gradle이 찾지 못한 toolchain, 뒤는 javac와 start-jar.sh가 요구하는 최소 버전이다.
	missingToolchain = regexp.MustCompile(`languageVersion=(\d+)`)
	missingRelease   = regexp.MustCompile(`(?:release version|invalid (?:source|target) release:) (\d+)`)

	versionLine   = regexp.MustCompile(`(?m)^\s*"?(?:java|java\.runtime\.version)"?\s*[= ](.*)$`)
	versionNumber = regexp.MustCompile(`(?:^|[-=" ])(?:1\.)?(\d+)`)
	gradleVersion = regexp.MustCompile(`(?m)^\s*distributionUrl\s*=.*gradle-(\d+)(?:\.(\d+))?`)
	// Railpack이 스스로 정한 시작 명령. 사용자가 정한 것은 건드리지 않는다.
	defaultJavaStart = regexp.MustCompile(`^java\s+(-D\S+=\$PORT )?\s*\$JAVA_OPTS -jar\s+(-D\S+=\$PORT )?\s*(?:target/\*jar|\$\(ls -1 \*/build/libs/\*jar \| grep -v plain\))$`)
)

// jdkFiles는 개발자가 쓸 JDK를 적어 두는 파일이다. system.properties(Heroku)가 아닌 것은 mise도 읽는다.
var jdkFiles = []string{"mise.toml", ".mise.toml", ".tool-versions", ".java-version", ".sdkmanrc", "system.properties"}

// jdkNeeds는 프로젝트가 요구하는 JDK다. exact는 새것부터이고, 0은 없음이다.
type jdkNeeds struct {
	exact []int
	min   int
}

// jdks는 프로젝트를 빌드할 때 쓸 JDK다. 0이면 Railpack이 정한 것을 쓴다.
type jdks struct {
	main   int   // 앱을 컴파일하고 실행한다
	others []int // Gradle이 toolchain으로 찾게 함께 설치한다
	gradle int   // main으로 Gradle을 돌릴 수 없을 때 대신 돌린다. others에 들어 있다
}

// projectJDKs는 버전 파일, 빌드 파일, 앞선 실패(told)가 요구한 것 가운데 가장 새 JDK로 컴파일하고 실행하게 한다. 새 JDK는 옛 코드를 실행한다.
// 최소 버전만 있고 기본 JDK로 되면 기본 JDK를 쓴다. previous는 마지막으로 성공한 빌드의 JDK다.
func projectJDKs(source, previous string, told jdkNeeds) jdks {
	gradle := exists(source, "gradlew")
	needs := declaredJDKs(source, gradle)
	needs.min = max(needs.min, told.min)
	for _, v := range told.exact {
		if !slices.Contains(needs.exact, v) {
			needs.exact = append(needs.exact, v)
		}
	}
	oldest, newest := 0, defaultJDK
	if gradle {
		oldest, newest = gradleRunsOn(source)
	}
	runner := min(newest, defaultJDK)

	j := jdks{}
	used := majorVersion(previous)
	chosen := max(fileJDK(source), slices.Max(append(needs.exact, 0)))
	switch {
	case chosen != 0:
		j.main = max(chosen, needs.min)
	case needs.min > max(defaultJDK, used):
		j.main = needs.min
	case used == 0 && runner != defaultJDK:
		j.main = runner
	}
	for _, v := range needs.exact {
		if v != j.main {
			j.others = append(j.others, v)
		}
	}
	if used = cmp.Or(j.main, used, defaultJDK); gradle && (used < oldest || used > newest) {
		j.gradle = runner
		if !slices.Contains(j.others, runner) {
			j.others = append(j.others, runner)
		}
	}
	return j
}

func isJava(source string) bool {
	return exists(source, "gradlew") || exists(source, "pom.xml")
}

// fileJDK는 버전 파일에 적힌 JDK다. 없으면 0이다.
func fileJDK(source string) int {
	for _, name := range jdkFiles {
		data, _ := readFile(filepath.Join(source, name))
		text := strings.TrimSpace(string(data))
		if name != ".java-version" {
			m := versionLine.FindStringSubmatch(text)
			if m == nil {
				continue
			}
			text = strings.TrimSpace(m[1])
		}
		if v := majorVersion(text); v != 0 {
			return v
		}
	}
	return 0
}

func majorVersion(text string) int {
	return firstNumber(versionNumber, text)
}

func firstNumber(pattern *regexp.Regexp, text string) int {
	m := pattern.FindStringSubmatch(text)
	if m == nil {
		return 0
	}
	v, _ := strconv.Atoi(m[1])
	return v
}

// learnJDK는 실패한 빌드의 출력에서 요구하는 JDK를 읽어, 다시 빌드하면 달라지는지 돌려준다.
// 속성이나 버전 카탈로그, 부모 pom에 적은 것은 도구만 안다. 성공하면 다음 빌드는 이어 쓰는 버전으로 바로 된다.
func (b *build) learnJDK(output string) bool {
	if b.hasSetting(jdkVersion) || !isJava(b.Source) {
		return false
	}
	told := jdkNeeds{exact: slices.Clone(b.told.exact), min: max(b.told.min, firstNumber(missingRelease, output))}
	if v := firstNumber(missingToolchain, output); v != 0 && !slices.Contains(told.exact, v) {
		told.exact = append(told.exact, v)
	}
	before, after := projectJDKs(b.Source, b.Previous["java"], b.told), projectJDKs(b.Source, b.Previous["java"], told)
	if before.main == after.main && slices.Equal(before.others, after.others) {
		return false
	}
	b.told = told
	return true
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

// declaredJDKs는 모든 모듈의 빌드 파일에 숫자로 적힌 JDK다.
func declaredJDKs(source string, gradle bool) (needs jdkNeeds) {
	_ = filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil // 읽을 수 없는 폴더는 건너뛴다.
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != source && (strings.HasPrefix(name, ".") || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		release := mavenRelease
		if gradle {
			release = gradleRelease
		}
		if gradle != (strings.HasSuffix(name, ".gradle") || strings.HasSuffix(name, ".gradle.kts")) || !gradle && name != "pom.xml" {
			return nil
		}
		data, _ := readFile(path)
		for _, m := range release.FindAllSubmatch(data, -1) {
			v, _ := strconv.Atoi(string(m[1]))
			needs.min = max(needs.min, v)
		}
		if gradle {
			for _, m := range gradleToolchain.FindAllSubmatch(data, -1) {
				if v, _ := strconv.Atoi(string(m[1])); !slices.Contains(needs.exact, v) {
					needs.exact = append(needs.exact, v)
				}
			}
		}
		return nil
	})
	slices.Sort(needs.exact)
	slices.Reverse(needs.exact)
	return needs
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
	j := projectJDKs(b.Source, b.Previous["java"], b.told)
	main := strconv.Itoa(j.main)
	if i := slices.IndexFunc(b.Vars, func(v Var) bool { return v.Name == jdkVersion }); b.hasSetting(jdkVersion) {
		main = b.Vars[i].Value
	} else if len(j.others) > 0 {
		useJDKs(planStep(plan, "packages:mise"), step, j)
	}
	if fileJDK(b.Source) != 0 {
		overrideJDKFile(plan, main)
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

// overrideJDKFile은 mise가 저장소의 버전 파일보다 고른 JDK를 쓰게 한다. 단계의 변수는 실행할 때도 남는다.
func overrideJDKFile(plan map[string]any, version string) {
	for _, name := range []string{"packages:mise", "build", "packages:mise:runtime"} {
		if step := planStep(plan, name); step != nil {
			variables, _ := step["variables"].(map[string]any)
			if variables == nil {
				variables = map[string]any{}
				step["variables"] = variables
			}
			variables["MISE_JAVA_VERSION"] = version
		}
	}
}

// useJDKs는 JDK를 더 설치하고, 빌드 명령의 Gradle이 그것을 쓰게 한다. 실행 이미지에는 들어가지 않는다.
func useJDKs(install, build map[string]any, j jdks) {
	if install == nil {
		return
	}
	cmd := "mise install"
	for _, v := range j.others {
		cmd += " java@" + strconv.Itoa(v)
	}
	installs, _ := install["commands"].([]any)
	install["commands"] = append(installs, map[string]any{"cmd": cmd})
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

func planStep(plan map[string]any, name string) map[string]any {
	steps, _ := plan["steps"].([]any)
	for _, s := range steps {
		if step, _ := s.(map[string]any); step["name"] == name {
			return step
		}
	}
	return nil
}
