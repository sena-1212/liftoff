package autobuild

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// 이 파일은 Railpack이 흔한 프로젝트를 빌드하지 못하는 곳을 보완한다. Railpack을 올릴 때 아직 필요한지 본다.

const rustVersion = "RAILPACK_RUST_VERSION"

// projectSettings는 저장소의 파일에서 읽어 Railpack에 줄 설정이다. 앱의 일반 변수로 정한 설정은 부르는 쪽이 뺀다.
func projectSettings(source string, previous map[string]string) map[string]string {
	settings := map[string]string{}
	if exists(source, "Cargo.toml") {
		// Railpack은 버전을 적지 않으면 edition이 나온 때의 Rust를 골라 요즘 패키지를 빌드하지 못한다. 적은 버전은 이 값보다 먼저다.
		settings[rustVersion] = cmp.Or(previous["rust"], "latest")
	}
	return settings
}

func exists(source, name string) bool {
	_, err := readSource(source, name)
	return err == nil
}

// withoutSettings는 이미지 계획의 변수 이름에서 앱의 변수가 아닌 것을 뺀다. 빌드에는 앱의 변수만 준다.
func withoutSettings(names []string, vars []Var) []string {
	return slices.DeleteFunc(names, func(name string) bool {
		return name == rustVersion && !slices.ContainsFunc(vars, func(v Var) bool { return v.Name == name })
	})
}

var (
	// builtApp은 만들어 둔 앱만 실행하는 시작 명령이다. 명령이 더 이어지거나 스크립트를 부르면 빌드 도구가 필요할 수 있다.
	builtApp = regexp.MustCompile(`^(?:\w+=\S*[ \t]+)*(?:exec[ \t]+)?(?:java|\./out/\S+|dotnet[ \t]+\S+\.dll)(?:[ \t][^;&|\n]*)?$`)
	// javaSource는 소스 파일을 컴파일하며 실행하는 java 명령의 인자다.
	javaSource = regexp.MustCompile(`\s(?:--source\b|\S+\.java(?:\s|$))`)
)

// runsBuiltApp은 이미지에 컴파일러나 SDK 없이 실행 환경만 있어도 되는 시작 명령인지다.
func runsBuiltApp(startCommand string) bool {
	return builtApp.MatchString(strings.TrimSpace(startCommand)) && !javaSource.MatchString(startCommand)
}

// dropDotnetSDK는 .NET 앱의 실행 이미지에서 SDK를 빼고 런타임만 남긴다.
func dropDotnetSDK(plan map[string]any) {
	deployment, _ := plan["deploy"].(map[string]any)
	if startCommand, _ := deployment["startCommand"].(string); !runsBuiltApp(startCommand) {
		return
	}
	inputs, _ := deployment["inputs"].([]any)
	for _, input := range inputs {
		layer, _ := input.(map[string]any)
		include, _ := layer["include"].([]any)
		if slices.ContainsFunc(include, func(path any) bool {
			p, _ := path.(string)
			return strings.HasPrefix(p, "/mise/installs/dotnet/")
		}) {
			exclude, _ := layer["exclude"].([]any)
			layer["exclude"] = append(exclude, "sdk", "sdk-manifests", "packs", "templates")
		}
	}
}
