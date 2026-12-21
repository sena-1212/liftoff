## 바뀌는 파일

- A 리뷰 보완 — `test/e2e/userapps_test.go`, `internal/agent/client.go`, `internal/agent/client_test.go`, `internal/queue/external_build_test.go`, `internal/remote/runner_test.go`
- 전달·저장 — `internal/queue/queue.go`, `internal/queue/delivery.go`, `internal/store/migrations/0015_command_ack.sql`, `internal/store/migrations/0016_command_ack_index.sql`, `docs/operations.md`
- 에이전트 — `internal/agent/agent.go`, `internal/agent/agent_test.go`, `internal/agent/commands.go`, `internal/agent/protocol_test.go`, `cmd/liftoff-agent/main.go`, `cmd/liftoff-agent/main_test.go`, `docs/operations.md`
- 소비자 — `internal/queue/turn.go`, `internal/queue/turn_test.go`, `internal/api/api.go`, `internal/api/actions.go`, `internal/api/agent.go`, `internal/remote/runner.go`, `internal/remote/remote.go`, `internal/remote/queue.go`, `cmd/liftoff-server/main.go`
- 검증 — `internal/store/migrate_upgrade_test.go`, `internal/queue/redeliver_test.go`, `internal/queue/limits_test.go`, `internal/api/limits_test.go`, `internal/remote/runner_db_test.go`, `internal/remote/commands_db_test.go`, `internal/remote/container_db_test.go`, `internal/remote/external_build_db_test.go`, `internal/remote/external_build_recovery_db_test.go`

## 작업 순서

- [x] A-1. 소비자별 인터페이스로 바꾸고 큐 설정은 조립할 때 넘긴다. `internal/queue/turn.go`, `internal/queue/turn_test.go`, `internal/api/api.go`, `internal/api/actions.go`, `internal/api/agent.go`, `internal/remote/runner.go`, `internal/remote/remote.go`, `internal/remote/queue.go`, `cmd/liftoff-server/main.go`, `internal/remote/runner_db_test.go`, `internal/remote/container_db_test.go`, `internal/remote/external_build_db_test.go`, `internal/remote/external_build_recovery_db_test.go` — `make test PKG='./internal/api/ ./internal/remote/ ./cmd/liftoff-server/'`
- [x] A-2. 열과 부분 인덱스를 추가한다. 새 형식의 보고·재전달을 처리하되 최초 전달은 기존 형식을 유지한다. 교체·복구 절차를 적는다. `internal/store/migrations/0015_command_ack.sql`, `internal/store/migrations/0016_command_ack_index.sql`, `internal/store/migrate_upgrade_test.go`, `internal/queue/queue.go`, `internal/queue/delivery.go`, `internal/queue/redeliver_test.go`, `docs/operations.md` — `make test PKG='./internal/store/ ./internal/queue/'`
- [x] A-3. 에이전트가 결과 전송 대기 중인 명령의 자리를 돌려주고, 전송 전후에 같은 ID의 실행을 막는다. `internal/agent/agent.go`, `internal/agent/agent_test.go`, `internal/agent/commands.go`, `internal/agent/protocol_test.go`, `cmd/liftoff-agent/main.go`, `cmd/liftoff-agent/main_test.go`, `docs/operations.md` — `make test PKG=./internal/agent/` 결과 전송 실패 중 같은 ID를 다시 받아도 한 번만 실행
- [x] A 리뷰 1·2. 결과 전송의 재시도 대상과 전체 시간을 제한하고 종료 중에도 같은 기한을 쓴다. `internal/agent/agent.go`, `internal/agent/agent_test.go`, `internal/agent/commands.go`, `internal/agent/client.go`, `internal/agent/client_test.go`, `docs/operations.md` — `TestAgentResultRetries`, `TestAgentDeduplicatesWhileReportingAndAfterSuccess`
- [x] A 리뷰 3. 0016을 재실행하면 이전 시도가 남긴 인덱스를 제거하고 다시 만든다. `internal/store/migrations/0016_command_ack_index.sql`, `internal/store/migrate_upgrade_test.go`, `docs/operations.md` — `TestMigrateCommandIndexAfterInterruption`, `TestMigrateCommandAck`
- [x] A 리뷰 4. 실행기 시작 시 실제 빌더에 맞춰 큐의 빌드 자리 예약 방식을 한 곳에서 정한다. `cmd/liftoff-server/main.go`, `internal/remote/runner.go`, `internal/remote/queue.go`, `internal/remote/runner_db_test.go`, `internal/remote/runner_test.go`, `internal/queue/queue.go`, `internal/queue/turn.go`, `internal/queue/external_build_test.go` — `TestRunnerExternalBuilderDeploysWithoutAgentBuildSlots`, `TestExternalBuildsDoNotUseAgentBuildSlots`, `TestGateBeforeStart`
- [x] A 2차 리뷰. 결과 전송 첫 요청이 멈춰도 재시도로 성공하는지, 0016 재실행 뒤 인덱스의 컬럼 순서·부분 조건이 복구되는지 확인한다. `internal/agent/agent.go`, `internal/agent/client_test.go`, `internal/store/migrate_upgrade_test.go` — `TestAgentResultRetries`, `TestMigrateCommandIndexAfterInterruption`
- [x] PR #52 임대 갱신. 큐의 임대 시간으로 기본 주기를 계산하고 잘못된 주기는 작업 시작 전에 거부한다. `internal/queue/queue.go`, `internal/remote/queue.go`, `internal/remote/runner.go`, `internal/remote/runner_test.go`, `internal/remote/runner_db_test.go`, `cmd/liftoff-server/main.go`, `test/e2e/userapps_test.go` — `TestRunnerLeaseValidation`
- [x] PR #52 재전달. 선택한 행만 잠그는 구조는 받아들이지 않고 기존 쿼리를 유지한다(결정·메모). 코드 변경 없음 — `TestRedeliveryUsesCapacity`, `TestRedeliveryLeaseAcrossServers`, `TestExpiredDeliveryRespectsCapacityAndGeneration`
- [x] A-4. 전 서버와 에이전트를 A로 교체한 뒤 B 배포 직전에 기존 전달 건을 조회한다. 아래 점검 쿼리 결과가 0건인지 확인
  - 실행 기록을 찾지 못했다. B는 이미 운영 중이므로 user-onboarding 6단위 운영 시험에서 DB를 켤 때 같은 쿼리로 남은 건이 없는지 확인하고 체크한다(20초는 실제 `LIFTOFF_COMMAND_SILENCE`). 남아 있으면 그 명령은 침묵 한도 뒤 에이전트 유실로 판정돼 기존 복구 절차로 넘어갔어야 한다.
    `SELECT count(*) FROM commands WHERE status = 'delivered' AND ack_deadline IS NULL AND (reported_at IS NULL OR reported_at >= now() - interval '20 seconds');`
  - 2026-12-21 user-onboarding 6단위 운영 확인 때 운영 DB에서 0건.
- [x] B. 최초 전달을 기한 형식으로 전환하고 기존 시각 비교 경로와 시험의 1µs 보정을 지운다. 시험은 새 형식 행을 만드는 SQL과 `reported_at` 직접 수정 대신 `Poll`의 전달·보고로 행을 만든다. `internal/queue/queue.go`, `internal/queue/delivery.go`, `internal/queue/redeliver_test.go`, `internal/queue/limits_test.go`, `internal/store/migrate_upgrade_test.go`, `internal/api/limits_test.go`, `internal/remote/runner_db_test.go`, `internal/remote/commands_db_test.go`, `docs/operations.md` — `make test`, `TestPollRedeliversLostCommands`, `TestMigrateCommandAck`, `TestRunnerDeploysDespiteLostPollResponses`

## 테스트

- `make dev-up` 후 각 항목의 검사를 다시 돌려 통과해야 체크한다. `storetest.Freeze`와 `Clock.Advance`, 응답 폐기·실행 완료 신호를 쓴다. 고정 대기나 내부 열 값으로 판정하지 않는다.
- 같은 시각, 시계 역행 후 원래 시각 복귀, 만료 정각의 보고, 자리 0에서 보고한 뒤 목록에서 빠져도 기한 후 같은 ID가 오지 않아야 한다. 다른 머신·인스턴스의 보고는 무효다.
- 빈 목록·누락, 만료 직전·정각·재임대 직후, 반복 유실 뒤 `ErrAgentLost`, 허락·완료·무효·세대 교체를 확인한다. 같은 DB의 두 서버가 동시에 폴링해도 한 기한에 한 번만 받는다.
- 폴링 결과와 후속 작업 획득으로 전체·빌드 자리, 재전달 우선순위와 순서를 확인한다. HTTP 보고와 빌드·시작·전환 응답 유실 뒤 같은 ID로 한 번씩 실행해 배포 성공까지 본다.
- 가짜 서버가 결과 전송을 실패시킨 뒤 같은 ID를 다시 보낸다. 전송 대기 중에는 `Running`에 ID가 남고 전체·빌드 자리는 반환돼 다른 명령이 실행돼야 한다. 전송 성공·영구 거절·기한 만료 뒤에는 ID가 보고에서 빠지고 최소 20초 동안 재수신해도 실행 횟수는 1회다. 전송 신호와 시험 시계로 확인한다.
- 0014에서 진행 중인 명령을 둔 채 동시 업그레이드한다. 구버전↔A, A↔B가 전달·보고·재시도를 나눠 맡는 경우와 B→A 복귀를 검증한다. 이력이 많은 시험 DB에서 `EXPLAIN (ANALYZE, BUFFERS)`로 후보 조회 비용을 별도 점검한다.

## 결정·메모

- PR #52 — `Runner.Run`이 `RunnerQueue.LeaseDuration()`의 1/3을 기본 갱신 주기로 쓰고, 주기가 임대 이상이면 시작 오류를 반환한다. 서버와 시험에서 주기를 따로 지정하지 않는다. `test/e2e/userapps_test.go`도 시작 오류를 보고하도록 바꿨다.
- PR #52 — 재전달 쿼리는 빌드와 나머지를 각각 `FOR UPDATE SKIP LOCKED`로 뽑는 기존 구조를 유지한다. `Poll`이 빌드 수를 이미 전체 자리 이하로 자르므로 `LEAST`로는 잠금이 줄지 않는다. 잠그지 않고 빌드 후보를 먼저 고른 뒤 최종 행만 잠그면, 다른 트랜잭션이 잠근 빌드가 후보 자리를 차지해 그 뒤의 빌드가 이번 폴링에서 빠진다. 남는 잠금은 최대 빌드 자리 수(16 이하)이고 머신 행 잠금 아래의 짧은 `Poll` 트랜잭션이 끝나면 풀리며, 대기 명령 쿼리도 같은 구조다.
- 2차 리뷰 — [AWS SDK의 요청별·전체 기한 구분](https://docs.aws.amazon.com/sdk-for-java/latest/developer-guide/timeouts.html)에 따라 결과 전송 한 번은 10초로 제한한다. 첫 연결이 멈춰도 전체 30초 중 20초가 남아 백오프 뒤 다시 보낼 수 있다.
- 리뷰 1·2 — 결과 전송은 기존 전체 상한인 30초를 유지한다. 짧은 장애와 종료 중에도 재시도할 기회를 주면서 전송 지연이 서버의 침묵 판정을 무기한 미루지 않게 한다. 요청과 대기를 합산하며 종료 신호로 기한을 늘리거나 줄이지 않는다.
- 네트워크 오류·408·429·5xx만 재시도한다. 대기 상한을 1초부터 8초까지 두 배씩 늘리고 구간의 후반부에서 무작위로 고른다. 나머지 거절은 즉시 끝낸다. 전송을 포기하면 서버는 마지막 보고 뒤 침묵 한도를 넘겼을 때 `ErrAgentLost`로 복구한다.
- 근거 — [Google Cloud Storage(2026)](https://cloud.google.com/storage/docs/retry-strategy)는 재시도할 오류를 구분한다. [AWS SDK(2026)](https://docs.aws.amazon.com/sdkref/latest/guide/feature-retry-behavior.html), [Azure(2026)](https://learn.microsoft.com/en-us/azure/architecture/best-practices/transient-faults), [gRPC(2025)](https://grpc.io/docs/guides/retry/)는 지수 백오프와 지터로 요청을 분산한다. [Google IAM(2026)](https://docs.cloud.google.com/iam/docs/retry-strategy)은 전체 기한을, [Cloudflare Queues(2026)](https://developers.cloudflare.com/queues/configuration/batching-retries/)는 재시도 횟수를 제한한다.
- 리뷰 3·4 — [PostgreSQL 17](https://www.postgresql.org/docs/17/sql-createindex.html)의 권장 복구 절차를 0016에 넣었다. 외부 빌드 여부는 `Runner.Run`이 첫 작업 전에 `RunnerQueue.SetExternalBuilds`로 설정해 운영과 시험의 조립이 어긋나지 않게 했다.
- A-3 추가 — 교체 가능한 명령 추적기는 `internal/agent/commands.go`에 분리했다. 침묵 한도를 바꾼 서버와 맞추기 위해 `cmd/liftoff-agent/main.go`에서도 같은 설정을 읽고 `cmd/liftoff-agent/main_test.go`와 `docs/operations.md`에 반영한다. `internal/agent/protocol_test.go`가 서로 다른 삭제·정리 명령에 같은 ID를 써 중복으로 걸러진 문제는 명령별 ID로 고쳤다.
- A-1 추가 — `internal/queue/turn.go`의 `Sweep.Empty`가 비공개 DB 기록 ID를 검사해 다른 큐가 만든 목록을 무시했다. 공개 정리 대상 두 목록으로 검사하고 `internal/queue/turn_test.go`에서 검증한다.
- A-2 측정 — 로컬 PostgreSQL 임시 테이블에서 완료 10만 건과 미확인 20건으로 재전달 쿼리를 실행했다. 빌드·기타 모두 부분 인덱스를 사용했고 8건 재임대에 0.586ms가 걸렸다(단일 실행).
- 리뷰 대상은 폴링 응답 유실 판정이다. 현재 `reported_at = delivered_at`은 고정 시계나 역행 후 같은 시각에 다시 보고하면 참이다. 초안의 보고 여부만으로는 매 폴링마다 재시도하므로 전달 시도마다 기한도 둔다.
- 최초 전달은 `delivered`, `acknowledged=false`, `ack_deadline=DB 현재 시각 + min(2초, CommandSilence/2)`로 기록한다. 기본 2초는 미확인 응답을 다시 보내기까지의 대기 시간이다. 정상 ACK의 최장 지연보다 길게 잡고 침묵 한도(기본 20초) 안에 재시도할 여지를 둔다.
- 이미 수신한 명령의 경우를 본다. 폴링은 순차적이고 ACK가 다음 폴링에 실리므로, 기한은 결과가 기록되기 전에 끝난 명령의 재전달 간격만 정한다. 이른 재전달은 에이전트의 중복 무시로 막는다.
- 전달은 최소 한 번(at-least-once)이다. 에이전트 동작은 바꾸고 통신 형식은 유지한다. 실행이 끝나면 전체·빌드 자리를 즉시 반환하고 결과 전송을 진행하는 동안만 ID를 `Running`에 계속 싣는다.
- 전송 성공·포기 후에는 `Running`에서 빼고 침묵 한도 이상(기본 20초) ID를 기억한다. 실행 중·전송 대기·보관 중인 ID는 실행 허락을 다시 요청하기 전에 무시한다. 에이전트가 쓰는 ID 등록·상태 전환·조회용 작은 인터페이스로 저장소를 교체할 수 있게 한다. 머신당 에이전트 하나이며 재시작하면 인스턴스 ID가 바뀌고 다른 인스턴스로 재전달하지 않으므로 메모리에만 둔다.
- 같은 머신·인스턴스의 `Running` 보고를 자리 계산 전에 일괄 반영한다. 한 번 확인하면 목록에서 빠져도 유지한다. 기한이 지나도 재선점 전에 들어온 보고가 우선이다. 실행 허락·완료는 상태 전이로 제외한다. ACK는 명령 수신만 뜻하며 성공은 기존 결과 API로 확정한다.
- 같은 인스턴스의 미허락 `delivered` 중 미확인이고 `ack_deadline <= DB 현재 시각`이며 침묵 한도 안인 것만 같은 ID로 재전달한다. 기한만 갱신한다. 같은 ID의 늦은 보고도 수신 증거이므로 시도 번호는 보내지 않는다. `reported_at`은 최초 전달과 실제 보고에만 적어 반복 유실로 `WaitCommand` 종료가 밀리지 않게 한다. DB 시계 역행은 만료를 늦출 수 있다.
- 머신 행 잠금 뒤 같은 트랜잭션에서 보고, 만료 건 선점, 신규 전달, 잔여량 기록을 끝낸다. 빌드·기타별 `LIMIT`, `created_at, id` 순서, `FOR UPDATE SKIP LOCKED`와 조건부 `UPDATE RETURNING`을 쓴다. 실패 시 전부 롤백한다. 앱 잠금·세대 검사·실행 허락은 유지한다.
- 0015는 두 열을 NULL 허용으로 추가한다. 0016은 미확인 전달 건의 머신·인스턴스·기한 부분 인덱스를 별도 마이그레이션에서 트랜잭션 없이 `CREATE INDEX CONCURRENTLY`로 만든다. 중단 후 재실행하면 남아 있는 인덱스를 자동 제거한 뒤 재생성한다. 과거 시각으로 ACK를 복원하지 않는다.
- A는 기한이 없고 ACK도 없는 기존 건에만 종전 처리를 유지하고 모든 실행 보고에 ACK를 함께 쓴다. 구버전이 남아 있는 동안 기존 결함은 남는다. A는 기한이 있는 건에 새 규칙만 적용한다. 구버전은 ACK를 기록하지 못하므로 B와 섞지 않는다.
- B 배포 직전 `docs/operations.md`의 절차로 아래 쿼리를 실행한다. `$1`은 운영 중인 침묵 한도(초)다. 기존 전달 건이 없거나 모두 마지막 보고 기준으로 한도를 넘었을 때만 0건이다. 남아 있으면 전환을 미루고 다시 확인한다.

```sql
SELECT count(*) FROM commands
WHERE status = 'delivered' AND ack_deadline IS NULL
  AND (reported_at IS NULL OR reported_at >= now() - make_interval(secs => $1));
```

- B 구현 — 재전달 후보는 `acknowledged IS NOT TRUE AND ack_deadline <= 현재 시각` 하나다. 기한이 NULL인 건은 비교에서 빠지므로 따로 분기하지 않고, 인덱스 조건과 같은 식을 써 0016 인덱스를 그대로 쓴다. 기한 계산은 `Queue.ackLease` 한 곳에 두고 최초 전달과 재전달이 같이 쓴다. 인터페이스는 넓히지 않았다.
- B 시험 — A가 넘긴 형식의 행은 A 코드가 없어 0014 스키마의 SQL 삽입으로만 만든다(`TestMigrateCommandAck`). 그 밖의 전달 건은 모두 `Poll`로 만든다. 폴링 응답 유실 시험은 고정 시계에서 응답을 버릴 때 기한만큼 시계를 넘긴다. `internal/queue/limits_test.go`의 전달 직후 1초 보정도 지웠다. `internal/api/limits_test.go`는 보정이 없어 주석만 고쳤다.
- B의 A↔B 혼재 — A가 넘긴 명령의 응답이 유실된 뒤 B가 폴링을 받으면 재전달하지 않고 침묵 한도 뒤 `ErrAgentLost`로 넘긴다. 교체 중에만 생기며 중복 실행은 없다.
- B는 기존 전달 건의 확인 여부가 불명확하면 재전달하지 않는다. 보고·허락·결과는 계속 받고 실제 유실은 침묵 한도 후 기존 복구 절차로 넘긴다. B에서 A까지는 열을 유지한 채 복귀한다. 그 이전 버전이나 Down은 새 형식의 진행 건과 의존 서버를 모두 정리한 뒤에만 허용한다.
- API는 배포 요청용 `DeploymentRequests` 4개 메서드와 에이전트용 `AgentCommands`의 `Poll/Grant/FinishCommand`를 분리해 주입한다. 에이전트의 `agent.Server`는 유지한다. Executor는 `ExecutionQueue`의 `CreateCommand/WaitCommandWithin/StageCompleted/Finish`만 쓴다. Runner는 `RunnerQueue`에 차례·배포·복구·정리와 Executor에 필요한 메서드만 조합한다. 임대 갱신 주기는 실행기가 큐의 임대 시간에서 구하고 재시작 간격은 조립부에서 정한다. 소비자는 큐의 공개 값·오류만 공유하며 SQL과 구체 큐에 의존하지 않는다.
- 범위 밖은 에이전트 통신 형식 변경, 별도 ACK 호출, 외부 브로커 도입, 실행 자체의 정확히 한 번 보장, 배포 순서·빌드·배치 정책 변경이다.

근거 6건은 모두 수신 후 일정 기간 재수신을 막고 확인이 없으면 다시 받을 수 있게 한다. 연도는 발행·갱신·검토 기준이다.

| 지역·연도 | 자료 | 확인한 동작 |
|---|---|---|
| 미국 2022 | [Google Pub/Sub](https://cloud.google.com/blog/products/data-analytics/cloud-pub-sub-exactly-once-delivery-feature-is-now-ga/) | ACK 성공 뒤 재전달을 막고 기한 만료나 NACK 때 재전달한다. |
| 미국 2023 | [AWS SQS](https://aws.amazon.com/blogs/apn/understanding-amazon-sqs-and-aws-lambda-event-source-mapping-for-efficient-message-processing/) | 처리 성공 시 삭제하며 삭제하지 않으면 숨김 시간이 끝난 뒤 다시 보인다. |
| 미국 2026 | [Azure Service Bus](https://learn.microsoft.com/en-us/azure/service-bus-messaging/message-transfers-locks-settlement) | Peek-Lock에서 Complete로 제거하고 잠금 만료 시 다시 전달한다. |
| 중국 2026 | [Alibaba Cloud RocketMQ](https://www.alibabacloud.com/help/en/apsaramq-for-rocketmq/cloud-message-queue-rocketmq-5-x-series/developer-reference/consumption-retries) | SimpleConsumer가 InvisibleDuration 안에 결과를 보내지 않으면 재시도한다. |
| 일본 2022 | [Classmethod 실험](https://dev.classmethod.jp/articles/check-sqs-visibility-timeout-behavior/) | SQS Standard와 FIFO에서 숨김 시간 전후의 재수신과 후속 메시지 순서를 실측했다. |
| 프랑스 2025 | [Scaleway Queues](https://www.scaleway.com/en/docs/queues/quickstart/) | 수신해도 자동 삭제하지 않으며 숨김 시간 동안 같은 소비자도 다시 받을 수 없다. |
