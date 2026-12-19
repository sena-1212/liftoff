# test-decoupling

## 바뀌는 파일
PR1(시각)
- `internal/store/`(`Clock` 타입과 `Store`의 시계 필드, `apps.go`, `deliveries.go`, `deployments.go`, `github_tokens.go`, `sessions.go`, `users.go`)
- `internal/store/storetest/`(시험용 시계)
- `internal/queue/queue.go`, `internal/queue/requests.go`, `internal/queue/turn.go`(`queue.New`가 Store를 받음, 정렬에 `id` 추가)
- `internal/api/api.go`, `cmd/liftoff-server/main.go`(`queue.New` 호출)
- `queue.New` 호출을 바꾸는 시험: `internal/remote/runner_test.go`, `test/e2e/userapps_test.go`, 아래 queue·remote 시험
- 시각 열을 UPDATE하던 시험과 준비 도우미, 드레인 유예 배선 시험: `internal/queue/*_test.go`, `internal/remote/*_db_test.go`, `internal/api/*_test.go`, `internal/store/*_test.go`

PR2(나머지 내부 의존)
- `internal/api/api_test.go`, `internal/api/limits_test.go`, `internal/api/container_test.go`, `internal/api/githubtoken_test.go`, `internal/api/login_test.go`, `internal/api/users_test.go`, `internal/api/userapps_test.go`
- `internal/remote/runner.go`(차례 처리의 시작과 끝을 알리는 시험 훅 `turnStarted`, 운영에서 nil)
- `internal/api/api.go`, `internal/api/login.go`(로그인 콜백이 쓰는 저장 메서드 인터페이스 `loginStore`, 운영에서는 `*store.Store`)
- `internal/remote/runner_db_test.go`, `internal/remote/runner_test.go`, `internal/remote/container_db_test.go`, `internal/remote/containers_db_test.go`, `internal/remote/commands_db_test.go`, `internal/remote/external_build_db_test.go`, `internal/remote/external_build_recovery_db_test.go`, `internal/remote/outage_db_test.go`
- `internal/queue/limits_test.go`, `internal/queue/renew_test.go`, `internal/queue/restart_test.go`, `internal/queue/requests_test.go`(잠금 대기 확인을 `waitBlocked`로 모음)
- `internal/dockerrt/runtime_test.go`(DEBUG 로그 확인 삭제)
- `test/e2e/relay_test.go`(에이전트↔서버 요청 기록), `test/e2e/system_test.go`, `test/e2e/apptimeouts_test.go`, `test/e2e/drainwait_test.go`, `test/e2e/cluster_test.go`, `test/e2e/interrupt_test.go`, `test/e2e/isolation_test.go`, `test/e2e/late_test.go`, `test/e2e/proxycheck_test.go`, `test/e2e/rollback_test.go`, `test/e2e/shutdown_test.go`, `test/e2e/userapps_test.go`

공통
- `plan/test-decoupling.md`

## 작업 순서
- [x] 0. **점검표.** 시험 전체(`internal/`, `cmd/`, `test/e2e/`의 `_test.go`)에서 판정·준비·동기화가 내부(DB 표·열·SQL·트리거·잠금·`pg_*` 뷰, 서버 로그 문구)에 기대는 곳을 유형별로 묶고, 유형마다 파일:줄 목록과 일반적 대안을 적는다. 사용자에게 보이고 확정한 뒤 `## 바뀌는 파일`의 PR2 목록을 고친다. 파일: `plan/test-decoupling.md`. 확인: 유형마다 파일:줄 근거가 있다.
- [x] 1. **시계 타입과 연결.** `store`에 `Clock` 인터페이스(`Now() *time.Time`, nil이면 DB 시각)를 두고 `Store`에 필드를 둔다. `storetest`에 시험용 시계(`Set`, `Advance`, 동시 사용 안전, 값은 마이크로초로 자름, `Set` 전에 `Advance`하면 시험 실패)를 둔다. `queue.New`가 pool 대신 `*store.Store`를 받아 시계를 꺼내게 바꿔, 서버 여러 대 시험에서도 시계가 빠지지 않게 한다. 파일: `internal/store/`, `internal/store/storetest/`, `internal/queue/queue.go`, `internal/api/api.go`, `cmd/liftoff-server/main.go`, `queue.New`를 부르는 시험. 확인: `go build ./...`, `make test PKG=./internal/store/`.
- [x] 2. **store 표부터 SQL 바꾸기.** `github_tokens`·`sessions`·`webhook_deliveries`·`apps`(접근 확인)의 시각 함수를 `coalesce($n::timestamptz, <지금 함수>)`로 바꾼다. `now()`·`statement_timestamp()`·`clock_timestamp()`는 각각 그대로 NULL 분기에 둔다. `DEFAULT now()`로 들어가 나중에 비교하는 `sessions.created_at`, `sessions.last_used_at`, `webhook_deliveries.received_at`은 INSERT에서 값을 명시한다. 이 표들을 다루는 시험의 시각 열 UPDATE를 시계로 옮긴다. 파일: `internal/store/`, `internal/store/*_test.go`, `internal/api/*_test.go`. 확인: `GOFLAGS=-count=1 make test PKG='./internal/store/ ./internal/api/'`.
- [x] 3. **queue SQL 바꾸기.** 2번과 같은 방식으로 `internal/queue/`의 시각 함수를 바꾸고 `commands.created_at`을 INSERT에서 명시한다. `ORDER BY created_at`만 쓰는 곳(`internal/queue/turn.go:433,479,698`)은 `created_at, id`로 바꾼다. 파일: `internal/queue/queue.go`, `internal/queue/requests.go`, `internal/queue/turn.go`. 확인: `GOFLAGS=-count=1 make test PKG=./internal/queue/`.
- [x] 4. **queue·remote 시험을 시계로.** 시각 열을 UPDATE하던 시험을 `Advance`로 바꾸고 판정은 공개 동작(반환값·오류·가짜 에이전트가 받은 명령)으로 한다. 시계를 쓰는 시험은 첫 행을 만들기 전에 `Set`한다. 열 하나만 옮기던 시험은 시계 전체가 흐르면 다른 기한(예: 에이전트 연결 5초, `internal/queue/queue.go:43-45`)도 지나므로, 결과가 의도한 조건 때문인지 확인한다. 예외로 잠금 뒤 시각 판정 시험 둘(`Renew`: `internal/queue/renew_test.go:13-81`, `Grant`: `internal/queue/limits_test.go`의 `TestGrantSeesLeaseExpiredWhileWaitingForTheLock`)만 실제 시계로 둔다. 파일: `internal/queue/*_test.go`, `internal/remote/*_db_test.go`. 확인: `git grep`으로 시험의 시각 열 UPDATE가 예외 하나 말고 없는지, 바뀐 시험만 `GOFLAGS=-count=5 flock /tmp/liftoff-e2e.lock make test PKG=... RUN='^(이름|...)$'`, PR1 전체 `GOFLAGS=-count=1 flock /tmp/liftoff-e2e.lock make test`, `make lint`, 대표 e2e(배포·롤백·재시작·서버 두 대를 `make e2e RUN='^이름$'`로 하나씩), 새 세션 로컬 리뷰 뒤 PR.
- [x] 5. **(PR2) 나머지 내부 의존.** 0번 표(`## 결정·메모`의 점검 결과)에서 고치기로 한 곳을 고친다. 대안 순서: 공개 API·HTTP 응답으로 판정 → 시험이 소유한 가짜·시험용 앱에서 신호 → store 공개 메서드로 읽기. DB 잠금이 아닌 내부 시점(바깥에서 관찰할 수 없는 대기 시작 등)에 맞춰야 할 때만 운영에서 nil인 시험 훅을 둔다. SQL을 소유한 `store`·`queue` 패키지의 저장 계약·잠금 대기 시험은 남기되 대기 확인은 도우미 하나(`internal/queue/limits_test.go`의 `waitBlocked`)로 모은다. `api`·`remote`·e2e의 직접 SQL은 고친다(예: `test/e2e/system_test.go:724`의 `agent_seen_at`은 API 응답으로). 파일: 0번 표의 파일. 확인: 바뀐 시험 `GOFLAGS='-count=5' make test PKG=...`, 바뀐 e2e는 정확한 이름으로 하나씩, `make lint`, 새 세션 로컬 리뷰 뒤 PR.

## 테스트
| 완료 기준 | 확인 |
|---|---|
| 운영 동작이 같다 | `make test` 전체, 대표 e2e |
| 시험이 시각 열을 직접 고치지 않는다 | 4번 `git grep`(예외 `renew_test.go` 하나) |
| 기능이 깨지면 시험이 잡는다 | /tmp 사본에서 만료·간격 조건을 틀리게 하면 바뀐 시험이 실패 |
| 타이밍에 기대지 않는다 | 바뀐 시험 `-count=5` |

## 결정·메모
- PR #44부터 e2e는 실행마다 전용 DB와 프록시를 띄운다. e2e는 잠금 없이 하나씩 실행하고 공용 개발 DB를 쓰는 `make test`만 `flock /tmp/liftoff-e2e.lock`으로 감싼다.
- `queue.New`를 쓰는 `internal/remote/runner_test.go`와 `test/e2e/userapps_test.go`도 인자만 바꾼다. 같은 시각에 만든 명령은 생성 시각만으로 순서를 알 수 없어 `internal/remote/commands_db_test.go`는 가짜 에이전트가 받은 순서로 확인한다.
- `TestRunnerSkipsMachineWithoutFreeSlots`는 control을 먼저 만들고 c를 먼저 배포해 c의 점검 기한이 확실히 앞서게 한다. 두 앱이 모두 기한을 넘겨도 에이전트 연결 기한 안이다.
- `TestRunnerWaitsForDrainAfterLostSwitchResult`는 전환 응답을 잃고 새 대상이 확인되면 드레인 시간과 여유가 지나야 이전 컨테이너 삭제 명령이 오는지 확인한다.
- 운영 시각은 그대로 DB 하나다. 서버 여러 대가 임대·차례를 같은 기준으로 판단해야 해서다(`internal/queue/queue.go:7`). ShedLock `usingDbTime()`, Quartz 클러스터링도 같은 이유로 DB 시각을 쓴다. 시험에서만 시각을 넣는 방식은 River 작성자의 방식이다(https://brandur.org/fragments/postgres-clocks).
- 앱 시각을 항상 SQL 인자로 넘기는 방식(gue, clockwork)이 Go에서 더 흔하지만, 서버 시계가 어긋나면 임대 판단이 갈리고 운영 동작이 바뀌어 쓰지 않는다.
- 실제 시계로 남기는 시험은 `Renew`와 `Grant`의 잠금 뒤 시각 판정 둘이다. DB 잠금과 실제 시각 자체가 시험 대상이라 대안이 없다. `Grant` 시험은 시험용 시계로 바꾸면 `statement_timestamp()`를 `now()`로 틀리게 해도 통과해서 되돌렸다. 시각 열 UPDATE 대신 짧은 임대로 `Renew`한 뒤 그 시간만큼 기다린다(시각 열 UPDATE 예외는 `renew_test.go` 하나 그대로).
- "일반적"은 신뢰할 출처 5곳 이상에서 쓰는 방식이다(사용자 기준).
- 행 잠금 경쟁 순서는 잠금을 잡고 상대가 기다리는지(`pg_blocking_pids`) 확인한 뒤 놓는 방식으로 강제한다. PostgreSQL isolation tester, Temporal, Supabase Auth 등 8곳이 쓴다. 동시에 돌리고 불변 조건만 보는 방식은 버그를 놓치거나 불안정하다는 보고가 있어(GitLab 격리) 쓰지 않는다. 대기 확인은 `waitBlocked` 하나로 모은다.
- 잠금이 아닌 내부 시점은 운영에서 nil인 시험 훅으로 맞춘다(Go `net/http`·`database/sql`, CockroachDB TestingKnobs, Kubernetes, PostgreSQL injection points, MySQL Debug Sync). 예: `internal/api`의 `refreshWaitStarted`.
- Go의 `time.Now()`(경과 시간 측정)와 e2e(별도 프로세스)는 시계 주입 범위가 아니다.
- 실제 PostgreSQL로 시험하는 것은 그대로다. 기대지 않을 것은 DB의 내부다.
- PR #43 머지 뒤 main에서 시작한다. 구현은 Paseo 별도 세션, 리뷰는 다른 새 세션이 한다.
- 0번 점검 결과(2026-12-18, 유형별 파일:줄 목록은 점검 세션 보고에 있다):
  - 시각 열 조작(약 60곳)은 PR1. store·queue의 저장 계약 시험과 경고·비밀 누출 로그 검사는 남긴다.
  - 로그 문구로 동작을 판정하는 곳과 e2e의 DB 조회 도우미(`commandCount` 등)는 시험 중계기(`test/e2e/relay_test.go`)가 기록한 에이전트↔서버 요청, 운영자 API, Docker 관찰로 바꾼다.
  - api 시험은 HTTP 응답·store 공개 메서드로, DB 장애는 `storetest.OpenProxied`로 낸다. remote 시험은 `fakeAgent` 기록·`store.History`로 판정한다.
- 공개 읽기 방법이 없는 곳(사용자 결정): 차례를 쥔 서버는 시험이 정하게 흐름을 바꾸고 차례가 풀렸는지는 다음 명령이 오는지로 본다(시험용 읽기 메서드 없음). 앱 배치(`machine_id`)는 목표 6의 자동 배치 전까지 예외. 상태 변경 이력은 store 시험으로 옮긴다. DB 전체 비교(`dbSnapshot`, `dumpDatabase`)는 특정 표에 기대지 않아 남긴다. 32비트 초과 ID 시험은 예외, `dockerrt`의 DEBUG 로그 확인은 지운다.
- 5번 구현 메모(2026-12-19):
  - remote 시험은 가짜 에이전트가 받은 명령·알린 결과와 `store.AppByName`·`ListDeployments`로 판정한다. 명령 행에만 남는 값(확정한 restart의 사유·결과)은 queue 시험이 보고, remote 시험은 에이전트에 간 조회로 본다.
  - 차례가 놓였는지는 실제 시계로 도는 시험에서는 다음 명령으로 본다. 시계를 멈춘 시험만 Runner의 시험 훅(`turnStarted`)을 쓴다. 놓을 때는 명령이 나가지 않고 시계를 밀기 전에는 다음 명령도 오지 않는데, 놓기 전에 시계를 밀면 다음 점검 기한이 민 시각으로 적히거나 임대가 만료돼 순서를 확정할 수 없어서다.
  - 전달 기한(`deliverWithin`)은 명령을 만든 DB 시각부터 잰다. 시계를 멈춘 시험은 그때를 밖에서 알 수 없어, 기한을 10ms로 두고 차례가 놓일 때까지 그만큼씩 시계를 민다.
  - 점검 주기가 초 단위가 아니면(예: 300ms) `ReleaseTurn`의 다음 점검 기한이 0초로 적혀, 시계를 멈춘 시험에서 점검이 연달아 돈다. 시계를 멈춘 시험은 주기를 초 단위로 둔다(제품 코드는 그대로 뒀다).
  - 상태 변경 이력은 `internal/store/users_test.go`의 `TestUserStatusChanges`가 이미 같은 순서로 확인하고 있어 api 시험의 SQL만 지웠다.
  - `TestLoginServerErrorReturnsToWeb`은 표 이름을 바꿔 users·github_tokens·sessions 단계별로 실패시키던 것을, 로그인 콜백이 쓰는 저장 메서드만 담은 인터페이스(`loginStore`)에 단계별로 실패하는 가짜를 넣는 방식으로 바꿨다. 인터페이스는 쓰는 쪽에 두고 구현은 구체 타입을 돌려주는 Go 권고(Go Code Review Comments)와 Grafana(`usertest.FakeUserService`)·Mattermost(store mocks)의 방식이다(사용자 결정, 2026-12-19).
  - e2e의 명령 수는 만든 수가 아니라 중계기를 지나 에이전트에 간 수다. 차례를 쥔 서버를 죽이는 시험은 서버 한 대로 시작해 한 대를 더 띄운 뒤 죽인다(`failOver`). 에이전트 연결 끊김은 `queue.AgentTimeout`+1초를 기다린 뒤 push하고 이력의 대기 사유로 판정한다(대기 기록이 없을 때의 연결 상태는 API에 없다).
  - 남긴 예외: `machine_id` 배치(`internal/remote/runner_db_test.go`의 `appOn`, `test/e2e/cluster_test.go`), 32비트 초과 ID 시험의 시퀀스 변경, DB 전체 비교(`dbSnapshot`, `dumpDatabase`), 경고·비밀 누출 로그 검사.
