// Package buildscript는 외부 빌더 안에서 도는 bash 빌드 스크립트 중 클라우드와 무관한 부분이다: 저장소 받기, Docker 빌드와
// 게시, 로그 처리기(cmd/liftoff-buildlog)로 명령 실행·가릴 값 등록·로그 전송. 클라우드별 빌더는 아래의 셸 함수와 변수를
// 정하는 어댑터만 넘기고, 단계를 빌드 서비스에 싣는 일과 결과를 읽는 일을 맡는다.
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

// Build는 build 단계 스크립트다. adapter는 다음을 정한다.
//
//   - secret_store_name, read_hub_token: Docker Hub 토큰을 두는 곳의 이름과, 토큰을 표준 출력에 쓰는 함수
//   - registry_name, registry_user, read_registry_password: 앱 이미지 레지스트리의 이름과 로그인 사용자,
//     암호를 표준 출력에 쓰는 함수
//   - prove_build <서버 호스트>: 그 서버에 이 빌드의 신원을 증명하는 값을 표준 출력에 쓰는 함수. 서버의 빌더가 deploy.BuildVerifier로
//     확인한다. 값은 줄바꿈과 따옴표가 없고, 자격 증명 주소를 막기 전에 한 번 만들어 소스를 다 받을 때까지 쓴다
//   - block_build_credentials: 처음에 한 번 불린다. 빌드 컨테이너가 빌더의 자격 증명 주소에 닿지 못하게 하고, 빌더 셸에도
//     필요 없는 주소는 OUTPUT에서 빌드 내내 막는 함수
//   - credential_access -I|-D: 빌더 셸의 자격 증명 주소를 OUTPUT에서 막거나 푸는 함수. 저장소 받기와 docker build
//     동안에는 막혀 있고, 레지스트리 로그인과 게시 동안에만 풀린다. 실패한 빌드는 막힌 채 끝날 수 있다.
//
// 사용자의 빌드 단계(빌더 셸의 네트워크를 쓰는 Git·BuildKit 원격 소스 포함)는 빌더의 자격 증명에 닿지 않아야 한다.
// 공통 스크립트는 빌드 컨테이너에서 169.254.169.254를 막기만 하고, 빌더 셸의 차단은 어댑터가 정한다. AWS CodeBuild는
// 자격 증명이 169.254.170.2에서 오므로 그 주소를 credential_access로 여닫고 169.254.169.254는 빌드 내내 막는다.
// 자격 증명이 169.254.169.254에서 오는 클라우드(GCP·Azure·OCI)의 어댑터는 이 주소를 빌드 내내 막지 말고
// credential_access로 여닫는다. 그 주소가 DNS도 맡으면 53번은 빌더 셸과 컨테이너(block_build_credentials에서 공통
// 차단 앞에 허용 규칙 추가) 모두 열어 둔다.
//
// 함수는 실패를 0이 아닌 종료값으로 알리고, 비밀값을 표준 오류에 쓰지 않는다.
func Build(adapter string) string { return withoutComments(adapter + identity + build) }

// StartLogs는 로그를 켠 빌드의 build 단계 전 스크립트다. adapter는 다음을 정한다.
//
//   - fetch_helper <이미지> <파일>: 이미지 안의 /liftoff-buildlog를 파일로 꺼내는 함수. 로그인 정보 같은 임시 파일은
//     <파일>의 폴더 안에만 두고 지운다(그 폴더는 받은 뒤 통째로 지운다). 전체가 60초로 제한된 새 bash에서 셸 함수만
//     넘겨받아 실행되므로 내보내지 않은 변수는 쓰지 못한다. 시간이 지나면 프로세스 그룹이 TERM을 받고 5초 뒤 KILL된다.
//     컨테이너처럼 폴더 밖에 남는 것은 trap으로 지운다. 안에서 timeout을 쓰면 그룹이 갈라져 함께 끝나지 않는다.
//   - prove_build <서버 호스트>: Build의 것과 같다. 로그 토큰을 받을 때 쓴다
//   - registry_account <레지스트리 호스트>: 로그에서 가릴 계정 이름을 표준 출력에 쓰는 함수. 없으면 아무것도 쓰지 않는다.
func StartLogs(adapter string) string { return withoutComments(adapter + identity + startLogs) }

// FinishLogs는 로그를 켠 빌드의 build 단계 뒤 스크립트다.
func FinishLogs() string { return withoutComments(finishLogs) }

var commentLine = regexp.MustCompile(`(?m)^[ \t]*#.*\n`)

// withoutComments는 주석만 있는 줄을 뺀다. 스크립트는 빌드를 시작하는 요청에 실리고 그 크기에는 상한이 있다(CodeBuild는
// 25,600자). 스크립트에는 줄이 #로 시작하는 문자열이나 here-document를 쓰지 않는다.
func withoutComments(script string) string { return commentLine.ReplaceAllString(script, "") }
