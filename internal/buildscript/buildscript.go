// Package buildscript는 외부 빌더 안에서 도는 bash 빌드 스크립트 중 클라우드와 무관한 부분이다: 저장소 받기, Docker 빌드와
// 게시, 로그 처리기(cmd/liftoff-buildlog)로 명령 실행·가릴 값 등록·로그 전송. 클라우드별 빌더는 아래의 셸 함수와 변수를
// 정하는 어댑터만 넘기고, 단계를 빌드 서비스에 싣는 일과 결과를 읽는 일을 맡는다.
package buildscript

import _ "embed"

var (
	//go:embed build.sh
	build string
	//go:embed start_logs.sh
	startLogs string
	//go:embed finish_logs.sh
	finishLogs string
)

// Build는 build 단계 스크립트다. adapter는 다음을 정한다.
//
//   - secret_store_name, read_hub_token: Docker Hub 토큰을 두는 곳의 이름과, 토큰을 표준 출력에 쓰는 함수
//   - registry_name, registry_user, read_registry_password: 앱 이미지 레지스트리의 이름과 로그인 사용자,
//     암호를 표준 출력에 쓰는 함수
//   - block_build_credentials: 빌드 컨테이너가 빌더의 자격 증명 주소에 닿지 못하게 하는 함수
//   - credential_access -I|-D: 빌더 셸의 자격 증명 접근을 막거나 푸는 함수
//
// 함수는 실패를 0이 아닌 종료값으로 알리고, 비밀값을 표준 오류에 쓰지 않는다.
func Build(adapter string) string { return adapter + build }

// StartLogs는 로그를 켠 빌드의 build 단계 전 스크립트다. adapter는 다음을 정한다.
//
//   - fetch_helper <이미지> <파일>: 이미지 안의 /liftoff-buildlog를 파일로 꺼내는 함수. 로그인 정보 같은 임시 파일은
//     <파일>의 폴더 안에만 두고 지운다(그 폴더는 받은 뒤 통째로 지운다). 전체가 60초로 제한된 새 bash에서 셸 함수만
//     넘겨받아 실행되므로 내보내지 않은 변수는 쓰지 못한다. 시간이 지나면 프로세스 그룹이 TERM을 받고 5초 뒤 KILL된다.
//     컨테이너처럼 폴더 밖에 남는 것은 trap으로 지운다. 안에서 timeout을 쓰면 그룹이 갈라져 함께 끝나지 않는다.
//   - registry_account <레지스트리 호스트>: 로그에서 가릴 계정 이름을 표준 출력에 쓰는 함수. 없으면 아무것도 쓰지 않는다.
func StartLogs(adapter string) string { return adapter + startLogs }

// FinishLogs는 로그를 켠 빌드의 build 단계 뒤 스크립트다.
func FinishLogs() string { return finishLogs }
