상위: `spec/resume-deploy-1-build.md`

# resume-deploy-1-build

## Context
빌드 중에 서버나 에이전트가 재시작하면 지금은 배포가 실패하고 사용자가 다시 눌러야 한다. 서버가 DB에 남은 기록으로 그 빌드를 이어서 기다리거나 새로 빌드하게 한다. PR 하나이고, 에이전트·화면·infra는 고치지 않는다.

## 바뀌는 파일
각 패키지의 `*_test.go`를 함께 고친다.
- `internal/store`: `migrations/0027_resume_build.sql`(새 파일), 공용 SQL 조건, `sourcebuilds.go`
- `internal/queue`: `resume.go`(새 파일), `turn.go`, `queue.go`, `offline.go`, `buildlimit.go`
- `internal/deploy/deploy.go`, `internal/awsbuild/builder.go`, `internal/buildscript/start_logs.sh`
- `internal/remote`: `resume.go`(새 파일), `runner.go`, `offline.go`, `remote.go`, `queue.go`
- `test/e2e`(중단·종료 시험), `docs/design.md`, `docs/operations.md`, `plan/resume-deploy-1-build.md`

## 작업 순서
- [x] 1. **DB와 "이어받을 배포" 조건**
  - `0027`: `deployments`에 NULL을 허용하는 열 `build_generation`(지금 빌드 시도의 세대), `retries`(중단 때문에 새로 빌드한 횟수), `retry_at`(다음 시도 시각, 값이 있으면 새 빌드를 기다리는 중)을 더한다.
  - **이어받을 배포** = `running` + 빌드하는 종류(`sqlNeedsBuild`) + `completed_stage IS NULL` + 앱의 `turn_holder`가 있고 `turn_expires_at`이 지남. 강제 종료는 저절로 이 모습이 되고, 넘길 때는 `turn_expires_at`만 과거로 당긴다. `turn_holder`는 비우지 않는다(이전 서버가 영영 잡지 못한다).
  - 이전 서버가 `verifying`으로 둔 빌드 전 배포도 이어받아 `running`으로 되돌린다. 일시 중지·삭제한 앱이면 지금처럼 확정한다.
  - 조건은 `internal/store`에 SQL 상수 하나로 둔다. `sqlUnsettled`, `InterruptedBuilds`, `CanceledBuilds`, `releaseInterrupted`, `TakeOverExpired`는 이 배포를 건드리지 않는다.
- [x] 2. **빌드 시도 구분**
  - 자격 증명, 로그 토큰, 로그, 늦게 온 빌드 ID와 결과는 `generation` 대신 아래 값으로 가린다. 조건은 `retry_at IS NULL AND coalesce(build_generation, generation) = 그 시도의 세대`다.

    | 때 | `generation` | `build_generation` | `retry_at` |
    |---|---|---|---|
    | 첫 빌드, 새 빌드 시작 | 이 차례의 세대 | 이 차례의 세대 | 비움 |
    | 이어서 기다림 | 올림 | 올리기 전에 `coalesce(build_generation, generation)`으로 고정 | 그대로(비어 있음) |
    | 잃은 빌드를 버림(`RetryBuild`) | 그대로 | 그대로 | 다음 시각 |

  - 이어받은 tracker는 `job.Generation`이 아니라 `Turn.Resume`의 `build_generation`으로 비교한다. 그러지 않으면 이어받은 빌드를 스스로 중지한다.
  - 시도가 바뀐 뒤 온 `RecordBuild`는 `ErrLost`를 돌려주고, 빌더는 그 ID의 빌드를 중지한다.
  - `FinishCommand`는 명령의 세대가 이 시도와 같을 때만 `completeBuild`를 부르고, `Poll`의 `free_builds` 계산도 이 시도의 명령만 본다.
- [x] 3. **이어받기(`ClaimTurn`의 새 목적 `PurposeResume`)**
  - 배포 자리가 있으면 기존 조회보다 먼저, 먼저 시작한 순서로 하나 잡는다. **지금 진행할 수 있는 것만** 후보다: 에이전트가 연결돼 있고, `retry_at`이 있으면 그 시각이 지났고 사용자의 동시 빌드 자리(에이전트 빌드면 `free_builds`도)가 있다. 잠근 뒤 자리가 없으면 기존 조회로 넘어간다.
  - `StartChecked`는 다른 앱에 지금 진행할 수 있는 이어받을 배포가 있으면 새 배포를 시작하지 않는다. 점검 차례가 얻은 자리가 이어받을 배포를 앞지르지 않게 하려는 것이다.
  - `sqlAhead`에도 같은 SQL로 자리를 기다리는 이어받을 배포를 더한다. 끊긴 머신의 앱이 다른 앱을 막지 않는다.
  - 같은 트랜잭션에서 할 일을 정해 `Turn.Resume`에 담는다.

    | DB에 남은 것 | 할 일 |
    |---|---|
    | `retry_at` | `users` 행을 잠가 자리를 얻고 시간 기록을 새로 한 뒤 새로 빌드 |
    | 외부 빌드 ID | 그 ID로 이어서 기다림 |
    | 에이전트 명령이 끝났거나 같은 에이전트가 하는 중 | 그 결과를 쓰거나 이어서 기다림 |
    | 그 밖 | 잃은 빌드로 처리 |

  - 에이전트가 하는 중인지는 `readCommand`의 유실 조건과 같은 SQL로 본다. 다르면 넘김과 이어받기가 되풀이된다.
  - Runner는 `CommandsOpen`, 프록시 점검, `Gate`, 빌드 시간 확인을 거치지 않고 바로 `run`으로 간다. `claim`과 `handle`은 배포 자리로 센다.
- [x] 4. **빌더 경계(`internal/deploy`, `internal/awsbuild`)**
  - `ExternalBuilder.ResumeBuild(ctx, id, req, tracker)`와 `ErrBuildLost`(결과가 없고 오지도 않음)를 더한다. 이어받는 흐름은 이 인터페이스만 부른다.
  - tracker가 있으면 ctx가 끝나도 빌드를 중지하지 않는다. 사용자가 취소한 빌드는 지금 있는 `cleanInterrupted`와 `CanceledBuilds`가 멈춘다. tracker가 없으면 지금처럼 중지한다.
  - CodeBuild: 시작과 기다리기를 나눠 `ResumeBuild`가 함께 쓴다. 이미지 태그는 빌드의 `LIFTOFF_IMAGE`에서 읽는다.
    - `STOPPED`는 build 단계의 결과가 있으면 그것을 쓰고, 없으면 취소 여부와 상관없이 `ErrBuildLost`다. 취소된 배포는 `RetryBuild`가 `ErrLost`로 거른다.
    - `BuildsNotFound` 응답이 10분 이어지면 `ErrBuildLost`다. 조회 자체가 10분 실패하면 Liftoff 쪽 문제로 실패시키고(R-04), 도는 빌드는 `cleanInterrupted`가 멈춘다.
    - 대기열 만료는 지금처럼 같은 시도로 다시 시작한다.
  - 에이전트(`remote.Executor`): 무효, `OutcomeUnknown`, `not started: `로 시작하는 실패, 이미지 없는 성공은 `ErrBuildLost`다.
  - 두 빌더 모두 코드 없이 `could not get the repository credential from the server`로 실패하면 `ErrBuildLost`다. 이 문구와 `not started: `는 상수로 두고 `build.sh`, `internal/agent/agent.go`와 같은지 시험한다.
- [x] 5. **빌드가 끝나지 않고 돌아왔을 때(`Runner.run`)**
  - 빌드 결과를 기록하기 전에는 어떤 경로로 끝나도 `ReleaseTurn`과 `MarkVerifying`을 부르지 않는다.
  - **넘김**(종료 신호, 임대 상실, 에이전트 연결 끊김): `HandOffBuild`가 차례만 만료시킨다. `retries`와 빌드 시간은 적지 않는다.
  - **잃음**(`ErrBuildLost`): `RetryBuild`가 빌드 ID와 예약을 지우고, `build_finished_at`을 채워 자리를 놓고, `retries`를 올려 `retry_at`을 정한 뒤 차례를 만료시킨다. 간격은 `retryRestore`(`internal/queue/offline.go`)와 같은 식이고 첫 번째만 0초다. 5번을 넘으면 Liftoff 쪽 문제로 실패시킨다.
  - **그 밖의 오류**(결과를 적다가 난 DB 오류 등): Error 로그를 남기고 임대 만료에 맡겨 다시 이어받는다. 빌드의 마감(`external_build_until`, 없으면 `build_started_at`+1시간)이 지난 뒤에도 나면 잃은 빌드로 처리한다.
  - 종료 신호는 빌드를 기다리는 ctx만 끝낸다. `StartBuild` 요청 중이면 이미 있는 `WithoutCancel`로 ID를 기록한 뒤 넘긴다.
- [x] 6. **빌드 시간**
  - `CompleteBuild`는 배포가 `running`이면 빌드 ID를 남기고, `StageCompleted`·`Finish`가 결과와 함께 지운다. 그 사이에 죽어도 같은 결과를 다시 읽고 시간은 한 번만 센다.
  - 넘겨받을 때 `waived`를 적지 않는다. 이전 서버가 적은 `waived`는 그 빌드에 그대로 둔다.
  - 자리를 놓을 때도 `build_started_at`은 비우지 않는다. 비우면 화면이 빌드를 "건너뜀"으로 보인다.
- [x] 7. **로그 토큰**: `get_log_token`이 서버를 기다리는 시간을 30초에서 자격 증명과 같은 120초로 늘리고, 그때까지 8초 간격으로 다시 묻는다.
- [x] 8. **문서**(요구 8)
  - `docs/design.md`: 전용 도구를 쓰지 않는 결정, 빌드 시간·동시 빌드 규칙, "중단된 CodeBuild 빌드" 미결 항목 삭제.
  - `docs/operations.md`: 종료·중단 설명, 빌드 ID 없는 예약, 로그 토큰 대기 시간, 업그레이드 순서("이 버전으로 바꾸는 동안 이전 서버와 함께 켜 두면 이전 서버가 넘겨받은 배포를 지금처럼 실패로 정리한다").
  - `internal/queue/resume.go` 맨 위에 DB 기록으로 이어가는 까닭을 1~2줄 주석으로 적는다.

## 테스트
- 실행할 명령은 spec의 `## 검증 방법`을 따르고, `start_logs.sh`는 `internal/awsbuild`의 스크립트 시험으로 본다.
- spec이 이름을 든 시험 말고도 `TestBuildMinutesAtActualFinish`(takeover), `TestInterruptedBuildHoldsSlotUntilFinished`, `TestExternalLogFollowsGeneration`이 중단된 빌드의 면제나 거절을 기대하므로 spec 4·7·13의 기준으로 다시 쓴다.
- `internal/remote`에 시험용 `ExternalBuilder`를 만든다. ID로 이어 기다리기, 중지, 유실, 늦은 ID를 흉내 낸다. `removalBuilder`에는 `ResumeBuild`를 더한다.
- 기준 12: 자리를 놓고 기다리는 D1과 그 자리로 빌드하던 D2가 함께 중단되면, D2가 먼저 이어지고 다른 앱도 멈추지 않는다.
- 기준 14: 새 서버가 남긴 네 상태를 `0a4520e`의 `TakeOverExpired`, `bumpGeneration`, `releaseInterrupted`, `InterruptedBuilds`, `ClaimTurn`, `FinishVerifying` 조회문으로 정리하고 다음 배포가 시작되는지 본다.
- e2e: 빌드 중 서버 강제 종료, 에이전트 재시작, 연결 끊김은 "이어받아 성공"으로 다시 쓰고, 나머지 중단 지점은 그대로 둔다.

## 결정·메모
- 새 상태 값 대신 만료된 차례로 나타낸다 — 이전 서버로 되돌려도 그 서버가 정리할 수 있다 — 틀렸을 때 비용: 조건을 빠뜨린 조회가 이어받을 배포를 실패로 정리한다.
- 그 밖의 오류는 빌드 마감까지만 다시 이어받는다 — 이어받기는 다시 시도로 세지 않아 그대로 두면 끝없이 되풀이될 수 있다 — 틀렸을 때 비용: 마감 뒤에 오류가 나면 끝난 빌드를 한 번 더 한다.
- 로그 토큰을 120초까지 기다린다 — 서버가 재시작하는 동안 시작한 빌드의 로그를 살린다 — 틀렸을 때 비용: 로그 API만 고장 나면 빌드 시작이 최대 90초 더 늦다(빌드 시간에는 들지 않는다). 서버가 120초 넘게 없다가 자격 증명을 묻는 약 30초 안에 돌아온 빌드는 배포되지만 로그가 없다.
- CodeBuild 시작 응답이 불확실하면 최대 4분 55초까지 다시 묻는다. 그사이 강제 종료되면 ID가 없어 새로 빌드한다 — 틀렸을 때 비용: 앞 빌드가 따로 돈다. 주인 있는 앱의 앞 빌드는 자격 증명을 받지 못해 끝나고, 토큰 API 앱의 앞 빌드는 끝까지 돌지만 결과는 쓰지 않는다.
- 결과나 예약을 적다가 난 DB 오류는 빌드 실패로 확정하지 않는다 — 기다리면 풀리는 오류로 사용자의 배포를 실패시키지 않는다 — 틀렸을 때 비용: 임대가 만료될 때까지(15초) 늦게 이어받는다.
- 이어받는 빌드에서 이미지 이름을 읽지 못하거나, CodeBuild를 끈 서버가 CodeBuild 빌드를 이어받으면 잃은 빌드로 본다 — 결과를 알 방법이 없다 — 틀렸을 때 비용: 빌드를 한 번 더 한다.
- 에이전트의 침묵 한도를 연결 끊김 판정(5초)보다 짧게 설정하면 짧은 쪽으로 연결을 판정한다 — e2e에서 방금 끊긴 에이전트의 빌드를 잃은 것으로 보고 다시 빌드했다 — 틀렸을 때 비용: 이어받기가 폴링 한 번만큼 늦다.
- 상태 조회가 10분 실패해도 기다리던 서버가 빌드를 직접 중지하지 않는다 — 오래 멈췄다 깨어난 서버가 다른 서버가 이어받은 빌드를 중지할 수 있다 — 틀렸을 때 비용: 실패로 끝난 배포의 빌드가 조회가 돌아오거나 제한 시간이 될 때까지 더 돈다. 그 시간은 사용자에게 세지 않는다.

### 확인한 결과
- 이전 버전(`0a4520e`)의 `internal/queue`와 `internal/api` 시험을 `0027`을 더한 DB에서 돌림: 모두 `ok`(기준 14의 "그대로 동작").
- `internal/queue`, `store`, `api`, `agent`와 나머지 패키지: `ok`. `internal/remote` 69개, `internal/awsbuild` 61개: `PASS`(나눠서 `-race`로 실행).
- `make e2e RUN='Interrupted|Shutdown|SwitchWithoutResult'`에 해당하는 시험: `ok`. 빌드 중 서버 강제 종료, 연결 끊김은 빌드 1번, 에이전트 강제 종료와 종료 신호는 2번으로 성공하고 그동안 앞 버전이 계속 응답했다.
- `make lint`: `0 issues.`
- 운영의 지난 CodeBuild 빌드를 `batch-get-builds`로 조회해 `LIFTOFF_IMAGE`가 응답에 있는 것을 확인했다. 운영 중인 에이전트(`2e48429`)도 4의 두 문구를 쓴다.
- 운영 확인(2026-12-24, 서버 `6019c6b`): 시험 앱의 빌드 중에 서버를 재시작했다. 약 3초 뒤 이어받아 같은 CodeBuild 빌드 1개로 57초 만에 성공했고, 앱은 계속 200으로 답했다. 빌드 로그는 빠지지 않았고 빌드 시간은 한 번만 세었다. 강제 종료와 에이전트 재시작은 운영에서 해 보지 않았다(로컬 e2e만).
