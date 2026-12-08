# cloud-deploy-1-api-auth

`spec/cloud-deploy-1-api-auth.md`를 구현한다. 공개 주소에 올리기 전에 관리 경로 6개를 운영자 토큰으로 막는다. PR 하나로 올린다.

## 바뀌는 파일
- `internal/api/api.go` — `New`가 운영자 토큰을 받고, 관리 경로 6개를 인증 래퍼로 감싼다
- `internal/api/auth.go` — 운영자 토큰 검사(새 파일)
- `internal/api/auth_internal_test.go` — 저장소 없이 도는 인증 시험(새 파일)
- `internal/api/api_test.go`, `internal/api/apps_test.go`, `internal/api/bodylimit_test.go`, `internal/api/requestlimit_test.go`, `internal/api/requestlog_test.go` — 관리 경로를 부르는 시험이 토큰을 보내게 하고, DB가 필요한 인증 시험을 더한다
- `cmd/liftoff-server/main.go` — `LIFTOFF_OPERATOR_TOKEN` 읽기·검사, `api.New`에 전달
- `cmd/liftoff-server/main_test.go` — 설정 검사 시험(새 파일)
- `test/e2e/system_test.go` — e2e 서버에 운영자 토큰을 주고, `api()`·`history()`가 토큰을 보내고, `machineToken`은 토큰을 뺀 환경으로 실행한다
- `test/e2e/auth_test.go` — 재시작으로 토큰을 바꾸는 시험(새 파일)
- `units/cloud-deploy.md` — 끝나면 1단위 상태를 `완료`로

## 작업 순서
- [x] 1. **관리 경로 인증과 서버 설정** (요구 1~6)
  - `Server`에 운영자 토큰의 SHA-256 값을 둔다. `requireOperator(h)`는 `Authorization`에서 `Bearer ` 접두를 에이전트 API(`machineID`)와 같은 `strings.CutPrefix`로 떼고, 토큰이 비었거나 SHA-256을 `subtle.ConstantTimeCompare`로 비교해 다르면 `WWW-Authenticate: Bearer`와 `writeError(401, "invalid_operator_token", ...)`로 끝낸다. 맞을 때만 `h`를 부른다.
  - `Handler()`에서 관리 경로 6개만 `requireOperator`로 감싼다. 웹훅·에이전트·`/healthz`·미등록 경로는 그대로다.
  - `cmd/liftoff-server`: `operatorToken(getenv)`는 없거나 비면 `LIFTOFF_OPERATOR_TOKEN is required`, `strings.TrimSpace(v) != v`면 `LIFTOFF_OPERATOR_TOKEN must not have leading or trailing whitespace`를 돌려주고 값은 넣지 않는다. `run()`에서 웹훅 시크릿 다음, DB 연결 전에 검사하고 `api.New`에 넘긴다. `runCommand`(`machine add`)는 건드리지 않는다.
  - 기존 시험의 관리 경로 호출(`postJSON`·`get` 등)에 토큰을 넣는다. 웹훅·에이전트 시험의 헤더는 그대로 둔다.
  - 새 api 시험:
    - 경로 6개 × (토큰 없음, `Bearer`가 아닌 형식, 틀린 토큰, 에이전트 토큰) → 401, 헤더, `error.code`, 앱 정보 없음.
    - 검사·조회 전 거부: `package api`에서 운영자 토큰 해시와 로거만 넣은 `Server`(store·queue nil)의 `Handler()`로, `Read` 횟수를 세는 본문과 함께 없는 앱·잘못된 JSON·한도 초과 본문·잘못된 `limit`·`before`·숫자가 아닌 재배포 ID·`deployment_id` 누락·`HEAD /apps/{name}`이 읽기 0번으로 401.
    - 로그: 401 응답의 `X-Request-Id`로 상태 401 요청 로그를 찾고, 성공·실패 요청 로그에 토큰 값이 없다.
    - DB 시험: 인증 실패한 등록·재배포·롤백·재개 뒤 앱·이력·대기열 불변; 운영자 토큰만 담은 에이전트 API 401; 서명 뺀 웹훅에 운영자 토큰만 보내면 401 `invalid_signature`; 토큰 없는 웹훅 push 202와 배포 생성; `/healthz` 200.
  - 새 설정 시험: DB URL과 웹훅 시크릿을 설정한 채 운영자 토큰 없음·빈 값·끝 개행·앞 공백에서 `run`이 그 이름의 오류를 DB 연결 전에 돌려주고, 공백이 붙은 식별 가능한 토큰 값이 오류에 없다. 토큰을 설정하고 DB URL을 뺀 실패 오류에도 토큰 값이 없다.
  - 파일: `internal/api/api.go`, `internal/api/auth.go`, `internal/api/auth_internal_test.go`, `internal/api/api_test.go`, `internal/api/apps_test.go`, `internal/api/bodylimit_test.go`, `internal/api/requestlimit_test.go`, `internal/api/requestlog_test.go`, `cmd/liftoff-server/main.go`, `cmd/liftoff-server/main_test.go`
  - 테스트: `make test PKG='./internal/api/ ./cmd/liftoff-server/'`
- [x] 2. **e2e** (기존 시험 통과, `machine add`, 토큰 교체)
  - `system`에 운영자 토큰 필드를 두고 `startServerAt`이 `LIFTOFF_OPERATOR_TOKEN`으로 넘긴다. `api()`와 `history()`는 그 토큰으로 `Authorization: Bearer`를 보낸다. `machineToken`은 자식 환경에서 `LIFTOFF_OPERATOR_TOKEN`을 뺀 뒤 `machine add`를 실행하고, 출력한 에이전트 토큰이 비어 있지 않은지 본다.
  - `TestOperatorTokenRotation`: 토큰 A로 앱을 등록·조회하고, 토큰을 B로 바꿔 `restartServers()`로 같은 DB·주소에 다시 띄운 뒤, 같은 조회가 A로는 401, B로는 200인지 본다.
  - 파일: `test/e2e/system_test.go`, `test/e2e/auth_test.go`
  - 테스트: `make e2e RUN='^(TestDeployDirectPushAndMerge|TestResumeDeploysLastHeldCommit|TestHistoryShowsEveryState|TestTwoServersSameDelivery|TestOperatorTokenRotation)'`
- [x] 3. **마무리**
  - 전체 `make test`, `make lint`, check-spec 뒤 `units/cloud-deploy.md`의 1단위를 `완료`로 바꾼다.
  - 파일: `units/cloud-deploy.md`
  - 테스트: `make test`, `make lint`

## 테스트
- `make dev-up` 뒤 `make test`(DB 시험 포함), `make lint`.
- e2e는 2번의 시험만: 등록·배포·이력 직접 조회(`TestDeployDirectPushAndMerge`), 롤백·재개(`TestResumeDeploysLastHeldCommit`), 다시 배포·이력(`TestHistoryShowsEveryState`), 여러 서버(`TestTwoServersSameDelivery`), 토큰 교체(`TestOperatorTokenRotation`). 모두 `machineToken`으로 `machine add`를 운영자 토큰 없이 부른다.

## 결정·메모
- 인증은 경로 접두 미들웨어가 아니라 관리 경로 6개를 하나씩 감싼다. 미등록 경로는 지금처럼 404·405로 남고(spec 범위 밖), `GET` 패턴에 걸리는 `HEAD`도 같은 래퍼를 지난다. 핸들러 안의 경로 값·쿼리·본문 검사보다 래퍼가 먼저 돈다.
- 토큰은 SHA-256으로 바꾼 뒤 `subtle.ConstantTimeCompare`로 비교한다. 길이가 달라도 비교 시간이 같다. 설정 토큰이 비어 있으면 모든 요청을 거부해, 빈 헤더가 빈 토큰과 맞는 일이 없게 한다.
- `api.New`의 인자가 바뀌므로 api 변경과 서버 설정을 한 단계로 묶는다(`make test`가 먼저 `go vet ./...`을 돌린다).
- 기존 시험은 `postJSON`·`get`이 토큰을 보내게 바꿔, `actions_body_test.go`는 고치지 않았다.
- e2e는 `apiAs(token, …)`로 보낼 토큰을 고르고 `api()`가 기본 토큰으로 이를 부른다. `TestOperatorTokenRotation`은 에이전트 없이(`noAgent`) 띄운다.
- `make e2e RUN=`의 정규식 끝에 `$`를 쓰면 make가 변수로 먹으므로 쓰지 않는다(`go test -list`로 고른 시험 5개만 걸리는지 확인).
- PR 리뷰 반영: 토큰 중간의 제어 문자(CR·LF·탭 등)도 시작 때 거부한다. 헤더로 보낼 수 없어 서버가 떠도 인증이 늘 실패하기 때문이다. 인증 실패 상태 불변 시험은 동작마다 올바른 토큰이면 실제로 상태가 바뀌는 데이터를 SQL로 준비한다.
- 401 전에 Go `net/http`가 연결 재사용을 위해 남은 본문을 최대 256KB 버리는 것은 표준 동작이라 막지 않는다(핸들러는 본문을 읽지 않는다).
- 요청 로그는 이미 헤더를 남기지 않는다(`internal/api/requestlog.go`). 시험으로 이를 고정한다.
