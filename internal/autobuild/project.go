package autobuild

import (
	"cmp"
	"path/filepath"
	"slices"
	"strconv"
)

// 이 파일은 Railpack이 흔한 프로젝트를 빌드하지 못하는 곳을 보완한다. Railpack을 올릴 때 아직 필요한지 본다.

const (
	rustVersion = "RAILPACK_RUST_VERSION"
	jdkVersion  = "RAILPACK_JDK_VERSION"
)

// projectSettings는 저장소의 파일에서 읽어 Railpack에 줄 설정이다. 앱의 일반 변수로 정한 설정은 부르는 쪽이 뺀다.
func projectSettings(source string, previous map[string]string, told jdkNeeds) map[string]string {
	settings := map[string]string{}
	if exists(source, "Cargo.toml") {
		// Railpack은 버전을 적지 않으면 edition이 나온 때의 Rust를 골라 요즘 패키지를 빌드하지 못한다. 적은 버전은 이 값보다 먼저다.
		settings[rustVersion] = cmp.Or(previous["rust"], "latest")
	}
	if !isJava(source) {
		return settings
	}
	if v := projectJDKs(source, previous["java"], told).main; v != 0 {
		settings[jdkVersion] = strconv.Itoa(v)
	}
	return settings
}

func exists(source, name string) bool {
	_, err := readFile(filepath.Join(source, name))
	return err == nil
}

// withoutSettings는 이미지 계획의 변수 이름에서 앱의 변수가 아닌 것을 뺀다. 빌드에는 앱의 변수만 준다.
func withoutSettings(names []string, vars []Var) []string {
	return slices.DeleteFunc(names, func(name string) bool {
		return (name == rustVersion || name == jdkVersion) && !slices.ContainsFunc(vars, func(v Var) bool { return v.Name == name })
	})
}
