# app-isolation-limits

앱끼리 영향을 막는 격리·자원 한도·동시 실행 상한·빌드 출력 상한·이미지 정리를 넣는다(spec/app-isolation-limits.md).

## 바뀌는 파일
- `internal/agent/protocol.go`: `PollRequest.Capacity *Capacity`(omitempty, `{Commands, Builds}` 남은 자리), `ObservePayload.EnsureNetworkFor`(선택, 서비스 컨테이너 이름), Kind `prune`, `PrunePayload{AppID, AppName, Keep []string}`, `PruneResult{Removed, InUse []string}`
- `internal/deploy/deploy.go`: `BuildRequest.AppID`, `Flow.Run`이 채운다(데이터 한 칸, 흐름 그대로)
- `internal/agent/agent.go`: 받은 명령을 Poll 루프에서 바로 보유 수(전체·빌드)에 넣고 끝나면 뺀다 → Capacity는 상한 − 보유 수. 실행은 세마포어(빌드 자리 먼저, 그다음 전체 자리, ctx와 select)로 막고, 기다리는 명령은 running으로 계속 보고하며 grant는 자리를 얻은 뒤에 받는다. prune 핸들러는 허락 전에 삭제 후보를 읽고 grantWindow 안에서 그 후보만 지운다. 선택 인터페이스 `ProxyNetworks`(nil이면 건너뜀)를 switchTraffic의 PrepareSwitch 앞(요청의 컨테이너)과 observe의 `EnsureNetworkFor`가 있을 때 호출
- `internal/dockerrt/runtime.go`: 앱 네트워크 준비(라벨 app-id·app로 찾고 다시 확인, 없으면 `liftoff-app-<id>-<name>`으로 생성, 이름 충돌이면 다시 조회, 실패는 모두 `deploy.Failf`), 새 컨테이너를 앱 네트워크에만 붙임, `Resources{Memory, MemorySwap=Memory, NanoCPUs, PidsLimit}`, Create 경고 로그, `EnsureProxyAttached(ctx, container)`(컨테이너 inspect → liftoff 라벨 네트워크마다 프록시를 inspect해 없을 때만 connect), `PlanImagePrune`(라벨 필터 ImageList로 Keep 밖의 후보 ID를 정함), 허락 뒤 컨테이너가 쓰거나 Liftoff가 만들지 않은 태그가 붙은 이미지는 남기고, 나머지는 이 앱의 Liftoff 저장소(`liftoff-<앱>`) 태그를 이름으로 뗀 뒤 남으면 ID로 삭제(Force 없음, 결과의 Deleted로 삭제 판정, 무태그 이미지 포함)
- `internal/dockerrt/builder.go`, `internal/dockerrt/tail.go`(새): 마지막 2000바이트 링 버퍼(stdout·stderr 같은 writer, 앞쪽 UTF-8 이어지는 바이트 버림), `--label dev.liftoff.app-id`, 태그는 빌드마다 `liftoff-<앱>:<기록 ID>-<무작위 16진수 8자>`, 이미지 ID는 `--iidfile`에서 읽음
- `cmd/liftoff-agent/main.go`, `cmd/liftoff-agent/main_test.go`(새), `go.mod`(go-units를 직접 의존으로): `LIFTOFF_MAX_COMMANDS`(8), `LIFTOFF_MAX_BUILDS`(2), `LIFTOFF_APP_MEMORY`(512m, go-units), `LIFTOFF_APP_CPUS`(1), `LIFTOFF_APP_PIDS`(512) 파싱·검증, `LIFTOFF_DOCKER_NETWORK`는 쓰지 않음
- `internal/store/migrations/0006_app_isolation_limits.sql`: `retired_images(app_id, image, retired_at, PK)`, `apps.pruned_at`, commands kind CHECK에 `prune`
- `internal/queue/queue.go`: Poll이 heartbeat·running 보고를 먼저 반영하고, 빌드 후보(빌드 자리까지)와 비빌드 후보(전체 자리까지)를 각각 `FOR UPDATE SKIP LOCKED`로 뽑아 합친 뒤 `(created_at,id)` 순 전체 자리만큼 전달, Capacity 없으면 지금처럼 16. 전달 뒤 전체·빌드 자리를 저장(빌드 자리에서는 빌드 명령을 아직 넘기지 않은 진행 중 빌드 배포를 뺌), 성공 배포·확정에서 서비스 이미지의 retired 기록 해제. `CommandPrune`
- `internal/queue/turn.go`: `ClaimTurn(ctx, ClaimFilter{Work, Maintenance})` — 후보 선택과 잠금 뒤 목적 판정에 같은 조건(배포 자리 없으면 queued를 이유로 잡지 않고 잡아도 check, 유지보수 자리 없으면 unsettled 앱 제외, 빌드 자리 0이면 첫 대기 기록이 빌드를 하는 앱을 work에서 제외). `StartNext`에서도 빌드 자리 확인. 유지보수 후보에 정리 시점(`sqlPruneDue`: 끝난 기록이 `pruned_at` 뒤에 있거나 interval 지남, 기록 있는 앱만) 추가. `PrunePlan(ctx, turn, retain)`: lockTurn 트랜잭션에서 retired가 아닌 이미지로 보관 대상 계산 → 보관 밖 서비스 이미지를 retired에 추가(같은 이미지 ID가 다시 서비스되면 해제) → Keep. `MarkPruned`
- `internal/queue/requests.go`: RequestRollback이 앱 행 잠금 뒤 대상 이미지가 retired면 `ErrImageNotRetained`(접수 전)
- `internal/remote/runner.go`, `internal/remote/remote.go`: 종류별 자리 카운터(claim 직후 goroutine 시작 전 예약), 둘 다 없으면 housekeeping만 하고 쉼, 점검 차례에서 배포 자리를 못 얻으면 시작하지 않고 점검 기한만 미뤄 놓음, checkProxy만 `EnsureNetworkFor=turn.ServingContainer`, 유휴 경로에서 정리 시점이거나 결과가 정해진 배포 직후 유지보수 자리가 있으면 같은 차례로 `Executor.Prune` → `MarkPruned`(전달되지 않으면 시각을 갱신하지 않음)
- `internal/api/agent.go`, `internal/api/actions.go`: Capacity 전달, `image_not_retained` 409
- `cmd/liftoff-server/main.go`, `cmd/liftoff-server/main_test.go`: `LIFTOFF_MAX_DEPLOYMENTS`(16), `LIFTOFF_MAX_MAINTENANCE`(16), `LIFTOFF_IMAGE_RETAIN`(5), `LIFTOFF_IMAGE_PRUNE_INTERVAL`(1h), `envInt`
- `internal/agent/client.go`: Poll 요청에만 `PollTimeout`(기본 10초) 제한
- `internal/store/migrations/0006_app_isolation_limits.sql`(서버 단계에서 추가): `machines.free_commands`·`machines.free_builds`, 대기 명령 부분 인덱스 두 개(빌드·비빌드)
- `test/e2e/isolation_test.go`(새), `test/e2e/system_test.go`, `test/e2e/e2e_test.go`, `test/e2e/proxyfacts_test.go`, `test/e2e/rollback_test.go`, `test/e2e/late_test.go`, `test/e2e/proxycheck_test.go`, `test/e2e/proxyinstance_test.go`, `test/e2e/testdata/sampleapp/`: 격리·한도·정리·상한 시험, env 옵션과 시험 전용 프록시(프록시를 재시작하는 시험도 이것을 씀), 시험 끝의 앱 네트워크·이미지 정리와 그 순서(서버·에이전트를 멈춘 뒤), 메모리 할당(`/leak`)·연결 확인(`probe`) 경로, 허락받은 빌드의 시험 지점 주석
- `docs/operations.md`(새), `README.md`: 서버를 모두 올린 뒤 에이전트를 올림, 새 환경 변수, 머신 설정 전제
- 시험: `internal/agent/`, `internal/dockerrt/`, `internal/queue/`, `internal/api/`, `internal/remote/`(`runner_test.go`, `runner_db_test.go`)의 `_test.go`

## 작업 순서
1. [x] 공유 계약: Capacity·Observe 필드·prune 타입, BuildRequest.AppID, CommandPrune, 마이그레이션 0006 (`internal/agent/protocol.go`, `internal/deploy/deploy.go`, `internal/queue/queue.go`, `internal/store/migrations/0006_app_isolation_limits.sql`) — `make test PKG=./internal/store/`
2. [x] 에이전트·Docker: 보유 수와 세마포어, Capacity, 네트워크·한도·프록시 연결, 링 버퍼·라벨, prune 실행, env (`internal/agent/agent.go`, `internal/dockerrt/runtime.go`, `internal/dockerrt/builder.go`, `internal/dockerrt/tail.go`, `cmd/liftoff-agent/main.go`, `cmd/liftoff-agent/main_test.go`) — `make test PKG=./internal/agent/` 등 (C4, C7, C9, C12, C16 에이전트)
3. [x] 서버: Poll, ClaimTurn 필터·정리 시점, PrunePlan·retired·롤백 거절, runner 자리·prune, API, env (`internal/queue/queue.go`, `internal/queue/turn.go`, `internal/queue/requests.go`, `internal/remote/runner.go`, `internal/remote/remote.go`, `internal/api/agent.go`, `internal/api/actions.go`, `cmd/liftoff-server/main.go`, `cmd/liftoff-server/main_test.go`) — `make test` (C8, C10 대기열, C11, C14, C15, C16 서버)
4. [x] e2e와 문서 (`test/e2e/isolation_test.go`, `test/e2e/system_test.go`, `test/e2e/testdata/sampleapp/`, `docs/operations.md`, `README.md`) — `make e2e RUN='<새 시험>'` + `Rollback|ProxyRepair|DeploySwitches|TwoServers` (C1~C3, C5, C6, C10, C13, C17)
5. [x] 전체: `make test`, `make lint`, gitleaks, check-spec

1을 커밋한 뒤 2와 3을 같은 커밋에서 나눈 worktree로 병렬 진행하고 병합한다. 4는 병합 뒤 진행하고, e2e는 한 번에 하나만 돌린다.

## 테스트
- 에이전트: 연속 두 Poll의 Capacity가 받은 명령을 반영, 상한 넘는 명령은 running 보고하며 대기하고 grant를 받지 않음, ctx 취소 때 대기 해제, 잘못된 env 거부, 링 버퍼(실패하는 자식 프로세스의 stdout·stderr 끝 표식, 1KiB·10MiB 용량 같음, UTF-8 경계), 네트워크 생성 실패 뒤 create·전환 호출 0회와 Failure(httptest Docker API), 모르는 kind 실패 답, prune grant 거부 시 삭제 0회, 사용 중·다중 태그·무태그 이미지
- DB: Poll(빌드 17개 뒤 observe 1개·빌드 자리 0에서 observe 전달, 전체 자리 0에서도 보고 갱신, Capacity 없음 16개), ClaimTurn(상한별 후보·목적, 재획득 없음), 정리 시점(첫 배포가 빌드 뒤 실행 전 실패한 앱도 정리), PrunePlan(중복 ID, 현재 제외 이전 5, 대기 롤백 이미지, retain을 늘려도 retired 유지), 롤백·PrunePlan 잠금 순서를 양방향으로 고정해 먼저 접수된 롤백 보호·retired는 409와 상태 불변, 세대 잃은 prune grant 거절
- e2e: 두 앱의 네트워크 집합, A 네임스페이스에서 B 이름·IP:실제 포트 실패와 프록시 경유 B 성공, 호스트 시험 엔드포인트 연결, 프록시 분리만 된 경우와 분리+등록 유실 경우 각각 정기 점검 복구, 한도 값·env 변경, 메모리 초과 중 다른 앱 응답·다른 앱 배포 완료·재시작, 7번 배포 뒤 이미지 6개·실패/늦은 빌드 이미지 없음, 서버 상한 1에서 다른 앱 대기·점검 계속, 공용 네트워크 컨테이너 재배포 중 반복 요청 실패 0

## 결정·메모
- 프록시 연결은 inspect 후 없을 때만 connect한다. 정기 점검은 서버가 DB의 서비스 컨테이너를 보내 연결을 보장하고(등록이 남은 채 연결만 끊긴 경우), 등록까지 사라지면 재등록의 전환 경로가 연결한다. settle의 observe는 연결하지 않는다.
- 롤백 불가는 `(app_id, image)` 단위다. 같은 이미지가 다시 서비스되면 성공을 기록하는 트랜잭션에서 retired 기록을 푼다. 보관 개수 변경만으로는 풀리지 않는다.
- 업그레이드 순서는 모든 서버 → 에이전트다. 구버전 에이전트는 prune을 모르는 명령으로 실패해 아무것도 지우지 않으므로, 서버가 섞인 동안에는 이미지가 지워지지 않는다(별도 활성화 설정을 두지 않는다).
- 서버 자리는 인스턴스별이고 전역 상한은 에이전트 상한이 맡는다. 서버 쪽 자리 판단(`free_commands`, `free_builds` 예약)은 에이전트가 알린 값에 기댄 최선 노력이고, 실제 상한은 에이전트가 지킨다.
- 허락 전에 후보 ID를 정해 차례 인계 뒤에 생긴 이미지를 보호한다. Liftoff 태그는 빌드마다 새로 만들어 다른 이미지로 옮겨 가지 않으므로, 이 앱의 Liftoff 저장소 태그는 이름으로 떼고(캐시로 같은 이미지에 태그가 둘 붙은 경우 포함) 남은 이미지는 ID로 Force 없이 지운다. 운영자가 붙인 다른 태그가 있는 이미지는 건드리지 않고 사용 중으로 남긴다(태그가 하나뿐이면 Docker가 ID 삭제로 그 태그와 이미지를 함께 지우므로 미리 거른다).
- 빌드도 자리를 얻은 뒤 grant를 받는다. 자리를 기다리는 동안 무효가 된 빌드가 빌드 자리를 오래 잡지 않게 하려는 것이다. 시험 지점 build는 허락받은 빌드를 붙잡고, 빌드는 grant 안의 granted 지점을 지나지 않는다(허락받은 빌드는 제한 시간 뒤에도 시작한다). 허락받은 빌드를 시작하기 전에 에이전트가 멈추면 확실한 실패로 보고한다.
- 서버의 Grant는 앱 행과 명령 행을 먼저 잠근 뒤 세대와 살아 있는 차례(보유자·기한)를 확인한다.
- 전달되지 않은 유지보수 명령은 30초 뒤 무효로 하고 자리를 푼다.
- Poll에서 넘긴 수를 뺀 남은 전체·빌드 자리를 `machines.free_commands`와 `machines.free_builds`에 적는다(integer 범위로 자르고, 옛 에이전트는 NULL). 전체 자리가 0이면 차례 후보에서 빼고, 빌드 자리만 0이면 첫 대기 기록이 빌드할 때 work 후보에서 뺀다. 기존 이미지를 쓰는 롤백과 유지보수는 가능하다.
- 결과가 정해진 배포 뒤에는 방금 끝난 기록 때문에 이미지 정리 시점이다. 배포 자리를 돌려주고, 유지보수 자리가 있으면 앱 차례를 놓기 전에 정리해 대기 배포가 이어져도 이미지가 쌓이지 않게 한다. 후보 조회용 임시 예약이 끝난 뒤 유지보수 자리를 확인한다.
- 배포 뒤 정리는 덤이다. 머신이 남은 자리 0을 알렸으면 보내지 않고, 전달되지 않아도 재시도 간격·대기 사유 없이 보통 release로 차례를 놓는다(pruned_at이 그대로라 다음 점검에서 다시 한다). 점검·확정 명령이 전달되지 않을 때만 30초 재시도 간격을 둔다. 방금 자리를 확인했으므로 배포 뒤 정리 명령의 전달 한도만 3초로 짧게 둔다(점검·확정은 30초 그대로).
- StartNext는 빌드가 필요한 기록을 시작할 때 `machines.free_builds`를 하나 줄여 예약한다(0이면 시작하지 않는다, NULL이면 막지 않는다). 같은 폴링 값으로 몰린 배포가 빌드 자리를 넘지 않게 한다.
- Poll은 알린 빌드 자리에서 시작했지만 빌드 명령을 아직 넘기지 않은 빌드 배포 수를 뺀다(예약을 확정 전까지 가정). 빼지 않으면 빌드 명령을 넘기기 전의 폴링이 예약을 지운다.
- 같은 배포의 빌드가 둘 돌 수 있어 태그는 빌드마다 무작위 접미사로 새로 만들고, 이미지 ID는 태그로 조회하지 않고 `docker build --iidfile`의 파일에서 읽는다. Docker는 ID로 지울 때도 태그를 이름으로 지우므로, 태그가 겹치면 정리가 다른 빌드의 새 이미지에서 태그를 뗄 수 있다. e2e는 이미지를 태그 대신 배포 ID 라벨로 찾는다.
- 대기 명령 인덱스는 빌드·비빌드 부분 인덱스 두 개로 바꿨다(Poll의 두 후보 조회에 맞춤).
- 에이전트 Poll은 서버의 보고 침묵 판정(20초)보다 짧은 10초 제한을 둔다. Poll 하나가 멈춰 정상 명령이 결과 모름이 되지 않게 한다.
- 버전이 섞인 동안 옛 서버가 롤백을 접수하면 대기·진행 중인 기록의 이미지가 정리 보관 집합에 들어간다. 업그레이드 순서(모든 서버 → 에이전트)대로 올리면 옛 에이전트가 있는 동안 이미지가 디스크에 남는다.
- Docker Desktop에서는 여러 네트워크에 붙은 채 재시작된 컨테이너가 네트워크 하나를 떼면 호스트 공개 포트가 끊긴다(VM 안 엔진의 포트 매핑은 유지된다). 그래서 프록시를 재시작하는 e2e는 시험 전용 프록시를 쓰고, 공용 프록시는 재시작하지 않는다. Liftoff는 앱 네트워크를 떼거나 지우지 않는다.
