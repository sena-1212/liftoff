# app-instances

나중에 앱 하나를 컨테이너 여러 개로 돌릴 때 코드를 추가해서 넣을 수 있게, 배포 하나의 컨테이너를 이름 하나가 아니라 목록으로 다룬다.
목록에는 지금처럼 하나만 들어가고 사용자가 보는 동작은 그대로다. 배포 흐름, 전환과 판정, 프록시 대상, 점검과 정리를 바꾸고 DB, API, 서버와 에이전트가 주고받는 형식은 바꾸지 않는다.
하지 않을 것: 개수를 정하는 화면이나 API, 여러 VM에 나누기, 일부만 바뀐 뒤 실패하거나 중단됐을 때 되돌리는 처리.

## 바뀌는 파일
PR 하나다. 마이그레이션은 없다.

- `internal/deploy/deploy.go` — `Job.Containers`·`Job.PreviousContainers`, `Result.Containers`, `SwitchRequest.Containers`·`SwitchRequest.Added`, `Flow`
- `internal/deploy/switch.go` — `SwitchObservation.Targets`, `SwitchGrant.Containers`·`SwitchGrant.Added`, `JudgeSwitch`, 순서와 상관없이 두 목록을 비교하는 `SameContainers`
- `internal/deploy/fake.go`
- `internal/kamalproxy/kamalproxy.go` — `Target` → `Targets`, 컨테이너마다 `--target`
- `internal/agent/protocol.go` — 지금 JSON 그대로인 `SwitchPayload`·`SwitchResult`와 목록 사이의 변환, `ObserveResult`
- `internal/agent/agent.go` — `ProxyDriver.Targets`, 대상인지 보는 비교
- `internal/queue/queue.go`, `internal/queue/turn.go`, `internal/queue/requests.go` — `Job`·`Turn`·`Verifying`의 컨테이너 목록, 이름을 정하는 `containersOf`, `CanceledBy`
- `internal/remote/remote.go`, `internal/remote/runner.go` — 목록으로 전환·판정·점검·확정
- 시험: `internal/deploy/`, `internal/kamalproxy/`, `internal/agent/`, `internal/queue/`, `internal/remote/`의 `_test.go`
- `internal/agent/protocol_test.go`(새 파일) — JSON이 `3f38473`과 같은지
- `test/e2e/proxyinstance_test.go` — 바뀐 필드 이름
- `test/e2e/proxyfacts_targets_test.go`(새 파일) — kamal-proxy에 대상이 둘일 때의 동작
- `plan/app-instances.md`

## 작업 순서
- [x] 1. **전환과 프록시 대상을 목록으로.**
  - 프록시 호출 한 번에 대상 컨테이너마다 `--target`을 넣는다. 하나면 지금과 같은 명령이다.
  - `SwitchRequest.Containers`는 전환한 뒤의 프록시 대상 전체다. 하나씩 교체하는 중에는 새것과 이전 것이 섞인다. 이번 전환이 새로 넣는 컨테이너는 `SwitchRequest.Added`와 `SwitchGrant.Added`에 따로 둔다.
  - 전환 성공은 프록시의 대상과 이 목록이 같을 때다. 대상 목록이 비면 재등록하고, 다르면 지금처럼 불일치만 표시한다.
  - 에이전트의 삭제·정리·재시작·중단(abort)은 그 컨테이너가 대상 목록에 있는지로 판단한다. 이 명령들은 지금처럼 컨테이너 하나(정리는 목록)를 받는다.
  - `Containers`가 비어 있으면 대상과 같다고 보지 않는다. 지금은 둘 다 비면 성공으로 판정한다.
  - 주고받는 JSON은 지금 필드(`Container`, `Target`) 그대로다. `Container` 하나로 `Containers`와 `Added`를 채운다. 목록과의 변환은 `internal/agent/protocol.go`에서만 한다.
    - 쓰는 곳: 서버의 `Switch`·`Register`·`Judge`·`grantOf`·`observe`·`inspect`, 에이전트의 `switchTraffic`·`observe`.
    - 컨테이너가 둘 이상이면 명령을 만들기 전에 `*deploy.Failure`로 끝낸다(일반 오류로 끝내면 확인 중에 걸려 그 앱의 배포와 롤백이 막힌다). 프록시 대상이 둘 이상이면 지금처럼 대상을 읽지 못한 것으로 알린다.
  - 파일: `internal/deploy/deploy.go`, `internal/deploy/switch.go`, `internal/deploy/fake.go`, `internal/kamalproxy/kamalproxy.go`, `internal/agent/protocol.go`, `internal/agent/agent.go`, `internal/remote/remote.go`, `internal/remote/runner.go`, `internal/agent/protocol_test.go`, `test/e2e/proxyinstance_test.go`
  - 확인: `make test`(판정은 대상이 같음·순서만 다름·일부만 같음·없음, 목록이 빔, 프록시 명령은 컨테이너 1개와 2개, `3f38473`의 JSON을 고정해 두고 읽기와 쓰기가 같은지), `go vet -tags e2e ./test/e2e/`
- [x] 2. **배포 흐름과 기록을 목록으로.**
  - 컨테이너 이름은 `internal/queue/`의 `containersOf` 한 곳에서 정해 `Job`, `Verifying`, 정리 후보, 취소한 배포에 넣는다. 지금은 `deploy.ContainerName` 하나를 돌려준다. `deploy.Flow`와 `internal/remote/`는 이름을 만들지 않는다.
  - `Flow`는 컨테이너를 하나씩 교체한다: 새것 하나를 띄우고, 전환하고, 빠진 이전 것을 지운다.
    - i번째(0부터) 전환의 대상은 `new[:i+1] + prev[i+1:]`이다. 이전 것이 모자라면(첫 배포 포함) 더하기만 하고, 남는 이전 것은 마지막 전환에서 모두 뺀다.
    - 마지막 전환에서 빠진 이전 것은 지금처럼 결과를 기록한 뒤에 지운다.
    - 하나면 한 번만 돌고, 명령의 순서와 기록하는 단계가 지금과 같다.
  - 첫 전환이 성공하기 전의 실패·취소·결과 모름은 지금과 같이 처리한다. 첫 전환이 성공한 뒤 다음 교체에서 생긴 실패·취소·기록 오류는 모두 결과 모름으로 끝내고 `Flow`는 아무것도 지우지 않는다.
  - `Turn`의 서비스 중인 컨테이너는 지금처럼 `deployments.container`에서 읽어 목록으로 만든다.
  - `CanceledBy`는 취소한 배포의 ID, 컨테이너 목록, 종료 대기를 함께 돌려주고 `StopTimeoutOf`는 없앤다.
  - `Result.Containers`는 컨테이너 실행을 시도한 뒤에만 채운다. 빌드에서 실패한 배포에는 지금처럼 이름을 남기지 않는다.
  - `deployments.container`에는 지금처럼 이름 하나를 적는다. 목록과 이 열을 바꾸는 코드는 `internal/queue/` 안에만 둔다.
  - 파일: `internal/deploy/deploy.go`, `internal/queue/queue.go`, `internal/queue/turn.go`, `internal/queue/requests.go`, `internal/remote/runner.go`
  - 확인: `make test`(컨테이너 1개일 때 명령과 기록의 순서가 지금과 같음, 2개일 때 하나씩 교체하고 전환마다 대상 목록이 맞음, 첫 교체의 실패·결과 모름·취소, 이전 것이 없거나 개수가 다를 때의 목록, 둘째 교체의 실패·취소·기록 오류에서 `Flow`가 아무것도 지우지 않음)
- [x] 3. **점검과 확정을 목록으로.**
  - 점검은 서비스 중인 컨테이너마다 상태를 읽어 적고, 멈춘 것을 다시 시작한다. 결과를 모르는 재시작이 생기면 거기서 멈춘다. 첫 컨테이너는 지금의 조회 명령이 대상과 함께 읽고, 나머지는 기존 조회 명령을 하나씩 더 보낸다.
  - 끝났는지 모르는 전환은 `Added`만 일시 정지(abort)한다. 앞선 abort가 있었는지도 `Added`로 본다.
  - 중단된 배포의 확정은 컨테이너 하나만 다룬다. `containersOf`가 하나만 돌려주므로 일부만 바뀐 배포는 생기지 않는다. 둘 이상을 돌려주게 하면 첫 전환은 대상이 하나일 때(이전 컨테이너가 없거나 하나) 성공하므로, 명령 형식의 제한만으로는 막히지 않는다.
  - 파일: `internal/remote/remote.go`, `internal/remote/runner.go`
  - 확인: `make test`(서비스 중인 컨테이너가 2개일 때 상태 읽기와 멈춘 것만 재시작, 목록에 있지만 `Added`가 아닌 컨테이너는 abort하지 않음, 1개일 때 보내는 명령의 종류와 순서가 지금과 같음)
- [x] 4. **실제 프록시에서 확인.**
  - kamal-proxy에 대상 두 개를 넣으면 둘 다 건강할 때만 전환되고, 하나가 멈춰 있으면 이전 대상이 남고, `list --json`에 둘 다 나오는지 본다. 대상 두 개 중 하나만 새것으로 바꾼 목록으로도 요청이 끊기지 않고 전환되는지 본다.
  - 파일: `test/e2e/proxyfacts_targets_test.go`, `plan/app-instances.md`
  - 확인: `make e2e RUN='ProxyFacts'`, `make lint`, 모든 e2e 시험이 이 변경으로 한 번 이상 통과(실패했던 시험은 원인을 확인한 뒤 `RUN`으로 골라 다시 통과시킨다. 전체를 한 번에 통과시킬 필요는 없다)

## 테스트
- 완료 기준: 기존 `make test`가 통과하고, 모든 e2e 시험이 이 변경으로 한 번 이상 통과한다. 실패했던 시험은 원인을 확인한 뒤 골라서 다시 통과시킨다. 그 뒤에 코드를 고치면 그 코드를 지나는 시험만 다시 돌린다. 기존 e2e는 `test/e2e/proxyinstance_test.go`의 필드 이름 말고는 고치지 않는다. 단위 시험도 이름이 바뀐 필드와 함수만 고치고 기대하는 동작은 바꾸지 않는다.
- 컨테이너 2개는 단위 시험과 프록시 시험에서만 본다. 서버가 2개를 만드는 길은 열지 않는다.
- 운영 확인: 다음에 운영 서버를 켜서 새 이미지를 올릴 때 배포와 롤백을 한 번씩 하고, `GET /apps/{name}`의 컨테이너가 `running`이며 확인 시각이 갱신되는지 본다.

## 결정·메모
- **DB는 여러 개를 실제로 켤 때 바꾼다.** 컨테이너 이름은 앱 이름과 배포 ID로 다시 만들 수 있고 상태는 점검마다 새로 읽으므로, 나중에 옮겨도 잃는 값이 없고 일도 같다. 지금 만들면 옛 서버가 만든 배포에 새 행이 없는 경우까지 다뤄야 한다.
- 그때 더할 것: 배포마다 컨테이너 행을 두는 테이블(배포 ID, 이름, 상태, 확인 시각). 배포를 시작하는 트랜잭션에서 행을 만들고 `internal/queue/`와 `internal/store/`가 그 행을 읽는다. 앱이 가리키는 것은 계속 배포(`apps.serving_deployment_id`) 하나다.
- 그대로 두는 것
  - `apps.serving_deployment_id`: 배포 하나가 컨테이너 여러 개를 가지므로 바꿀 필요가 없다.
  - `apps.machine_id`: 여러 VM에 나누는 작업에서 프록시와 주소까지 함께 정한다.
  - `apps.container_*`, `GET /apps/{name}`의 `container`: 위 테이블과 함께 바꾼다.
  - `deploy.ContainerSpec`, `deploy.Runtime`, `internal/dockerrt/`: 이미 컨테이너 하나를 다루는 단위라 여러 번 부르면 된다.
- 여러 개를 켤 때 조심할 것
  - 둘째 컨테이너 이름을 `liftoff-<앱>-<배포>-2`로 지으면 이름이 `<앱>-<배포>`인 다른 앱의 2번 배포와 겹친다. 앱 이름에 쓸 수 없는 `.`으로 나눈다.
  - 새 버전은 하나씩 나눠서 교체하고, 실패하면 전체를 이전 버전으로 되돌린다(교체하는 동안의 메모리를 줄이려는 사용자 결정). 교체 순서는 이번에 `Flow`에 넣고, 되돌리기와 중단된 교체의 확정은 그때 만든다. 이것 없이 켜면 안 된다.
  - `container_removed`는 그 배포의 컨테이너가 모두 없어졌을 때만 표시한다.
  - `internal/agent/protocol.go`에 목록 필드를 더하고, 모든 서버와 에이전트가 그 버전 이상일 때 켠다.
  - 이 밖에 고칠 곳
    - 배포마다 전환이 한 번이라고 전제하는 곳: `internal/queue/turn.go`의 최신 switch 조회(확정, `keep_container`), `internal/queue/requests.go`의 롤백 거절(교체하는 내내 거절된다), `completed_stage` 기록.
    - 상태와 재시작이 앱에 하나인 곳: `RecordContainerState`, `markRestart`(1분에 하나만 다시 시작한다), `internal/store/apps.go`, `internal/api/apps.go`.
    - `containersOf`, `MarkContainersRemoved`.
- kamal-proxy v0.10.4에서 확인한 것(`test/e2e/proxyfacts_targets_test.go`): 대상 두 개는 둘 다 건강해진 뒤 한 번에 설치되고 `list --json`에 둘 다 나온다. 하나가 멈췄거나 일시 정지돼 있으면 전환이 실패하고 이전 대상이 남는다. 하나만 새것으로 바꾼 목록으로 전환하고 빠진 컨테이너를 지워도 요청이 끊기지 않는다.
- 그래서 확정은 `Added` 가운데 하나를 정지해 대상이 아닌 것을 확인하면 나머지를 abort하지 않는다. 그 전환은 더 일어날 수 없다.
- 컨테이너가 하나도 없는 요청도 둘 이상일 때처럼 `*deploy.Failure`로 끝낸다. 아무것도 띄우지 않은 배포가 성공으로 기록되지 않게 `Flow`에서도 막는다. 지금은 이런 요청이 생기지 않는다.
- 주고받는 형식을 바꾸지 않으므로 서버와 에이전트 중 한쪽만 새 버전이어도, 이전 이미지로 되돌려도 지금처럼 동작한다. 형식을 미리 바꾸면 1개인 동안 얻는 것 없이 전환 판정에 옛 형식을 읽는 코드가 생긴다.
- PR을 나누지 않는다. 같은 타입을 여러 패키지가 함께 쓰므로 나누면 중간에만 쓰는 변환 코드가 생긴다.
