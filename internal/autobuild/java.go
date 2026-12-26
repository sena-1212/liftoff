package autobuild

import (
	"cmp"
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

// 이 파일은 Railpack이 만든 Java 프로젝트의 계획에 JDK 고르기(java.sh)와 시작할 JAR 고르기(start-jar.sh)를 더한다.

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
	versionNumber = regexp.MustCompile(`(?:^|-)(\d[^-\s]*)`)
	// Java 8까지의 표기(1.8, 1.8.0_292, 1.8.0_292-b10).
	oldVersion    = regexp.MustCompile(`^(.*-)?1\.(\d+)(?:\.0)?(?:[._](\d+))?(?:-b0*(\d+))?$`)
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

// findJDK는 mise의 목록에서 version과 같거나 그 뒤가 더 자세한 것 가운데 가장 새것이다. 없으면 같은 주 버전의 최신을 주고 exact가 거짓이다.
func findJDK(list, version string) (found string, exact bool) {
	all := strings.Fields(list)
	if slices.Contains(all, version) {
		return version, true
	}
	name := version
	if m := oldVersion.FindStringSubmatch(version); m != nil {
		name = m[1] + m[2]
		if m[3] != "" {
			name += ".0." + m[3]
		}
		if m[4] != "" {
			name += "+" + m[4]
		}
	}
	if !jdkName.MatchString(name) { // mise가 모르는 이름(openjdk64-11.0.2, 21.0.13+1-LTS)
		if m := versionNumber.FindStringSubmatch(name); m != nil {
			name = m[1]
		}
	}
	for _, v := range slices.Backward(all) {
		if rest, ok := strings.CutPrefix(v, name); ok && jdkName.MatchString(v) && (rest == "" || strings.ContainsRune(".+", rune(rest[0]))) {
			return v, true
		}
	}
	if m := jdkName.FindStringSubmatch(name); m != nil {
		return newestJDKs(list)[m[1]], false
	}
	return "", false
}

// findJRE는 mise의 목록에서 JDK version과 배포사와 버전이 같은 JRE다. 없으면 비어 있다.
func findJRE(list, version string) string {
	vendor, number := "temurin", version // 배포사를 적지 않은 JDK는 Temurin이다.
	if i := versionNumber.FindStringSubmatchIndex(version); i != nil && i[2] > 0 {
		vendor, number = version[:i[2]-1], version[i[2]:]
	}
	jre := vendor + "-jre-" + number
	if rest, ok := strings.CutPrefix(version, "semeru-"); ok { // semeru-openj9-17의 JRE는 semeru-jre-openj9-17이다.
		jre = "semeru-jre-" + rest
	}
	if slices.Contains(strings.Fields(list), jre) {
		return jre
	}
	return ""
}

// jdk는 빌드를 시작할 JDK다.
type jdk struct {
	version string
	// pinned는 저장소나 앱의 변수로 정했는지, fixed는 앱의 변수로 정해 다른 것으로 바꾸지 않는지다.
	pinned, fixed bool
}

// startJDK는 앱의 변수, 저장소의 버전 파일, 이어 쓰던 버전, 기본값 순서로 고른다.
func (b *build) startJDK(d *detection, gradle int) jdk {
	chosen := d.info.ResolvedPackages["java"]
	if b.setting(jdkVersion) != "" {
		return jdk{version: chosen.ResolvedVersion, pinned: true, fixed: true}
	}
	file := strings.TrimSpace(d.jdk)
	if file == "" {
		data, _ := readSource(b.Source, "system.properties") // Heroku의 파일이라 mise는 읽지 않는다.
		if m := systemJDK.FindSubmatch(data); m != nil {
			file = string(m[1])
		}
	}
	if file != "" {
		found, exact := findJDK(d.jdks, file)
		if found == "" {
			found = file
		} else if !exact {
			b.runner.Log(fmt.Sprintf("JDK %s is not available. Using %s.", file, found))
		}
		return jdk{version: found, pinned: true}
	}
	switch chosen.Source {
	case "railpack default":
		if v := newestJDKs(d.jdks)[strconv.Itoa(gradle)]; gradle != defaultJDK && v != "" {
			return jdk{version: v}
		}
		return jdk{version: chosen.ResolvedVersion}
	case previousVersion:
		return jdk{version: b.Previous["java"]} // Railpack의 값에는 배포사가 없다.
	case "Gradle <= 5":
		return jdk{version: chosen.ResolvedVersion}
	}
	return jdk{version: chosen.ResolvedVersion, pinned: true}
}

// gradleJDK는 저장소의 Gradle이 돌 수 있는 기본 JDK까지의 LTS 가운데 가장 새것이다.
func gradleJDK(source string) int {
	data, _ := readSource(source, "gradle/wrapper/gradle-wrapper.properties")
	m := gradleVersion.FindSubmatch(data)
	if m == nil {
		return defaultJDK
	}
	major, _ := strconv.Atoi(string(m[1]))
	minor, _ := strconv.Atoi(string(m[2]))
	switch {
	case major < 5:
		return 8
	case major < 7 || major == 7 && minor < 3:
		return 11
	case major < 8 || major == 8 && minor < 5:
		return 17
	}
	return defaultJDK
}

// readRuntimeJDK는 앱을 띄우는 JDK의 버전을 languages에 적는다. 시작한 JDK와 다르게 띄우면 이미지에서 읽는다.
func (b *build) readRuntimeJDK(ctx context.Context, d *detection, languages map[string]string) error {
	maps.Copy(languages, Languages(map[string]string{"java": b.jdk}))
	out := b.path("jdk-out")
	r, err := b.docker(ctx, false, "build", "--progress=plain", "--output", "type=local,dest="+out, b.path("jdk"))
	if err != nil || r.Failed {
		return err
	}
	data, _ := readFile(filepath.Join(out, runtimeJDKFile))
	if runtime := strings.TrimSpace(string(data)); runtime != "" {
		found, _ := findJDK(d.jdks, runtime) // Gradle이 받은 JDK가 목록에 없으면 다음 빌드가 설치할 수 있는 것을 적는다.
		maps.Copy(languages, Languages(map[string]string{"java": found}))
	}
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

	gradle, maven := gradleJDK(b.Source), ""
	if !exists(b.Source, "gradlew") {
		maven = "mvn"
		if exists(b.Source, "mvnw") && exists(b.Source, ".mvn/wrapper/maven-wrapper.properties") {
			maven = "sh ./mvnw"
		}
	}
	start := b.startJDK(d, gradle)
	b.jdk = start.version
	paths, _ := deployment["paths"].([]any)
	deployment["paths"] = append([]any{"/app/.liftoff/java/bin"}, paths...)

	var jdks strings.Builder
	for name, version := range newestJDKs(d.jdks) {
		fmt.Fprintf(&jdks, "%s %s\n", name, version)
	}
	flag := map[bool]string{true: "1"}
	config := fmt.Sprintf("GRADLE_JDK=%d\nPINNED=%s\nFIXED=%s\nMAVEN='%s'\n",
		gradle, flag[start.pinned], flag[start.fixed], maven)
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
		port := "-Dserver.port=$PORT"
		if given := strings.TrimSpace(m[1] + m[2]); given != "" {
			port = given
		}
		deployment["startCommand"] = "java " + port + ` $JAVA_OPTS -jar "$(cat .liftoff-start-jar)"`
		commands = append(commands,
			addFile(step, "/liftoff/start-jar.sh", startJARScript),
			map[string]any{"cmd": "sh /liftoff/start-jar.sh", "customName": "find the start JAR"})
	}
	runtime, jres := start.version, ""
	if startCommand, _ = deployment["startCommand"].(string); runsBuiltApp(startCommand) && !start.fixed {
		// 저장소의 설정이 빌드에 쓴 JDK를 이미지에 넣게 했으면 그것으로 띄운다.
		if slices.ContainsFunc(inputs, func(input any) bool {
			layer, _ := input.(map[string]any)
			return layer["step"] == runtimeStep
		}) {
			runtime = cmp.Or(findJRE(d.jdks, start.version), start.version)
		}
		for _, version := range newestJDKs(d.jdks) {
			if jre := findJRE(d.jdks, version); jre != "" {
				jres += version + " " + jre + "\n"
			}
		}
	}
	commands = append(commands, addFile(step, javaDir+"jres", jres))
	useJDK(planStep(plan, "packages:mise"), start.version)
	useJDK(step, start.version)
	useJDK(planStep(plan, runtimeStep), runtime)
	if runtime != start.version {
		useJDK(deployment, runtime) // 정하지 않으면 build 단계의 변수가 실행할 때도 남는다.
	}
	step["commands"] = append(commands, map[string]any{"cmd": "sh " + javaDir + "java.sh finish", "customName": "choose the runtime JDK"})
}

// runtimeStep은 실행 이미지에 넣을 언어를 따로 설치하는 Railpack의 단계다.
const runtimeStep = "packages:mise:runtime"

// useJDK는 단계나 실행(deploy)에서 mise가 저장소의 버전 파일과 Railpack이 고른 것보다 version을 쓰게 한다.
func useJDK(step map[string]any, version string) {
	if step == nil || version == "" {
		return
	}
	variables, _ := step["variables"].(map[string]any)
	if variables == nil {
		variables = map[string]any{}
		step["variables"] = variables
	}
	variables["MISE_JAVA_VERSION"] = version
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
