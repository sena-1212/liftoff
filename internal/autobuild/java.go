package autobuild

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// 이 파일은 Java 프로젝트의 JDK와 시작할 JAR를 보완한다(railpack 이슈 736). Railpack을 올릴 때 아직 필요한지 본다.
// 프로젝트가 요구하는 JDK는 여기서 해석하지 않고, 빌드하기 전에 java.sh가 Gradle과 Maven에 묻는다.

const (
	jdkVersion = "RAILPACK_JDK_VERSION"
	// Railpack의 기본 JDK. Gradle이 돌 수 있으면 이것으로 돌린다.
	defaultJDK = 21
	javaDir    = "/liftoff/java/"
	// java.sh가 앱을 띄울 JDK의 버전을 적는 파일.
	runtimeJDKFile = ".liftoff-jdk"
)

var (
	//go:embed java.sh
	javaScript string
	//go:embed ask.gradle
	askGradleScript string
	//go:embed start-jar.sh
	startJARScript string
)

// noExecutableJAR는 start-jar.sh가 실행할 JAR를 찾지 못했을 때 쓰는 말이다.
const noExecutableJAR = "No executable JAR found: "

var (
	// mise의 JDK 이름. 배포사가 없는 것과 Gradle의 toolchain이 이름으로 요구하는 배포사만 쓴다.
	jdkName       = regexp.MustCompile(`^((?:(?:temurin|corretto|zulu|liberica|microsoft|sapmachine|semeru-openj9|oracle|oracle-graalvm|graalvm-community|jetbrains)-)?\d+)(?:[.+][0-9A-Z.+]*(?:_openj9-[0-9.]+)?)?$`)
	systemJDK     = regexp.MustCompile(`(?m)^\s*java\.runtime\.version\s*[=: ]\s*(\S+)`)
	versionNumber = regexp.MustCompile(`(?:^|-)(?:1\.)?(\d+)`)
	gradleVersion = regexp.MustCompile(`(?m)^\s*distributionUrl\s*=.*gradle-(\d+)(?:\.(\d+))?`)
	// Railpack이 스스로 정한 시작 명령. 사용자가 정한 것은 건드리지 않는다.
	defaultJavaStart = regexp.MustCompile(`^java\s+(-D\S+=\$PORT )?\s*\$JAVA_OPTS -jar\s+(-D\S+=\$PORT )?\s*(?:target/\*jar|\$\(ls -1 \*/build/libs/\*jar \| grep -v plain\))$`)
)

// newestJDKs는 mise의 목록에서 배포사와 주 버전마다 가장 새 JDK를 고른다. 목록은 오래된 것부터다.
func newestJDKs(list string) map[string]string {
	newest := map[string]string{}
	for _, version := range strings.Fields(list) {
		if m := jdkName.FindStringSubmatch(version); m != nil {
			newest[m[1]] = version
		}
	}
	return newest
}

// jdk는 빌드를 시작할 JDK다.
type jdk struct {
	version string
	// pinned는 저장소나 앱의 변수로 정했는지, fixed는 앱의 변수로 정해 다른 것으로 바꾸지 않는지다.
	pinned, fixed bool
}

// startJDK는 앱의 변수, 저장소의 버전 파일, 이어 쓰던 버전, 기본값 순서로 고른다.
func (b *build) startJDK(d *detection, gradle gradleJDKs) jdk {
	chosen := d.info.ResolvedPackages["java"]
	if b.hasSetting(jdkVersion) {
		return jdk{version: chosen.ResolvedVersion, pinned: true, fixed: true}
	}
	newest := newestJDKs(d.jdks)
	file := strings.TrimSpace(d.jdk)
	if file == "" {
		data, _ := readFile(filepath.Join(b.Source, "system.properties")) // Heroku의 파일이라 mise는 읽지 않는다.
		if m := systemJDK.FindSubmatch(data); m != nil {
			file = string(m[1])
		}
	}
	if file != "" {
		if m := versionNumber.FindStringSubmatch(file); m != nil && !slices.Contains(strings.Fields(d.jdks), file) && newest[m[1]] != "" {
			file = newest[m[1]] // mise가 모르는 표기(1.8, openjdk64-11.0.2)
		}
		return jdk{version: file, pinned: true}
	}
	switch chosen.Source {
	case "railpack default":
		if v := newest[strconv.Itoa(gradle.preferred)]; gradle.preferred != defaultJDK && v != "" {
			return jdk{version: v}
		}
		return jdk{version: chosen.ResolvedVersion}
	case "previous installed version", "Gradle <= 5":
		return jdk{version: chosen.ResolvedVersion}
	}
	return jdk{version: chosen.ResolvedVersion, pinned: true}
}

// gradleJDKs는 저장소의 Gradle이 돌 수 있는 JDK의 범위(newest가 0이면 끝이 없다)와 그 안에서 고른 LTS다.
type gradleJDKs struct{ oldest, newest, preferred int }

// gradleRunsOn은 Gradle 문서의 호환표를 따른다.
func gradleRunsOn(source string) gradleJDKs {
	data, _ := readFile(filepath.Join(source, "gradle", "wrapper", "gradle-wrapper.properties"))
	m := gradleVersion.FindSubmatch(data)
	if m == nil {
		return gradleJDKs{oldest: 8, preferred: defaultJDK}
	}
	major, _ := strconv.Atoi(string(m[1]))
	minor, _ := strconv.Atoi(string(m[2]))
	since := func(wantMajor, wantMinor int) bool {
		return major > wantMajor || major == wantMajor && minor >= wantMinor
	}
	j := gradleJDKs{oldest: 8}
	switch {
	case since(10, 0):
		j.oldest = 21
	case since(9, 0):
		j.oldest = 17
	}
	if !since(9, 1) {
		j.newest = 8
		for _, support := range []struct{ jdk, major, minor int }{
			{11, 5, 0}, {12, 5, 4}, {13, 6, 0}, {14, 6, 3}, {15, 6, 7}, {16, 7, 0}, {17, 7, 3}, {18, 7, 5}, {19, 7, 6},
			{20, 8, 3}, {21, 8, 5}, {22, 8, 8}, {23, 8, 10}, {24, 8, 14},
		} {
			if since(support.major, support.minor) {
				j.newest = support.jdk
			}
		}
	}
	for _, lts := range []int{8, 11, 17, defaultJDK} {
		if j.newest == 0 || lts <= j.newest {
			j.preferred = lts
		}
	}
	return j
}

// readRuntimeJDK는 앱을 띄울 JDK를 기본 JDK와 다르게 골랐으면 그 버전을 languages에 적는다. 읽지 못하면 다음 빌드가 다시 고른다.
func (b *build) readRuntimeJDK(ctx context.Context, languages map[string]string) error {
	out := b.path("jdk-out")
	r, err := b.docker(ctx, false, "build", "--progress=plain", "--output", "type=local,dest="+out, b.path("jdk"))
	if err != nil || r.Failed {
		return err
	}
	data, _ := readFile(filepath.Join(out, runtimeJDKFile))
	maps.Copy(languages, Languages(map[string]string{"java": strings.TrimSpace(string(data))}))
	return nil
}

// fixJavaPlan은 빌드 도구에 물은 JDK로 빌드하고 띄우게 하고, 모든 모듈의 JAR를 이미지에 넣어 그 가운데 실행할 것을 고르게 한다.
func (b *build) fixJavaPlan(plan map[string]any, d *detection) {
	deployment, _ := plan["deploy"].(map[string]any)
	step := planStep(plan, "build")
	if !d.info.isJava() || deployment == nil || step == nil {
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

	gradle, maven := gradleRunsOn(b.Source), ""
	if !exists(b.Source, "gradlew") {
		maven = "mvn"
		if exists(b.Source, "mvnw") && exists(b.Source, ".mvn/wrapper/maven-wrapper.properties") {
			maven = "sh ./mvnw"
		}
	}
	start := b.startJDK(d, gradle)
	useJDK(plan, start.version)
	paths, _ := deployment["paths"].([]any)
	deployment["paths"] = append([]any{"/app/.liftoff/java/bin"}, paths...)

	var jdks strings.Builder
	for name, version := range newestJDKs(d.jdks) {
		fmt.Fprintf(&jdks, "%s %s\n", name, version)
	}
	flag := map[bool]string{true: "1"}
	config := fmt.Sprintf("GRADLE_OLDEST=%d\nGRADLE_NEWEST=%d\nGRADLE_JDK=%d\nPINNED=%s\nFIXED=%s\nMAVEN='%s'\n",
		gradle.oldest, gradle.newest, gradle.preferred, flag[start.pinned], flag[start.fixed], maven)
	commands := []any{
		addFile(step, javaDir+"config", config),
		addFile(step, javaDir+"jdks", jdks.String()),
		addFile(step, javaDir+"ask.gradle", askGradleScript),
		addFile(step, javaDir+"java.sh", javaScript),
	}
	given, _ := step["commands"].([]any)
	for _, command := range given {
		if c, _ := command.(map[string]any); c != nil {
			if cmd, _ := c["cmd"].(string); cmd != "" && !strings.HasPrefix(cmd, "chmod ") {
				if c["customName"] == nil {
					c["customName"] = cmd
				}
				c["cmd"] = "sh " + javaDir + "java.sh build " + cmd
			}
		}
		commands = append(commands, command)
	}

	startCommand, _ := deployment["startCommand"].(string)
	if m := defaultJavaStart.FindStringSubmatch(startCommand); m != nil {
		// 앱 모듈이 Spring Boot인지 Railpack은 루트의 빌드 파일로만 본다. 다른 앱은 이 속성을 읽지 않는다.
		port := "-Dserver.port=$PORT"
		if given := strings.TrimSpace(m[1] + m[2]); given != "" {
			port = given
		}
		deployment["startCommand"] = "java " + port + ` $JAVA_OPTS -jar "$(cat .liftoff-start-jar)"`
		commands = append(commands,
			addFile(step, "/liftoff/start-jar.sh", startJARScript),
			map[string]any{"cmd": "sh /liftoff/start-jar.sh", "customName": "find the start JAR"})
	}
	step["commands"] = append(commands, map[string]any{"cmd": "sh " + javaDir + "java.sh finish", "customName": "choose the runtime JDK"})
}

// useJDK는 mise가 저장소의 버전 파일과 Railpack이 고른 것보다 version을 쓰게 한다. 단계의 변수는 실행할 때도 남는다.
func useJDK(plan map[string]any, version string) {
	for _, name := range []string{"packages:mise", "build", "packages:mise:runtime"} {
		if step := planStep(plan, name); step != nil && version != "" {
			variables, _ := step["variables"].(map[string]any)
			if variables == nil {
				variables = map[string]any{}
				step["variables"] = variables
			}
			variables["MISE_JAVA_VERSION"] = version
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
