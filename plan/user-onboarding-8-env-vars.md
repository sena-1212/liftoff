상위: `spec/user-onboarding-8-env-vars.md`

# user-onboarding-8-env-vars

## 작업 순서
PR 두 개로 나눈다. PR 1은 서버·에이전트·빌드(1~6), PR 2는 화면(7~8)이다.

- [x] 1. **저장**
  - 새 표 `app_env_versions`: 저장할 때마다 앱의 변수 전체를 새 버전 한 행으로 둔다. 변수마다 이름, 종류, 암호문, 비교값을 갖고, 암호문은 앱 ID와 변수 이름에 묶어 다음 버전으로 그대로 옮길 수 있게 한다. 행에는 전체 지문, 빌드 지문(일반 변수만), `PORT` 번호를 둔다.
  - 비교값: 일반 변수는 암호화 키로 만든 HMAC(이름과 값), 비밀값은 넣을 때마다 새 난수다. HMAC은 `secretbox`에 더한 함수가 같은 키에서 갈라 낸 키로 만든다. 지문은 비교값을 이름순으로 모은 해시라, 값을 풀지 않고 SQL에서 비교한다.
  - `apps.env_version_id`는 저장된 버전, `deployments.env_version_id`와 `deployments.port`는 배포가 고정한 값이다. 버전이 NULL이면 변수가 없고, 지문은 변수가 0개인 버전과 같게 본다. 값을 지울 때는 변수 목록(이름, 암호문, 비교값)을 비우고 비운 시각을 적어, 변수가 없던 버전과 구별한다. 아래에서 "비운다"는 이것이다.
  - 저장은 앱 행을 잠그고 지금 버전에 바뀐 변수만 합친다. 배포가 쓴 적 없는 직전 버전은 바로 비운다.
- [x] 2. **배포에 고정(`startNext`)**
  - 헬스체크 대기를 고정하는 자리에서 버전과 포트를 함께 적는다. 롤백과 재개는 원본 배포의 버전을, 나머지는 `apps`의 버전을 쓴다. 이어받기와 다시 띄우기는 배포에 적힌 것을 쓴다.
  - 프록시 재등록은 서비스 중인 배포의 포트를 쓴다. 이 기능 전의 배포는 포트가 NULL이므로 `apps.port`를 쓴다.
- [x] 3. **새 배포 종류 `env_change`**
  - 접수: 지금 값을 쓰는 배포(push, 최신 커밋, 다시 배포, 환경 변수 변경)가 대기 중이면 그 ID를 돌려준다. 아니면 서비스 중인 버전(없으면 재개하려던 버전)의 커밋을 적어 새로 만든다(둘 다 없으면 빈 값). 새 push나 최신 배포에 밀리는 것은 다시 배포와 같다. 빌드 시간 확인은 빌드가 필요할 때만 한다.
  - 시작: `startNext`가 앱 행을 잠근 채 서비스 중인 배포(없으면 재개하려던 배포)에서 커밋과 커밋 메시지를 다시 읽고, 빌드 지문이 같으면 이미지도 적어 빌드를 건너뛴다. 둘 다 없으면 잠그기 전에 `BeforeBuild`가 읽어 넘긴 최신 커밋을 빌드한다.
  - 빌드가 필요한지는 `store.SQLNeedsBuild` 한 곳에서 정한다. 대기 중인 `env_change`는 지문으로, 시작한 뒤에는 이미지가 적혔는지로 본다. 종류만 보던 빌드 줄 계산(`sqlAhead`)도 이 조건을 쓴다. 거기서는 배포와 앱의 별칭이 다르므로 `ahead()`의 치환으로 바꿔 넣는다. 서비스 중인 버전이 없으면 빌드가 필요하다고 본다(NULL이 되지 않게). 빌드가 필요 없어진 배포는 `wait_build_slot` 표시가 남아 있어도 바로 시작한다.
  - 적용되지 않은 변경(저장된 지문이 서비스 중인 배포의 지문과 다름)이 있으면 "이미 서비스 중"으로 건너뛰지 않는다. GitHub를 확인하는 동안 저장했을 수 있으므로 `DeferOrFinish`가 앱 행을 잠근 채 다시 보고, 변경이 있으면 대기로 둔 채 차례를 놓는다.
- [x] 4. **롤백과 정리**
  - 이미지와 지문이 모두 같을 때만 "이미 서비스 중"으로 거절한다. 내용을 비운 버전은 `ErrImageNotRetained`로 거절한다.
  - `PrunePlan`은 (이미지, 버전) 쌍으로 최근 보관 수만큼 남기고, 남긴 쌍의 이미지와 값을 지킨다. 이미 정리한 이미지나 비운 버전의 쌍은 세지 않는다. 서비스 중, 재개할 버전, 끝나지 않은 배포와 그 원본, 저장된 버전도 지킨다. 나머지는 같은 트랜잭션에서 비운다.
  - `FinishDelete`에서 그 앱의 값을 모두 비운다. 이전 서버가 삭제를 끝냈을 수 있어, 매일 도는 정리에서도 삭제가 끝난 앱의 값을 비운다.
- [x] 5. **값 전달**
  - 새 API: `POST /agent/v1/commands/{id}/env`는 그 머신과 에이전트에 전달됐고 끝나지 않은 명령에, `POST /build/v1/env`는 신원을 증명한 실행 중인 빌드에 배포가 고정한 값을 준다. 명령에는 "변수가 있음" 표시만 넣는다.
  - 주는 조건: 빌드는 저장소 자격 증명과 같다. 실행 명령은 같은 머신과 에이전트의 `delivered`나 `started`이고, 명령의 세대가 앱의 세대와 같고, 배포가 진행 중일 때다.
  - 받지 못했을 때: 다시 시도하는 횟수와 시간은 자격 증명과 같다. 경로를 모르는 서버의 404도 다시 시도한다(되돌리는 중에는 이전 서버가 답할 수 있다). 신원을 인정받지 못한 401은 바로 실패다. 자격 증명과 달리 둘 다 "변수 없음"으로 보지 않는다. 끝내 받지 못하면 새로 빌드하거나 다시 띄우지 않고 실패로 끝낸다. `SourceCredentialUnreachable`은 새 빌드를 시작하게 하므로 실패 문구를 따로 둔다. 서버가 값을 풀 수 없을 때는 다시 시도하지 않는 오류로 답한다. 재개의 재시도와, 에이전트가 멈춰 끊긴 것을 중단으로 보는 것은 지금과 같다.
  - 옛 에이전트: 표시가 있는 명령은 에이전트에 넘길 때만 종류 이름을 `start_env`, `build_env`로 바꾼다. 옛 에이전트는 모르는 종류라고 답해 실패로 끝난다. DB의 명령 종류는 그대로다. 새 에이전트는 받자마자 이름을 `start`, `build`로 되돌리고, 값을 받을지는 이름이 아니라 표시로 정한다.
  - 에이전트 실행: 이미지를 받은 뒤, 실행 허락을 묻기 전에 값을 받는다. 최대 2분이 걸려 허락 기한 안에서는 받을 수 없다. `PORT`는 배포에 고정한 포트로 한 번만 준다.
  - 빌드: 일반 변수는 `--build-arg`, 비밀값은 소스 폴더 밖의 권한 0600 파일과 `--secret id=<이름>,src=<파일>`로 준다. 비밀값은 `docker build` 전에 로그 전송과 실패 요약 양쪽의 가림 목록에 넣고, 파일은 빌드가 끝나면 지운다. 에이전트 빌드는 비밀값이 있으면 `--no-cache`도 쓴다.
  - CodeBuild는 소스를 받은 직후에 값을 받는다(신원 증명이 15분 동안만 유효하다). 셸의 `$(...)`는 끝의 줄바꿈을 지우므로 값은 파일로 옮긴다.
  - 변수가 있는 앱인데 CodeBuild에 줄 주소(`LIFTOFF_PUBLIC_URL`)가 없으면 빌드를 시작하지 않고 Liftoff 쪽 문제로 실패한다.
- [x] 6. **사용자 API와 문서**
  - `GET /api/apps/{name}/env`(주인), `PATCH`(승인된 주인, 바꿀 것과 지울 것만), `POST …/env/deployments`(승인된 주인), 앱 만들기 요청의 `env`. 앱 응답에는 적용되지 않은 변경이 있는지만 더한다. 관리자 API는 바꾸지 않는다.
  - 바꾸는 요청은 지금의 앱 API처럼 `?id=`도 확인하고, 일반 변수를 비밀값으로 바꿀 때는 값을 다시 보내지 않아도 된다.
  - 저장과 배포는 요청 두 개다.
  - `docs/design.md`, `docs/operations.md`, `spec/user-onboarding-6-app-status.md` 기준 17.
- [ ] 7. **화면 시안**: 환경 변수 화면, 앱 만들기, 적용되지 않은 변경 표시의 그림을 먼저 보이고 승인받는다. PR 1과 함께 진행한다. 맡길 때 사용자가 정한 브리핑 원문과 참고 저장소 7개를 그대로 넘긴다.
- [ ] 8. **화면 구현**: `.env` 읽기는 화면에서 하고 서버가 다시 검사한다. 이력에 "환경 변수 변경"을 더한다.

## 테스트
- 기대값은 spec의 완료 기준에서 쓰고, 명령은 spec의 `## 검증 방법`을 따른다. 지금 있는 롤백, 이미지 정리, 빌드 자리, 이어받기 시험은 고치지 않고 통과해야 한다.
- 큐와 러너: 기준 2~4, 6, 7, 9, 10, 12~14를 서버 두 대와 중단 지점(빌드, 실행, 전환)마다 본다. 빌드 자리는 빌드하는 `env_change`와 하지 않는 `env_change`를 나눠 본다. GitHub를 확인하는 동안 "저장하고 배포"를 눌러도 새 값이 배포되는지 본다.
- 빌더 둘: 여러 줄 값, 줄바꿈으로 끝나는 값, 빈 값, `PATH`·`HOME` 같은 이름, 비밀값만 바꾼 다시 빌드, 만든 이미지의 파일과 기록에 비밀값이 없는 것.
- 전달(기준 24, 26, 27): 다른 머신, 다른 에이전트, 끝난 명령, 취소된 배포, 이전 빌드 시도는 거절된다. 옛 에이전트는 새 명령 이름을 모르는 가짜 에이전트로, 이전 서버는 404로 본다. `LIFTOFF_PUBLIC_URL`이 없는 경우도 본다.
- 유출과 정리(기준 23, 25): 시험용 비밀값으로 기준 23의 과정과, 비밀값을 출력하고 실패하는 빌드를 거친 뒤 DB의 모든 표, 서버와 에이전트의 로그, 빌드 요청에서 원문과 base64를 찾는다. 앱 삭제, 실패, 취소, 보관 수를 넘긴 뒤에는 암호문도 없는지 본다.
- 이전 서버: 출시된 서버의 조회문으로 대기 중, 빌드 중, 이미지로 실행 중인 `env_change`를 끝까지 처리한다.
- e2e: `TestUserAppEnv`와 고친 코드를 지나는 롤백, 이어받기, 이미지 정리 시험. 구현 끝에 전체를 한 번 돌린다.
- 일부러 망가뜨려 보는 확인은 3건: 배포에 버전 고정, 관리자 응답에 이름이 없는 것, 빌드 출력의 비밀값 가림.

## 결정·메모
- 변수마다 이력을 두지 않고 앱의 변수 전체를 한 버전으로 둔다 — 배포, 롤백, 정리가 ID 하나로 끝난다 — 틀렸을 때 비용: 저장할 때마다 최대 약 100KB를 새로 쓴다.
- 변수 이름은 암호화하지 않는다 — spec 기준 23이 막는 것은 값이고, 키를 잃어도 이름을 보고 다시 넣을 수 있다 — 틀렸을 때 비용: DB를 읽는 사람은 이름을 본다.
- `PORT` 번호는 평문으로 둔다 — 서버가 연결할 때 쓰고 지금도 명령 기록에 남는다. spec 기준 23에서 뺐다(12-25 승인) — 틀렸을 때 비용: 없음(비밀이 아니다).
- 실패한 재개가 다음 재시도를 기다리는 동안 "저장하고 배포"를 누르면 재시도보다 먼저, 재개하려던 버전의 커밋을 새 값으로 배포한다. spec 요구 3과 기준 14에 이 예외를 적었다(12-25 사용자 결정으로 최신 커밋에서 바꿈) — 재시도에는 횟수 제한이 없어 기다리게 하면 배포가 계속 막힐 수 있고, 환경 변수만 바꿨는데 새 코드까지 나가면 안 된다 — 틀렸을 때 비용: 재개하려던 버전의 코드 자체가 고장이면 이 배포도 실패해 최신 커밋 배포를 눌러야 한다.
- 새 배포 종류를 켜고 끄는 설정을 두지 않는다(REVIEW.md R-06의 예외, 12-25 승인) — 화면이 모든 서버보다 뒤에 나와 그 전에는 API를 직접 부를 때만 생기고, 이전 서버는 모르는 종류를 적힌 커밋의 빌드로 끝낸다 — 틀렸을 때 비용: 이전 버전으로 되돌리면 그 배포가 변수 없이 뜬다.
- 이전 버전은 (이미지, 버전) 쌍으로 센다 — spec 요구 7 — 틀렸을 때 비용: 비밀값만 자주 바꾸면 롤백할 수 있는 이전 이미지가 준다. 정리된 이미지는 보관 수를 늘려도 되살아나지 않아 다시 배포해야 한다.
- 비밀값이 있는 에이전트 빌드는 `--no-cache`다 — Docker는 비밀값이 바뀌어도 캐시를 다시 쓴다 — 틀렸을 때 비용: 에이전트 빌드만 느려진다. 운영의 CodeBuild는 원래 캐시가 없다.
- 변수가 하나도 없으면 버전을 만들지 않고 `apps.env_version_id`를 NULL로 둔다 — "변수가 있음"을 버전이 있는지만으로 알 수 있다 — 틀렸을 때 비용: 없음(지문이 같다).
- 지문이 그대로인 저장은 새 버전을 만들지 않는다 — 같은 내용을 다시 쓰지 않는다 — 틀렸을 때 비용: 없음.
- 대기 중인 환경 변수 변경과 같은 커밋의 push는 건너뛰지 않고 그 변경을 대신한다 — 환경 변수 변경의 커밋은 시작할 때 바뀔 수 있어, 다른 커밋이 배포되는 동안 되돌린 push가 사라질 수 있다 — 틀렸을 때 비용: 드물게 빌드를 한 번 더 한다.
- 배포 종류의 제약은 0036에서 `NOT VALID`로 만들고 0037에서 확인한다 — 쌓인 배포 기록을 읽는 동안 쓰기를 막지 않는다 — 틀렸을 때 비용: 없음.
- 실행 명령이 값을 받을 때 서버가 "진행 중이 아님"이라고 답하면 실패로 알리지 않고 허락을 물어 무효로 끝낸다 — 이미지를 받는 사이 다른 서버가 이어받은 배포가 실패로 확정되지 않게 한다 — 틀렸을 때 비용: 없음(허락받지 못하면 띄우지 않는다).
- 값을 풀 수 없거나 비운 버전이면 409 `env_unreadable`로 답한다 — 에이전트와 빌드 스크립트가 다시 묻는 상태 코드가 아니다 — 틀렸을 때 비용: 키가 다른 서버가 섞여 있으면 다른 서버에 다시 묻지 않고 실패한다.
- 주인의 앱 응답에 `env_unapplied`와 함께 `env_deploying`(지금 저장된 값을 쓰는 배포가 대기 중이거나 진행 중인지)을 준다 — 배포 중에 다시 저장하면 화면이 "적용 전" 안내를 다시 보여야 한다. 배포 하나가 아니라 앱에 두면 진행 중과 대기 중이 함께 있어도 한 값으로 답한다 — 틀렸을 때 비용: 어느 배포가 새 값을 쓰는지는 따로 알 수 없어 필드를 더해야 한다.
- 변수를 쓴 배포가 실패하면 관리자 응답에서 이유의 세부값(빌드 출력, 포트)을 빼고 코드만 준다 — spec 요구 7이 관리자에게 이름도 값도 보이지 않게 하는데 Dockerfile이 출력한 값과 `PORT`가 거기 들어간다 — 틀렸을 때 비용: 관리자는 그 배포의 실패 세부값을 API로 볼 수 없다(지금 화면은 쓰지 않는다).
- 저장 요청의 답은 저장된 변수 전체다(보기와 같은 모양) — 다른 화면에서 저장한 것도 합쳐진 결과를 다시 묻지 않고 보일 수 있다 — 틀렸을 때 비용: 없음.
- 풀 수 없는 일반 변수는 이름만 돌려준다 — 키가 바뀐 뒤에도 주인이 무엇을 다시 넣어야 하는지 볼 수 있다 — 틀렸을 때 비용: 화면이 값이 없는 일반 변수를 다뤄야 한다.
- 비밀값은 앞뒤 공백을 뗀 값도 로그에서 가린다 — 셸이 따옴표 없이 출력하면 공백이 빠진 값이 남는다 — 틀렸을 때 비용: 공백을 뗀 값과 같은 글자가 로그에 있으면 함께 가려진다.

## 확인한 결과
- 1단계: `go test -race -tags liftoff_test ./internal/appenv ./internal/store` 통과(기준 8, 11, 15, 17, 18, 21의 저장 부분).
- 2단계: `go test -race -tags liftoff_test ./internal/queue ./internal/remote ./internal/store` 통과. `TestDeploymentsKeepTheirEnv`, `TestRunnerRegistersServingPort`(기준 7, 12, 14의 고정 부분).
- 3단계: `go test -race -tags liftoff_test ./internal/queue ./internal/remote ./internal/store ./internal/appaccess ./internal/api` 통과. `internal/queue/env_test.go`(기준 2~4, 6, 8~10, 12, 14, 28), `TestRunnerContinuesInterruptedDeployment/env_change*`(기준 12), `TestMigrateEnv`(기준 28).
- 4단계: `go test -race -tags liftoff_test ./internal/queue ./internal/store ./cmd/liftoff-server`와 러너의 정리·롤백·삭제 시험 통과. `TestEnvRetentionAndRollback`(기준 14, 25), `TestEnvOfPausedAndDeletedApps`(기준 25).
- 5단계: `go test -race -tags liftoff_test`로 `internal/{protocol,agent,dockerrt,deploy,buildscript,awsbuild,logship,api,remote}`, `cmd/liftoff-buildlog` 통과(remote 114개, api 154개, awsbuild 65개), `scripts/check.sh` 통과. `internal/api/deployenv_test.go`(기준 12, 24, 26, 27), `internal/agent/env_test.go`(기준 12, 23, 26, 27), `internal/dockerrt/env_test.go`와 `internal/awsbuild/script_env_test.go`(기준 5, 13, 17, 23, 26, 27), `TestDeploymentWithoutEnvFails`(기준 26, 27). CodeBuild의 빌드 스크립트를 실제 `docker build`로 한 번 돌려, 적은 변수만 보이고 이미지의 파일과 기록에 비밀값이 없는 것을 봤다.
- 재개 재시도 중의 "저장하고 배포"(고친 기준 14): `go test -race -tags liftoff_test`로 `internal/queue`(200개), `internal/store`, `internal/appaccess` 통과, `scripts/check.sh` 통과. `TestEnvChangeAfterRestore`, `TestEnvChangeBeforeRestoreRetry`(비밀값과 일반 변수, 성공과 실패), `TestEnvChangeWhenRestoreRetryRunsFirst`, `TestEnvChangeAfterNewRestore`.
- 6단계: `go test -race -tags liftoff_test`로 `internal/api`(160개), `internal/store` 통과, `scripts/check.sh` 통과. `internal/api/userenv_test.go`: `TestUserEnvSaveAndRead`(기준 2, 11, 18, 20), `TestUserEnvRejections`(기준 15), `TestUserEnvAccess`(기준 21, 22, 29), `TestUserEnvDeployment`(기준 2, 8, 9), `TestAdminResponsesHaveNoEnv`(기준 20), `TestCreateUserAppWithEnv`(기준 1, 15).
- 실제 에이전트·Docker·프록시: `make e2e RUN='^TestUserAppEnv$'` 통과(59초, 기준 1, 3, 5, 6, 7, 10, 17, 23). 이어받은 뒤의 DB와 로그는 `TestDeploymentEnvAcrossTakeover`가 본다(기준 23).
- 이전 서버로 되돌리기(기준 28): 이전 서버의 실제 코드(main `c28ad23`)를 따로 받아 새 스키마 DB에서 한 번 돌렸다. 이전 서버 프로그램이 뜨고, 변수가 없는 앱이 배포되고, 대기 중(비밀값, 일반 변수)과 진행 중(이미지로 실행, 빌드)인 `env_change`를 모두 끝낸 뒤 다음 push를 배포했다.
- 망가뜨려 보기: 배포에 고정한 버전 대신 저장된 버전을 주면 `TestDeploymentEnvWhileRunning`이, 관리자 응답에 실패 세부값을 그대로 두면 `TestAdminResponsesHaveNoEnv`가, 빌드 출력의 비밀값을 가리지 않으면 `TestBuildLogHidesSecretEnv`가 실패했다.
- `make lint` 0건, `make test` 모두 통과, `make e2e` 전체 60개를 두 묶음으로 나눠 함께 돌려 46개 통과, 14개는 따로 켜야 도는 시험(프록시 동작 확인, 무작위 고장)이라 건너뜀, 실패 0.
- 리뷰 반영: `go test -race -tags liftoff_test`로 `internal/{deploy,agent,dockerrt,awsbuild,logship,buildscript}`, `cmd/liftoff-buildlog` 통과. `TestSecretsPrintedWithoutSurroundingSpace`(기준 23)는 고치기 전에 실패했다.
- 로그를 보내지 못하는 빌드(기준 23): `go test ./internal/awsbuild -run TestBuildScriptHidesSecretEnv` 통과. 로그 토큰이 없을 때, 전송 프로세스가 준비되지 않았을 때, 비밀값 등록이 실패했을 때 모두 값이 남지 않는다. 등록 실패 처리를 빼면 `TestBuildScriptHidesSecretEnvWithoutLogs`가 실패했다.
