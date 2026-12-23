// Package buildscript는 외부 빌더 안에서 도는 bash 스크립트 중 클라우드와 무관한 부분이다.
// 클라우드별 빌더는 아래의 셸 함수와 변수를 정하는 어댑터만 넘긴다. 함수는 실패를 종료값으로 알리고 비밀값을 표준 오류에 쓰지 않는다.
package buildscript

import (
	_ "embed"
	"regexp"
)

var (
	//go:embed build.sh
	build string
	//go:embed start_logs.sh
	startLogs string
	//go:embed identity.sh
	identity string
	//go:embed finish_logs.sh
	finishLogs string
)

// Build는 build 단계 스크립트다. adapter가 정할 것:
//   - secret_store_name, read_hub_token: Docker Hub 토큰을 두는 곳의 이름과 토큰을 출력하는 함수
//   - registry_name, registry_user, read_registry_password: 앱 이미지 레지스트리의 이름, 사용자, 암호를 출력하는 함수
//   - prove_build <서버 호스트>: 신원 증명(줄바꿈·따옴표 없음)을 출력하는 함수. 서버가 deploy.BuildVerifier로 확인한다
//   - block_build_credentials: 빌드 컨테이너가 자격 증명 주소에 닿지 못하게 하고, 빌더 셸에도 필요 없는 주소는 OUTPUT에서 빌드 내내
//     막는 함수. 처음에 한 번 불린다. 셸의 네트워크를 쓰는 Git·BuildKit 원격 소스도 자격 증명에 닿지 않아야 한다
//   - credential_access -I|-D: 빌더 셸의 자격 증명 주소를 막거나 푸는 함수. 레지스트리 로그인과 게시 동안에만 푼다
//
// 자격 증명이 169.254.169.254에서 오는 클라우드(GCP·Azure·OCI)는 이 주소를 credential_access로 여닫고,
// 그 주소가 DNS도 맡으면 53번은 셸과 컨테이너 모두 열어 둔다.
func Build(adapter string) string { return withoutComments(adapter + identity + build) }

// StartLogs는 로그를 켠 빌드의 build 단계 전 스크립트다. adapter가 정할 것:
//   - fetch_helper <이미지> <파일>: 이미지의 /liftoff-buildlog를 꺼내는 함수. 60초로 제한된 새 bash에서 돌아 내보내지 않은 변수는 못 쓴다.
//     임시 파일은 <파일>의 폴더에만 두고, 컨테이너는 trap으로 지우고, 안에서 timeout을 쓰지 않는다
//   - prove_build <서버 호스트>: Build의 것과 같다
//   - registry_account <레지스트리 호스트>: 로그에서 가릴 계정 이름을 출력하는 함수
func StartLogs(adapter string) string { return withoutComments(adapter + identity + startLogs) }

// FinishLogs는 로그를 켠 빌드의 build 단계 뒤 스크립트다.
func FinishLogs() string { return withoutComments(finishLogs) }

var commentLine = regexp.MustCompile(`(?m)^[ \t]*#.*\n`)

// withoutComments는 주석만 있는 줄을 뺀다. 빌드 시작 요청의 크기에 상한이 있다(CodeBuild는 25,600자).
// 스크립트에는 #로 시작하는 줄이 든 문자열이나 here-document를 쓰지 않는다.
func withoutComments(script string) string { return commentLine.ReplaceAllString(script, "") }
