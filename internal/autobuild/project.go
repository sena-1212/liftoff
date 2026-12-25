package autobuild

import (
	"cmp"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// 이 파일은 Railpack이 흔한 프로젝트를 빌드하지 못하는 곳을 보완한다. Railpack을 올릴 때 아직 필요한지 본다.

const (
	rustVersion = "RAILPACK_RUST_VERSION"
	jdkVersion  = "RAILPACK_JDK_VERSION"
	defaultJDK  = 21 // Railpack의 기본 JDK
)

var (
	gradleJDK = regexp.MustCompile(`(?:JavaLanguageVersion\.of|jvmToolchain)\(\s*["']?(\d+)`)
	mavenJDK  = regexp.MustCompile(`<(?:java\.version|maven\.compiler\.release)>\s*(\d+)\s*<`)
)

// projectSettings는 저장소의 파일에서 읽어 Railpack에 줄 설정이다. 앱의 일반 변수로 정한 설정은 부르는 쪽이 뺀다.
func projectSettings(source string, previous map[string]string) map[string]string {
	settings := map[string]string{}
	if exists(source, "Cargo.toml") {
		// Railpack은 버전을 적지 않으면 edition이 나온 때의 Rust를 골라 요즘 패키지를 빌드하지 못한다. 적은 버전은 이 값보다 먼저다.
		settings[rustVersion] = cmp.Or(previous["rust"], "latest")
	}
	if exists(source, "gradlew") {
		// Gradle은 toolchain으로 정한 JDK가 아니면 빌드하지 않는다.
		if v := declaredJDK(gradleJDK, gradleFiles(source)); v != 0 {
			settings[jdkVersion] = strconv.Itoa(v)
		}
	} else if v := declaredJDK(mavenJDK, []string{filepath.Join(source, "pom.xml")}); v > defaultJDK {
		settings[jdkVersion] = strconv.Itoa(v)
	}
	return settings
}

func exists(source, name string) bool {
	_, err := readFile(filepath.Join(source, name))
	return err == nil
}

// gradleFiles는 저장소 루트와 그 바로 아래 모듈의 Gradle 빌드 파일이다.
func gradleFiles(source string) []string {
	dirs := []string{source}
	entries, _ := os.ReadDir(source)
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(source, e.Name()))
		}
	}
	var files []string
	for _, dir := range dirs {
		files = append(files, filepath.Join(dir, "build.gradle"), filepath.Join(dir, "build.gradle.kts"))
	}
	return files
}

func declaredJDK(pattern *regexp.Regexp, files []string) int {
	for _, file := range files {
		data, err := readFile(file)
		if err != nil {
			continue
		}
		if m := pattern.FindSubmatch(data); m != nil {
			v, _ := strconv.Atoi(string(m[1]))
			return v
		}
	}
	return 0
}

// fixStartCommand는 모듈이 하나인 Gradle 프로젝트의 JAR(build/libs)도 찾게 한다(railpack 이슈 736).
func fixStartCommand(command string) string {
	return strings.Replace(command, "$(ls -1 */build/libs/*jar | grep -v plain)",
		"$(ls -1 build/libs/*.jar */build/libs/*.jar 2>/dev/null | grep -v plain | head -n 1)", 1)
}

// withoutSettings는 이미지 계획의 변수 이름에서 앱의 변수가 아닌 것을 뺀다. 빌드에는 앱의 변수만 준다.
func withoutSettings(names []string, vars []Var) []string {
	return slices.DeleteFunc(names, func(name string) bool {
		return (name == rustVersion || name == jdkVersion) && !slices.ContainsFunc(vars, func(v Var) bool { return v.Name == name })
	})
}
