상위: `spec/resume-deploy-2-switch.md`

# resume-deploy-2-switch

## Context
빌드가 끝난 뒤 컨테이너 실행이나 트래픽 전환 중에 중단된 배포를 지금은 실패로 끝낸다. 확인 중에 전환 여부를 확인하는 것까지는 지금 코드를 쓰고, 전환되지 않았으면 같은 기록을 진행 중으로 되돌려 1단위의 이어받기로 끝낸다. PR 하나이고 서버와 에이전트를 함께 고친다. 화면과 infra는 고치지 않는다.

`verifying` → `settle`이 전환 여부 확인 → 전환됐으면 성공 / 확정된 실패면 실패 / 그 밖이면 `Continue`로 `running` + `retry_at`(만료된 차례) → `claimResume`이 배포 자리를 얻어 잡음 → 남은 컨테이너를 지우고 실행부터, 또는 전환부터 → 또 중단되면 `verifying`.

되돌릴지는 `settle` 한 곳에서만 정한다. 배포하던 서버가 살아 있어도 중단으로 잃은 결과는 `Unknown`으로 끝내 `verifying`을 거친다.

## 바뀌는 파일
각 패키지의 `*_test.go`를 함께 고친다.
- `internal/store`: `migrations/0028_resume_switch.sql`(새 파일), `apps.go`
- `internal/queue`: `resume.go`, `turn.go`, `queue.go`, `requests.go`
- `internal/deploy`: `deploy.go`(`Failure`), `switch.go`
- `internal/remote`: `runner.go`, `resume.go`, `remote.go`, `queue.go`
- `internal/agent/agent.go`, `internal/dockerrt/runtime.go`, `internal/kamalproxy/kamalproxy.go`, `internal/protocol/protocol.go`
- `test/e2e`(interrupt, shutdown, late, 프록시 재시작), `docs/design.md`, `docs/operations.md`, `plan/resume-deploy-2-switch.md`

## 작업 순서
- [x] 1. **DB와 "이어갈 배포" 조건**
  - `0028`: `deployments.launch_generation bigint`(NULL 허용). 컨테이너를 마지막으로 다시 띄우기로 한 세대이고, NULL이면 처음부터다.
  - **이어갈 배포**(`store.SQLContinuable`) = `running` + `retry_at IS NOT NULL` + `SQLResumable`이 아님(빌드 결과가 있거나 빌드하지 않는 종류) + 배포 가능한 앱. 배포하던 중에 죽은 `running`은 `retry_at`이 없어 지금처럼 `verifying`으로 간다.
  - `TakeOverExpired`는 이어갈 배포를 건드리지 않는다. 1단위 서버는 이 조건을 몰라 `verifying`으로 넘겨받아 확정하므로 기준 17이 된다.
- [x] 2. **명령이 어느 시도의 것인지**

  | 볼 것 | 범위 |
  |---|---|
  | 롤백·일시 중지·삭제의 전환 명령(`RequestRollback`, `stopDeployments`) | `c.generation = d.generation`(되돌린 뒤) |
  | 실행·전환을 허락했는지, 보고된 실패, abort 여부, `Unsettled`의 전환 명령, `sqlStartKnown` | `c.generation > coalesce(d.launch_generation, 0)`(마지막으로 다시 띄우기로 한 뒤). abort 명령에는 배포 ID가 없으므로 `AbortAttempted`에 배포 ID를 넘겨 비교한다 |

  `Continue`(4)가 `d.generation`을 확정하던 차례의 세대로 올리므로, 기다리는 동안에는 되돌린 뒤의 전환 명령이 없다. `launch_generation`도 그 차례의 세대라, 같은 차례에서 보낸 abort가 다음 시도에 섞이지 않게 `>`로 본다.
- [x] 3. **확정된 실패와 잃은 것 나누기**
  - `deploy.Failure.Interrupted`(중단 때문에 하지 못함)를 더한다. 에이전트가 채워 실행·전환 명령의 결과에 `interrupted`로 보낸다: 종료 신호로 끊긴 이미지 받기와 준비, `grant`의 `not started`, 전환 준비 실패(프록시를 앱 네트워크에 붙이지 못함 포함)와 프록시 응답 없음, 컨테이너 이름 충돌(`dockerrt`가 채움).
  - 이전 에이전트는 이 값을 보내지 않으므로 실패 문구로 알아본다. `internal/remote/resume.go`의 함수 하나에만 두고 `2e48429`의 문구로 시험한다. `not started:`, `switch could not attach proxy to app network`, `switch could not be prepared`, `proxy is not available`은 앞부분으로, `create container`는 이름 충돌 문구가 있을 때만, `pull image`와 `prepare app network`는 `context canceled`로 끝날 때만 중단으로 본다.
  - `Executor.Start`·`Switch`는 `Interrupted`면 `Failure`가 아닌 오류를 돌려준다. 그러면 `Flow`가 `Unknown`으로 끝난다.
  - `deploy.Judgement.Lost`를 더한다. 프록시 재시작, 시작 기한(`StartBy`)이 지난 `CallNotStarted`, 기한 만료, 코드 없는 `CallRejected`(요청이 프록시에 닿지 못함), 프록시가 그 뒤 재시작했는데 대상이 다른 `CallSucceeded`(VM이 꺼지며 프록시의 상태 파일을 잃음)에 참이다. `Executor.Switch`는 `Lost`도 `Unknown`으로 돌린다.
  - 프록시 설정 충돌은 `kamalproxy`가 `CallRejected`와 코드 `liftoff`로 분류한다. 이전 에이전트의 충돌은 지금처럼 `CallLost`라 다시 시도한다.
- [x] 4. **확인 중인 배포(`settle`)**
  - 전환을 허락한 배포: 판정 기한 전에 결과를 모르면 새 컨테이너를 멈추지 않고 차례를 놓았다가 `retryDelay`(2초) 뒤에 다시 본다. 기다릴지는 `confirmSwitch`를 부르기 전에 정하고, `confirmSwitch`가 하는 일은 바꾸지 않는다. 기한이 지난 뒤에는 지금처럼 `confirmSwitch`로 멈추고 대상을 다시 읽어 확정한다. 이때 `confirmSwitch`가 새로 만드는 실패 판정도 `Lost`다. 일시 중지·삭제한 앱은 지금처럼 바로 멈춘다.
  - 전환되지 않았으면 위에서부터 먼저 맞는 것을 따른다.

    | 상황 | 결과 |
    |---|---|
    | 일시 중지·삭제한 앱 | 지금처럼 실패로 확정 |
    | 전환 판정이 `Lost`, 또는 헬스체크 실패인데 그 컨테이너를 abort한 적이 있음 | 잃음 |
    | 전환 판정이 그 밖의 실패 | 그 이유로 실패(`Code`, `Detail` 포함) |
    | 실행·전환 명령이 실패로 보고됨 | `Interrupted`면 잃음, 아니면 그 이유로 실패(`Code`, `Permanent` 포함. 이미지가 없으면 복원을 더 예약하지 않는다) |
    | 허락받은 실행이 `started`이고 `sqlCommandLost`가 아님 | 기다림 |
    | 컨테이너 상태를 읽지 못함 | 기다림 |
    | 실행을 허락한 적이 없고 컨테이너도 없음 | 세지 않고 실행부터 |
    | 실행을 허락한 적이 없는데 컨테이너가 남아 있음(앞의 삭제 실패) | 잃음 |
    | 컨테이너가 `running`이나 `restarting` | 세지 않고 전환부터 |
    | 그 밖의 컨테이너 상태 | 잃음 |

  - 잃었으면 남은 컨테이너를 지운 뒤 `Continue`를 부른다. 지우지 못해도 되돌리고 5에서 다시 지운다. 두 번 지우는 것은 다음 시도를 기다리는 동안(최대 5분) 쓰지 않는 컨테이너를 남기지 않기 위해서다.
  - `Queue.Continue(turn, id, from, lost)`: `lockTurn`으로 차례를 확인하고 배포 가능한 앱의 `verifying`인지 다시 본 뒤 `status='running'`, `generation`=이 차례의 세대, `retry_at`(세지 않으면 지금, 잃었으면 `buildRetryDelay`만큼 뒤), `completed_stage`(실행부터면 `build`, 전환부터면 `start`)를 적고 대기 사유를 비운 뒤 차례를 만료시킨다. 잃었으면 `retries`를 올리고 `launch_generation`도 이 세대로 한다. `build_generation`이 NULL이면 바꾸기 전의 `generation`으로 고정한다(에이전트 빌드 자리 계산이 달라지지 않게).
  - `retries`가 5면 되돌리지 않고 Liftoff 쪽 실패로 `FinishVerifying`을 부른다. 복원은 그 안의 `retryRestore`가 다음 복원을 예약한다.
  - 되돌린 뒤에는 `ReleaseTurn`을 부르지 않는다. 차례가 비면 이전 서버가 `running` 기록을 영영 잡지 못한다. `Continue`가 오류를 돌려주면 반영됐는지 모르므로 이때도 부르지 않고 임대 만료에 맡긴다. `handle`은 이 두 경우를 `Undelivered`보다 먼저 본다.
- [x] 5. **이어서 실행(`claimResume`, `Runner.run`)**
  - `claimResume`이 이어갈 배포도 후보로 삼는다: 에이전트 연결, `retry_at` 지남, `free_commands`가 있음. 사용자의 동시 빌드 자리와 머신의 `free_builds`는 보지 않고 `waitingRetries`에도 세지 않는다. 잡으면 `retry_at`을 비우고 `generation`을 이 차례의 세대로 올리고 `job.Image`를 채운다. `startRetry`는 타지 않고 `build_generation`과 빌드 시간 열은 그대로 둔다.
  - 실행부터면 남은 실행 명령이 끝나기를 기다려(`waitStartSettled`) 컨테이너를 지운 뒤 `Flow`를 돈다. 전환부터면 컨테이너 상태를 읽어 떠 있을 때만 `Flow`를 돌리고, `Start`만 건너뛰는 `Runtime`으로 `Executor`를 감싼다. 지우지 못했거나 떠 있지 않으면 `verifying`으로 돌린다.
  - `dockerrt.Remove`는 처음 조회한 컨테이너 ID로 멈추고 지운다. 같은 이름을 다시 쓰므로, 늦게 끝난 앞 삭제가 새 컨테이너를 지우지 않게 한다.
  - `Flow`, 종료 유예, 배포 자리는 처음 배포할 때와 같다.
- [x] 6. **문서**(요구 10): `docs/design.md`, `docs/operations.md`

## 테스트
- 실행할 명령과 다시 쓸 시험은 spec의 `## 검증 방법`을 따른다. 기대값은 구현이 아니라 spec의 완료 기준에서 쓴다. `TestJudgeSwitch`, `TestConfirmSwitchAbortsOnlyAddedContainers`, `TestRunnerWaitsForDrainAfterLostSwitchResult`, `TestRollbackRejectedOnceSwitchIsSent`, `TestTakeDownAfterSwitchSent`의 지금 기대는 그대로 통과해야 한다. `reason_db_test.go`의 "proxy failure"는 가짜 에이전트의 응답에 코드 `liftoff`만 넣고 기대값은 그대로 둔다.
- `internal/deploy`: `Judgement.Lost`를 표로 본다. `internal/kamalproxy`는 설정 충돌의 분류, `internal/dockerrt`는 이름 충돌과 ID로 지우기를 본다.
- `internal/queue`: 4·5의 조건, 되돌린 뒤의 롤백·일시 중지·삭제, 자리와 순서, 두 서버가 동시에 잡기. 기준 17은 네 상태를 `6019c6b`의 `TakeOverExpired`·`ClaimTurn`·`Unsettled`·`FinishVerifying` 조회문으로 확정한다.
- `internal/remote`: 완료 기준 1의 배포 5종류 × 중단 지점 3곳 × 중단 3가지를 가짜 에이전트로 돌리고, 4의 표를 줄마다 확인한다. 이전 에이전트는 `interrupted`를 보내지 않는 가짜 에이전트로, VM 재부팅은 에이전트 인스턴스·프록시 인스턴스를 함께 바꿔 본다.
- e2e: 중단 시험의 기대를 "이어져 성공"으로 다시 쓰고, `ProxyRestart` 시험을 더한다.
- 동작을 일부러 망가뜨려 보는 확인은 3건: 다시 띄운 뒤의 헬스체크 실패가 앞 시도의 abort 때문에 잃음이 되지 않는 것, 판정 기한 전 대기, `Continue` 뒤 차례를 놓지 않는 것.

## 결정·메모
- 되돌린 배포를 새 상태 값 대신 `running` + `retry_at` + 만료된 차례로 나타낸다 — 1단위와 같은 방식이고 이전 서버가 그대로 확정할 수 있다 — 틀렸을 때 비용: 조건을 빠뜨린 조회가 이어갈 배포를 확인 중으로 돌린다.
- 실행 결과를 잃었어도 컨테이너가 떠 있으면 세지 않고 전환부터 한다 — spec 요구 2와 3이 이 경우에 겹쳐, 요구 3에 "컨테이너가 떠 있으면 2를 따른다"를 더한다(이 plan과 함께 승인받음) — 틀렸을 때 비용: 다시 시도 횟수를 한 번 덜 센다.
- 전환 명령이 `CallSucceeded`인데 대상이 다르고 프록시가 재시작하지 않았으면 확정된 실패로 둔다 — 다른 것이 그 뒤에 설치된 경우라 다시 띄우면 덮어쓴다 — 틀렸을 때 비용: 사용자가 다시 배포한다.
- 출시 순서는 서버, 에이전트다 — 새 서버는 이전 에이전트의 문구를 알아본다 — 틀렸을 때 비용: 에이전트를 출시하기 전에는 프록시 설정 충돌을 5번 다시 시도한다.
- abort를 비교할 배포 ID는 `SwitchGrant.DeploymentID`로 넘긴다 — `confirmSwitch`의 서명과 하는 일을 그대로 둔다 — 틀렸을 때 비용: 없음(시험이 잡는다).
- 되돌리기 전에 일시 중지·삭제됐거나 서버가 종료 중이면 차례를 놓고 확인 중으로 둔다 — 다음 서버가 다시 판단한다 — 틀렸을 때 비용: 결과가 `retryDelay`만큼 늦는다.
- 확인 중에 일시 중지했다가 확정되기 전에 재개하면 그 배포를 이어간다 — 이때 앱은 배포할 수 있는 상태다 — 틀렸을 때 비용: 사용자가 원하지 않으면 롤백한다.
- 진행 중으로 되돌리기 전에 새 배포와 같은 `checkProxy`로 서비스 중이던 버전의 프록시 등록을 복구한다 — 프록시가 대상을 잃으면 이어가는 동안 앱이 답하지 못한다 — 틀렸을 때 비용: 조회가 한 번 는다. 되돌린 뒤 다음 시도나 자리를 기다리는 동안 대상을 잃으면, 이어간 배포가 끝나거나 다시 중단될 때 복구된다.

### 확인한 결과
- 전체 단위·DB 시험(`-race`): 실패 0, 건너뜀 0.
- `make e2e RUN='Interrupted|Shutdown|SwitchWithoutResult|LateCommands|GrantExpires|ProxyRestart'`: `ok`. 바뀐 코드를 지나는 롤백·배포·프록시 점검 e2e도 통과했다.
- `make lint`: `0 issues.`
- 일부러 망가뜨린 3건은 각각 `TestRunnerFailsWhenRelaunchedContainerIsUnhealthy`, `TestRunnerSettlesDeadSwitchCall`, `TestRunnerGivesUpRelaunching`이 실패해 잡았다.
- 운영(2026-12-24, 서버와 에이전트 `6f88801`): 시험 앱의 컨테이너 실행 명령이 나간 직후 서버를 강제 종료했다. 약 16초 뒤 같은 배포가 전환부터 이어져 성공했고, 다시 시도로 세지 않았다. 그동안 1초마다 부른 앱은 99번 모두 200이었다. 서버가 한 대라 API는 약 10초 끊겼다.
- 이전 서버는 `6019c6b`의 조회문으로만 확인했다. 앱 VM 재부팅은 가짜 에이전트 시험으로만 확인했다.
