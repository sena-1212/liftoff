상위: `spec/user-onboarding-6-app-status.md`

# user-onboarding-6-app-status

> 이후 바뀜: 빌드 시간은 매달 1일이 아니라 매달 가입한 날에 초기화한다(→ `spec/build-minutes-signup-cycle.md`).

> 이후 바뀜: 앱 화면은 서비스 중인 버전과 마지막 배포 대신 최근 배포 5건을 보인다(2026-12-25 사용자 결정 → spec의 요구 1~3).

## 바뀌는 파일
서버
- `internal/store/migrations/0021_app_status.sql`(새 파일)
- `internal/store/deployments.go`, `internal/store/apps.go`, `internal/store/limits.go`(새 파일), `internal/store/*_test.go`
- `internal/deploy/deploy.go`, `internal/deploy/switch.go`, `internal/deploy/reason.go`(새 파일), `internal/deploy/redact.go`(새 파일), `internal/deploy/*_test.go`
- `internal/protocol/protocol.go`, `internal/agent/agent.go`, `internal/agent/retire.go`, `internal/agent/*_test.go`
- `internal/dockerrt/builder.go`, `internal/dockerrt/runtime.go`, `internal/dockerrt/*_test.go`
- `internal/awsbuild/build.sh`, `internal/awsbuild/builder.go`, `internal/awsbuild/testclients.go`(새 파일, 시험 빌드 전용), `internal/awsbuild/*_test.go`
- `internal/kamalproxy/kamalproxy.go`, `internal/kamalproxy/*_test.go`
- `internal/github/repositories.go`, `internal/github/*_test.go`
- `internal/appaccess/access.go`, `internal/appaccess/*_test.go`
- `internal/queue/turn.go`, `internal/queue/requests.go`, `internal/queue/queue.go`, `internal/queue/offline.go`, `internal/queue/buildlimit.go`(새 파일), `internal/queue/*_test.go`
- `internal/remote/runner.go`, `internal/remote/remote.go`, `internal/remote/offline.go`, `internal/remote/queue.go`, `internal/remote/*_test.go`
- `internal/api/api.go`, `internal/api/userapps.go`, `internal/api/actions.go`, `internal/api/userdeploy.go`(새 파일), `internal/api/*_test.go`
- `cmd/liftoff-server/main.go`, `cmd/liftoff-server/login.go`, `cmd/liftoff-server/*_test.go`

화면
- `web/src/App.tsx`, `web/src/api.ts`
- `web/src/screens/AppDetail.tsx`(새 파일), `web/src/screens/AppDetail.module.css`(새 파일), `web/src/screens/appDetailQueries.ts`(새 파일), `web/src/screens/Home.tsx`, `web/src/screens/NewApp.tsx`
- `web/src/components/DeploymentReason.tsx`(새 파일), `web/src/components/DeploymentReason.module.css`(새 파일), `web/src/components/BuildUsage.tsx`(새 파일), `web/src/components/BuildUsage.module.css`(새 파일), `web/src/components/AppStatus.tsx`, `web/src/components/AppFrame.tsx`, `web/src/deploymentText.ts`(새 파일)
- `web/src/screens/Home.module.css`, `web/src/screens/newAppQueries.ts`
- `web/src/test/server.ts`, `web/src/App.test.tsx`

e2e
- `test/e2e/appstatus_test.go`(새 파일), `test/e2e/userapps_test.go`

문서
- `docs/design.md`, `docs/operations.md`, `intent/user-onboarding.md`, `plan/user-onboarding-6-app-status.md`, `plan/queue-command-ack.md`

기타
- `.gitleaksignore`

## 작업 순서
- [x] 1. **스키마와 사용자 한도.**
  - `0021_app_status.sql`(열은 모두 NULL 허용)
    - `deployments`: `origin`, `reason_code`, `reason_detail jsonb`, `commit_message`, `build_started_at`, `build_finished_at`, `build_minutes`, `build_charge`(`charged`·`waived`), `build_charged_at`
    - `users`: `app_limit`, `build_concurrency`, `monthly_build_minutes`
    - 인덱스: `(app_id, build_charged_at) WHERE build_charge='charged'`, 빌드 자리를 찾는 `(app_id) WHERE build_started_at IS NOT NULL AND build_finished_at IS NULL`
  - `origin`은 기록을 만드는 모든 곳이 적는다(`push`·`app_create`·`user`·`token`·`admin`·`system`). NULL(이전 버전이 만든 기록)은 출처를 알 수 없으므로 빌드 자리·시간에 세지도 막지도 않는다. 출시 중에 옛 서버가 만든 기록도 같다.
  - `store.LimitsFor(tx, userID, LimitDefaults)`가 `coalesce(users.<열>, 기본값)`으로 한도를 정한다. 앱 수 상한(`CreateUserApp`), 동시 빌드·빌드 시간 판단, API 응답이 모두 이 함수만 쓴다.
  - `store.BuildUsage(tx, userID, now)`: 주인의 앱 기록 가운데 이번 달(Asia/Seoul 1일 0시부터) `charged` 분의 합과 초기화 시각.
  - 파일: `internal/store/migrations/0021_app_status.sql`, `internal/store/deployments.go`, `internal/store/apps.go`, `internal/store/limits.go`, `internal/store/*_test.go`, `internal/queue/requests.go`, `internal/queue/offline.go`
  - 확인: `make test PKG=./internal/store/` — 한 사용자에게만 넣은 값이 그 사용자에게만 적용, 한국 시간 월 경계의 합, 마이그레이션 위·아래와 이전 단계 데이터 업그레이드
- [x] 2. **이유 코드와 가리기.**
  - `deploy.ReasonCode`와 `deploy.Failure{Code, Detail}`을 더한다. 사용자 쪽·진행 결과·대기 코드는 spec 완료 기준 10~15의 이유마다 하나씩 둔다. `Detail`에는 보여도 되는 값만 담는다(가린 빌드 출력 끝, 제한 시간, 포트·경로, 초기화 시각).
  - 코드가 없는 실패는 저장할 때 `liftoff`로 확정한다. 빌드 서비스·레지스트리·프록시·에이전트 실패는 코드를 붙이지 않는다. 그래서 새 실패도 내부 문구가 새지 않고, 빌드 시간 판단(5)과 화면이 같은 값을 본다.
  - 코드를 붙이는 곳: `appaccess` 빌드 전 확인, `dockerrt` 빌더·컨테이너 시작, `build.sh`의 `LIFTOFF_FAILURE`(코드 필드 추가)와 `awsbuild`, 큐의 건너뜀·취소·대기 경로, 머신 연결 대기(머신 이름을 코드로 바꿈).
  - 전달: 에이전트 결과(`protocol`)에 코드·세부값을 더하고 `remote`가 배포 결과까지, 큐가 기록까지 넘긴다. 전환은 `kamalproxy`·`deploy/switch.go`에서 준비 확인 실패(`health_failed`)와 프록시 오류를 나누고, settle로 다시 확정할 때도 처음 이유를 둔다. 옛 에이전트는 코드를 비워 보내므로 `liftoff`다.
  - 가리기는 `deploy.Redact` 하나로 두 빌더가 출력이 생기는 곳에서 쓴다. `build.sh`가 `tee`로 원문을 stderr에 내보내는 것을 없애고 가린 결과만 남긴다. 로그·명령 결과·기록 어디에도 가리기 전 출력이 남지 않는다.
  - 파일: `internal/deploy/deploy.go`, `internal/deploy/switch.go`, `internal/deploy/reason.go`, `internal/deploy/redact.go`, `internal/deploy/*_test.go`, `internal/protocol/protocol.go`, `internal/agent/agent.go`, `internal/agent/*_test.go`, `internal/dockerrt/builder.go`, `internal/dockerrt/runtime.go`, `internal/dockerrt/*_test.go`, `internal/awsbuild/build.sh`, `internal/awsbuild/builder.go`, `internal/awsbuild/*_test.go`, `internal/kamalproxy/kamalproxy.go`, `internal/kamalproxy/*_test.go`, `internal/appaccess/access.go`, `internal/appaccess/*_test.go`, `internal/remote/remote.go`, `internal/remote/runner.go`, `internal/queue/requests.go`, `internal/queue/turn.go`, `internal/queue/queue.go`, `internal/store/deployments.go`
  - 확인: `make test PKG='./internal/deploy/ ./internal/dockerrt/ ./internal/awsbuild/ ./internal/kamalproxy/ ./internal/appaccess/ ./internal/agent/ ./internal/remote/'` — 같은 실패를 두 빌더 경로로 만들면 같은 코드·같은 가린 출력, 준비 확인 실패와 프록시 오류가 다른 코드, settle 뒤에도 이유 유지
- [x] 3. **커밋 메시지.**
  - `github.Login.BranchHead`가 커밋 메시지 첫 줄을 함께 돌려준다.
  - 커밋을 정하는 모든 곳(앱 생성, 빌드 전 확인의 시작과 "이미 서비스 중" 건너뜀)이 SHA와 메시지를 함께 적는다. 다시 배포·롤백·관리자 재개·복원 재시도는 원본 기록의 메시지를 이어받는다.
  - 파일: `internal/github/repositories.go`, `internal/github/*_test.go`, `internal/appaccess/access.go`, `internal/remote/queue.go`, `internal/api/userapps.go`, `internal/store/apps.go`, `internal/queue/requests.go`, `internal/queue/turn.go`, `internal/queue/offline.go`
  - 확인: `make test PKG='./internal/github/ ./internal/appaccess/ ./internal/queue/'` — 빌드 직전에 브랜치가 나아가면 바뀐 커밋의 메시지, 복원 재시도도 원본 메시지
- [x] 4. **빌드 자리와 소진(큐).**
  - 빌드 자리: `build_started_at`이 있고 `build_finished_at`이 없는 기록(`origin`이 `token`이거나 NULL이면 제외). `StartChecked`가 자리를 잡을 때 `build_started_at`을 적고, 빌드 종료가 확인될 때(결과 도착, 외부 빌드 종료 확인, 에이전트 명령 유실 판정, `external_build_until` 경과) `build_finished_at`을 적는다.
  - 취소·넘겨받기로 기록이 `running`을 벗어나도 실제 빌드가 끝날 때까지 자리를 센다. 일시 중지·삭제에서만 부르던 `stopBuilds`(중지와 종료 확인)를 넘겨받기와 롤백 취소 뒤에도 부른다. 취소(롤백·일시 중지·삭제)·넘겨받기 때 실행을 허락한 빌드 명령과 외부 빌드 예약·ID가 모두 없으면(자리만 잡고 빌드는 시작 전) 자리를 바로 돌려준다. 외부 빌드 예약만 있으면 `external_build_until`까지 센다. 이미 `waived`인 기록도 종료를 확인할 때 자리를 돌려준다.
  - 판단은 `queue/buildlimit.go` 한 곳에 모은다. 잠금 순서는 앱 행 → 주인 `users` 행이다. 잠근 뒤 사용량과 자리를 새로 읽는다.
    1. 이번 달 사용량이 상한 이상이면 `skipped`, `build_minutes_exhausted`(초기화 시각)로 끝낸다.
    2. 남은 자리는 그 주인의 실행할 수 있는 빌드 대기 기록에 기록 ID 순으로 준다. 이 기록 차례가 아니면 시작하지 않고 `wait_build_slot`을 적은 뒤 차례를 돌려준다. 대기 기록이 새 요청으로 바뀌면 새 ID를 따른다.
  - 차례 후보 SQL은 `wait_build_slot`인데 아직 자리를 받을 수 없는 앱만 뺀다. 소진 판단이 필요한 기록은 빼지 않아 건너뜀으로 끝날 수 있다. 연결 끊김·GitHub 재시도로 시작할 수 없는 대기는 "실행할 수 있는" 대기에서 빼서 뒤 앱을 막지 않는다. 후보와 시작 판단은 같은 SQL 조각을 쓴다.
  - 빌드 자리를 기다리는 동안 점검·복구가 돌게 한다: 재시작 허용 조건(`sqlRestartAllowed`)과 Runner의 판단을 "지금 시작할 수 있는 대기가 없음"으로 바꾼다. 롤백·관리자 재개, 일시 중지·삭제는 자리와 무관하다.
  - 사용자 요청 접수(`RequestDeployLatest`·`RequestRedeploy`)와 앱 생성은 같은 잠금 순서로 사용량을 확인해 소진이면 기록을 만들지 않고 `ErrBuildMinutesExhausted`(초기화 시각)를 돌려준다. 토큰 API 접수는 확인하지 않는다.
  - 파일: `internal/queue/turn.go`, `internal/queue/buildlimit.go`, `internal/queue/queue.go`, `internal/queue/requests.go`, `internal/queue/offline.go`, `internal/remote/runner.go`, `internal/remote/offline.go`, `internal/store/apps.go`, `internal/queue/*_test.go`, `internal/remote/*_test.go`
  - 확인: `make test PKG='./internal/queue/ ./internal/remote/'` — 서버 두 대에서 한 사용자의 앱 세 개를 동시에 배포해도 자리는 상한 이하이고 대기 순서대로 시작, 상한 2면 둘이 함께, 취소·넘겨받기 뒤 CodeBuild가 도는 동안 자리 유지, 연결 끊긴 앱이 다른 앱을 막지 않음, 자리 대기 중 멈춘 컨테이너 재시작과 일시 중지, 토큰 기록은 막히지 않음, 남은 시간 0에서 시작·접수 없음
- [x] 5. **빌드 시간 세기.**
  - 두 빌더가 실제 실행 시작·끝과 끝난 까닭을 공통 결과(`deploy`의 빌드 시간 정보)로 알린다. 에이전트는 `Builder.Build` 앞뒤에서 재고 실패 결과에도 담는다. CodeBuild는 `BatchGetBuilds`의 시작·끝에서 `QUEUED` 단계를 빼고, 중지한 빌드도 종료 확인 때 같은 값을 읽는다.
  - 빌드 자리 반환(4)과 같은 트랜잭션·같은 주인 잠금에서 기록마다 한 번 정한다(`WHERE build_charge IS NULL`). 실행 시간을 분 단위로 올려 `charged`로 적거나, 세지 않는 빌드면 `waived`로 적는다. `build_charged_at`은 확인한 시각이 아니라 실제 빌드가 끝난 시각이라, 결과가 다음 달에 와도 끝난 달에 든다. 한 번 정한 값은 늦게 온 결과가 바꾸지 않는다.
  - 세지 않는 빌드: 코드가 `liftoff`인 실패, 넘겨받기로 끝난 빌드(넘겨받을 때 바로 `waived`), 실행 시간을 끝내 알 수 없는 빌드, `origin='token'`.
  - 파일: `internal/deploy/deploy.go`, `internal/agent/agent.go`, `internal/protocol/protocol.go`, `internal/awsbuild/builder.go`, `internal/remote/runner.go`, `internal/remote/offline.go`, `internal/remote/queue.go`, `internal/queue/queue.go`, `internal/queue/offline.go`, `internal/store/deployments.go`, `internal/remote/*_test.go`, `internal/awsbuild/*_test.go`
  - 확인: `make test PKG='./internal/remote/ ./internal/awsbuild/ ./internal/queue/'` — 빌드 서비스 대기를 뺀 시간, 1분 1초는 2분, 월 경계에 걸친 빌드는 끝난 달, 취소된 빌드는 셈, Liftoff 쪽 실패·넘겨받은 빌드는 0, 두 서버가 같은 빌드를 확정해도 한 번
- [x] 6. **사용자 API.**
  - 새 경로는 `requireApproved`(관리자 포함), 조회는 기존 `requireOwner`를 쓴다. 변경은 트랜잭션에서 주인·앱 ID·이름을 확인한 뒤 접수 조건을 본다(`queue.AppCondition`에 `OwnerID`를 더함). 그래서 남의 앱은 설정 꺼짐·소진보다 먼저 404다.
    - `POST /api/apps/{name}/deployments?id=` — 최신 커밋 배포(꺼진 서버 503)
    - `POST /api/apps/{name}/deployments/{id}/redeploy?id=` — 다시 배포
    - 오류는 토큰 API의 `writeActionError`를 함께 쓰고, 소진은 429 `build_minutes_exhausted`와 `Retry-After`(초기화 시각까지 초)다. 앱 생성도 같다.
  - 응답(목록·상세 같은 형식): 기존 `serving`(bool)은 두고 `serving_version{commit_sha, commit_message, started_at}`과 `service_state`(`serving`·`checking`·`none`)를 더한다. `last_deployment`에 `id`, `trigger`(origin과 kind로 정함, 옛 기록은 kind), 시각, 커밋 메시지, `reason{code, detail}`, `redeployable`을 더하고 `failure_reason`은 뺀다. 목록 최상위와 상세 응답 모두에 `deploy_latest_enabled`, `usage{used_minutes, limit_minutes, reset_at}`를 주고, 목록에는 앱 수 상한도 앱이 없어도 사용자별 값으로 준다. 오류 응답의 `message`는 고정 문구만 쓴다.
  - 서버 설정 `LIFTOFF_USER_BUILD_CONCURRENCY`(기본 1), `LIFTOFF_USER_BUILD_MINUTES`(기본 200)를 `LimitDefaults`로 넘긴다.
  - 파일: `internal/api/api.go`, `internal/api/userapps.go`, `internal/api/actions.go`, `internal/api/userdeploy.go`, `internal/api/*_test.go`, `internal/queue/requests.go`, `cmd/liftoff-server/main.go`, `cmd/liftoff-server/login.go`, `cmd/liftoff-server/*_test.go`
  - 확인: `make test PKG='./internal/api/ ./cmd/liftoff-server/'` — 사용자 두 명·승인 대기·승인 취소·관리자로 각 상태 코드, 남의 앱은 404이고 아무것도 바뀌지 않음, 롤백 미완료 409, 시험용 자격 증명·내부 주소를 넣은 실패에서 응답 어디에도 원문 없음
- [x] 7. **화면.**
  - 앱 화면 `/app/:name`. 목록의 앱 이름이 이 화면으로 간다.
  - 앱 화면: 서비스 중인 버전, 마지막 배포(시작 방식·결과·커밋·시각·이유), "최신 커밋 배포" 버튼, ⋯ 메뉴의 "다시 배포", 빌드 시간 사용량. 열려 있는 동안 상태와 관계없이 5초마다 다시 읽는다(기존 `pollInterval`의 실패·429 늦추기는 그대로).
  - 이유·시작 방식 문구는 `deploymentText.ts` 한 곳에서 코드로 고르고, 목록 요약도 같은 함수를 쓴다. 안내의 우선순위(최신 커밋 배포 꺼짐, 소진, 승인 취소, 일시 중지·삭제)도 여기서 정한다.
  - 소진이면 두 버튼과 만들기 대신 안내·초기화 시각을 보인다. 409·429는 토스트로 안내하고 다시 읽는다.
  - 파일: `web/src/App.tsx`, `web/src/api.ts`, `web/src/screens/AppDetail.tsx`, `web/src/screens/AppDetail.module.css`, `web/src/screens/appDetailQueries.ts`, `web/src/screens/Home.tsx`, `web/src/screens/NewApp.tsx`, `web/src/components/DeploymentReason.tsx`, `web/src/components/DeploymentReason.module.css`, `web/src/components/BuildUsage.tsx`, `web/src/components/BuildUsage.module.css`, `web/src/components/AppStatus.tsx`, `web/src/components/AppFrame.tsx`, `web/src/screens/Home.module.css`, `web/src/screens/newAppQueries.ts`, `web/src/deploymentText.ts`, `web/src/test/server.ts`, `web/src/App.test.tsx`
  - 확인: `make web-check` — 이름이 `new`인 앱을 주소로 열기, 화면을 연 뒤 들어온 push와 성공·실패가 가짜 타이머 10초 안에 보임, 코드별 문구와 72자 자르기, 메뉴 숨김 조건, 소진·꺼짐 안내
- [x] 8. **e2e.**
  - 실제 Docker와 kamal-proxy로 빌드 실패·준비 확인 실패 뒤 이유와 응답 커밋, 다시 배포·최신 커밋 배포(건너뜀 포함), 사용자 요청 뒤 push 자동 배포를 확인한다.
  - 파일: `test/e2e/appstatus_test.go`, `test/e2e/userapps_test.go`
  - 확인: `make e2e RUN='TestAppStatus|TestUserApp|TestRemoval|TestRollback|TestRedeploy|TestTwoServers|TestStoppedServingContainer'`
- [x] 9. **문서와 전체 확인.**
  - `docs/design.md`: 빌드 시간을 세는 기준. `docs/operations.md`: 사용자별 한도를 넣고 지우는 SQL, 출시 순서(마이그레이션 → 서버 전체 → 에이전트, 서버를 바꾸는 동안 옛 서버는 한도를 보지 않음)와 되돌리기(열은 두고 이전 이미지로, 그동안 쌓인 사용량은 유지).
  - 파일: `docs/design.md`, `docs/operations.md`
  - 확인: `make test`, `make lint`, `make web-check` 전체와 8의 `make e2e`, `check-spec`
- [x] 10. **운영 확인(사용자 승인).** 출시 뒤 spec 검증 방법 38의 순서로 확인하고, 운영 DB를 켠 김에 `plan/queue-command-ack.md` A-4 쿼리를 돌려 0건이면 그 항목을 체크한다. 끝나면 `check-spec`을 다시 돌리고 통과하면 6단위를 `완료`로 바꾼다.
  - 파일: `plan/user-onboarding-6-app-status.md`, `plan/queue-command-ack.md`, `intent/user-onboarding.md`
  - 확인: 38의 순서 결과와 A-4 결과를 결정·메모에 남기고 `check-spec` 통과

## 테스트
먼저 `make dev-up`을 띄운다. 시험은 spec의 입력·출력(상태 코드, 응답 필드, 화면 문구, 실제 빌드 시작·끝)으로 확인하고 내부 SQL이나 호출 순서에 묶지 않는다.

| 완료 기준 | 시험 |
|---|---|
| 1~9, 13, 19, 21, 23~24, 26, 31~32 | `make web-check`(`FakeServer`, 가짜 타이머)와 `internal/api` 시험(사용자 두 명·승인 대기·승인 취소·관리자). 7은 0021 이전 형식의 기록을 넣는다 |
| 10~15 | 기록을 직접 넣지 않고 `internal/remote`의 `fakeAgent`(로컬 Docker 경로)와 SDK 가짜를 연결한 실제 `awsbuild.Builder`(CodeBuild 경로), 레지스트리·프록시·GitHub 가짜의 실패로 만든 배포를 사용자 API로 읽는다. 두 경로에서 같은 코드·같은 가린 출력 |
| 16 | 시험용 자격 증명·내부 주소가 든 실패·대기를 같은 방법으로 만든 뒤 사용자 API 응답(오류 응답 포함)·화면·로그를 찾는다 |
| 17~18, 20, 22, 25, 27~30, 33~36 | 같은 DB·옮길 수 있는 시계(`storetest.Clock`)를 쓰는 서버 두 대(API와 Runner 모두)에 요청·생성·push를 보내 양쪽 응답과 실제 빌드 시작·끝을 확인한다 |
| 3~4, 10~11, 17~18, 37 | 8의 `make e2e` |
| 37 | `make test`, `make web-check` 전체 |
| 38 | 10의 운영 확인 |

## 결정·메모
- 사용자 한도는 `store.LimitsFor` 한 곳에서 정한다. 요금제가 생기면 이 함수의 값 출처만 바꾸고 큐·API·화면은 그대로 둔다.
- 동시 빌드는 새 큐 없이 기존 차례에서 주인 행을 잠가 판단한다. 서버가 여러 대여도 DB 잠금으로 맞는다. 서버 메모리의 `LIFTOFF_MAX_DEPLOYMENTS`는 그대로다.
- 빌드 자리는 기록 상태가 아니라 실제 빌드의 시작·끝으로 센다. 취소나 넘겨받기 뒤에도 CodeBuild가 도는 동안 비용이 나가기 때문이다.
- 사용량은 따로 쌓지 않고 기록의 분 합으로 센다. 앱을 지워도 기록이 남아 합에 든다.
- 사용자에게는 이유 코드와 가린 세부값만 보낸다. 내부 문구(`failure_reason`)는 로그·운영용이다.
- 이 단위 전 기록은 `origin`·`reason_code`가 없어 kind로 시작 방식만 보이고, 건너뜀·취소는 결과만 보인다. 앱 생성 때의 첫 배포는 이 단위부터 `origin='app_create'`로 구분한다.
- 앱 화면이 `/apps/:name`이 아닌 까닭: `/apps/new`는 GitHub App Setup URL이라 옮길 수 없고, 같은 접두어면 `new`라는 앱을 열 수 없다.
- 앱 수 상한 1은 운영 설정(`LIFTOFF_USER_APP_LIMIT=1`, liftoff-infra)으로 하고, 사용자 진행 확인 뒤 넣는다.
- 2. 에이전트 결과의 기존 `result` JSON 안에 코드와 세부값을 담아 `internal/api/agent.go`는 그대로 둔다. CodeBuild는 이전 실패 문구 인코딩을 유지하고 별도 `LIFTOFF_FAILURE_CODE`를 함께 내보낸다. 두 빌더 모두 출력 끝부분을 읽은 직후 가리고, 코드가 없는 이전 결과에는 사용자 세부값을 붙이지 않는다.
- 4. 접수와 시작이 같은 사용자 잠금·소진 검사를 쓰도록 `internal/store/limits.go`에 모으고, `AppCondition.OwnerID`는 접수 출처를 구분할 때부터 쓴다. `internal/remote/queue.go`에 중단된 외부 빌드 조회를 추가했다. 앱의 에이전트가 끊겨도 회수할 수 있게 앱 차례와 별개로 종료를 확인한다.
- 5. `internal/queue/buildlimit.go`의 유실 처리도 면제를 확정한다. 에이전트 결과는 `FinishCommand`에서 명령과 함께 저장하고 외부 빌드와 같은 종료 처리를 쓴다. CodeBuild의 대기 만료·재시도용 예약 해제와 실제 빌드 종료를 구분해 종료 시점까지 외부 ID를 유지한다.
- 6. `internal/store/apps.go`에서 서비스 중인 버전·마지막 기록·한도·사용량을 한 스냅숏으로 읽는다. `internal/store/limits.go`에 앱 생성 전 확인을 추가해 GitHub가 응답하지 않아도 소진을 알리고, 실제 생성 시 잠금 후 다시 확인한다.
- 7. 기존 공용 부품(`AppStatus.tsx`·`AppFrame.tsx`)과 목록 스타일을 고쳐 썼다. 앱 생성의 빌드 시간 소진(429)도 앱 수 상한처럼 다시 읽게 `newAppQueries.ts`를 고쳤다. 새 조회는 `appDetailQueries.ts`에 두어 `queries.ts`는 바꾸지 않았다.
- 시험 보강: CodeBuild 경로의 이유 시험을 `internal/remote`에서 로컬 Docker 경로와 같은 표로 돌리려고, SDK 가짜를 연결하는 `awsbuild.NewWithClients`를 `liftoff_test` 태그 파일에 둔다. 운영 빌드에는 없다. 가린 출력에서 `token: `이 가려져 레지스트리 인증 실패가 `build_failed`로 분류되던 것을 `deploy.BuildError`에서 고쳤다.
- 로컬 리뷰 1라운드: Dockerfile 단계 실패 표시(`did not complete successfully: exit code`, `returned a non-zero code`)가 있으면 출력에 연결 오류 문구가 있어도 `build_failed`로 본다(단계가 디스크를 넘긴 경우 포함. CodeBuild는 빌드마다 새 환경이라 대부분 사용자 빌드 크기 탓이다). 에이전트는 서버 취소·retire로 멈춘 빌드만 세고 자기가 멈춰 끝난 빌드는 세지 않도록 명령 취소에 원인을 붙였다(`internal/agent/retire.go`). 사설 주소는 네 마디일 때만 가리고, 커밋 제목은 200자까지 남긴다.
- 10. 운영 확인(2026-12-21, 서버·에이전트·화면 `5117917`, 운영팀 계정). spec 검증 방법 38의 순서대로 확인했다.
  - Dockerfile을 깨뜨린 push는 `build_failed`(1분)였고, 화면에 실패 이유와 내부 정보 없는 빌드 출력이 보였다. 다시 배포도 같은 커밋으로 실패했다.
  - 고친 커밋 push는 성공했고, 최신 커밋 배포는 `already_serving` 건너뜀(시간 안 셈)이었다.
  - 사용자별 값으로 앱 수 2를 넣어 두 번째 앱을 만들었다. 빌드 시간 상한 5분에서 두 앱을 함께 push하니 한 앱이 `wait_build_slot`으로 기다리다 `build_minutes_exhausted` 건너뜀이 됐고, 화면에 소진 안내와 초기화 시각이 보였다. 상한 20분에서는 먼저 push한 앱의 빌드가 끝난 뒤 기다리던 앱이 빌드돼 둘 다 성공했다. 끝나고 사용자별 값을 지웠다.
  - 같은 때 `plan/queue-command-ack.md` A-4 쿼리는 0건이었다. 이어 돌린 `check-spec`은 완료 기준 1~37을 통과했다(`make test`, `make web-check`, `make lint`, 8의 `make e2e`). 38은 이 운영 확인으로 갈음한다.
- `.gitleaksignore`는 PR #72에서 secret-scan이 가리기 시험의 가짜 비밀값을 잡아 더했다. 작업 순서 항목과는 관계없다.
- 최근 배포 목록(2026-12-25)은 앱 조회(`last_deployment`)와 이력 조회를 합쳐 보인다. 두 조회에 다 있는 배포는 나중에 읽은 값을 쓰고(앱 목록에서 온 값은 새 값으로 치지 않음), "서비스 중"은 화면에 보이는 5건 안에서만 찾는다. 이력에 더 새 배포가 있으면 "다시 배포"를 내지 않는다 — 맨 윗줄이 아닌 배포를 배포하게 되기 때문이다. 틀렸을 때 비용: 두 조회가 맞을 때까지 몇 초 동안 메뉴가 없다.
- 앱 카드의 마지막 배포는 상태·커밋·이유·시각을 왼쪽부터 두고 시각만 오른쪽 끝에 붙인다(2026-12-25). 운영 화면처럼 모두 오른쪽에 모으면 이유의 길이에 따라 커밋의 자리가 달라진다. 폭 390px에서는 "빌드에 실패했습니다"도 끝이 줄고, 전체는 상세나 앱 화면에서 본다.
- 휴대폰의 앱 목록은 빌드 시간을 제목 옆에 두어야 해서 CSS만으로 옮기지 않고 폭을 읽어(`useMediaQuery`) 놓을 곳을 정한다(2026-12-25). 두 곳에 그려 하나를 숨기면 같은 내용이 두 번 생긴다.
- 화면 시험의 기다리는 시간은 3초다(`web/src/test/setup.ts`). 폴링 간격 5초와 같으면 요청 뒤 다시 읽기를 지워도 폴링 덕에 통과한다. 다시 읽기를 잠깐 지워 "배포 요청" 시험 10건이 실패하는 것을 확인했다.
  - 확인(2026-12-25): 사용자 의견을 반영한 뒤에도 `make web-check` 통과(시험 618건). 헤드리스 브라우저로 앱 목록 1280·390·320px 라이트·다크에서 겹침과 넘침이 없고, 마지막 배포 줄의 높이는 이유와 관계없이 44px로 같다.
