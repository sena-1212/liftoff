# cloud-deploy-4-recovery

## Context
상위 spec: `spec/cloud-deploy-4-recovery.md`(승인됨).

배포 도중 서버나 에이전트가 재시작돼도 이력이 실제 트래픽과 맞아야 한다. 이 규칙은 로컬 단계에서 만들었고(임대·세대·확인 중·확정), 에이전트가 빌드하는 방식에서만 서버 중단을 시험했다. 5단위에서 바뀐 외부 빌드(CodeBuild)에서는 서버 중단, 유예 초과, 늦은 빌드 성공을 시험한 적이 없고 운영에서도 확인하지 않았다.

코드를 읽어 보면 지금 구현이 요구를 만족한다. 빌드 위치와 상관없이 같은 확정 절차(`internal/remote/runner.go`의 `settle`)를 지나고, 세대가 오르면 옛 서버는 기록도 명령도 만들 수 없다. 그래서 새 기능을 만들지 않고 **빠진 시험을 더하고 운영에서 확인한다**. 제품 코드는 시험이나 운영 확인에서 결함이 나올 때만 고친다.

| 완료 기준 | 이미 있는 시험(에이전트 빌드) | 이번에 더할 것 |
|---|---|---|
| 1 빌드 중 서버 중단 | `TestInterruptedWorkIsSettledNotRerun` | 외부 빌드 시험(늦은 성공 포함), 운영 확인 |
| 2·3 전환 전·직후 재시작 | 같은 시험 | 운영 확인 |
| 4 앱 계속 응답 | 같은 시험, `TestServersDownAppKeepsServing` | 운영에서 연속 호출 |
| 5 정상 종료 | `TestShutdownFinishesOrHandsOver` | 외부 빌드 시험 |
| 6 서버 여러 대 | `TestInterruptedWorkIsSettledNotRerun`(서버 두 대) | 외부 빌드 시험 |

## 바뀌는 파일
- `internal/remote/external_build_recovery_db_test.go` — 새 시험. 외부 빌드에서 서버 중단·정상 종료
- `internal/remote/runner_db_test.go` — `runnerFixture`에 서버 하나를 띄우고 멈추는 함수 하나(`startServer`)만 더한다. `startRunner`의 서명과 기존 호출부는 그대로 둔다
- `test/cloudverify/main.go`, `test/cloudverify/main_test.go`, `test/cloudverify/README.md` — 전환 직후 시점을 만들 `/slow?ms=`
- `docs/operations.md` — 서버·에이전트 재시작 때 배포 결과와 운영자가 할 일
- `plan/cloud-deploy-4-recovery.md` — 이 plan
- `units/cloud-deploy.md` — 끝나면 4단위를 `완료`로

## 작업 순서
- [x] 1. 외부 빌드 중 서버 중단 시험. 멈춘 줄 알았던 서버가 늦게 빌드 성공을 받는 가장 나쁜 경우를 본다.
  - 순서: 담당 서버만 띄워 빌드를 붙잡음 → 담당 서버에 종료 신호(`Grace`는 시험보다 길게) → 둘째 서버를 띄움 → SQL로 `turn_expires_at`을 과거로 바꿈 → 확정 → 다음 배포 성공 → 붙잡은 빌드를 성공으로 끝냄(`ignoreCancel`)
  - 첫 빌드가 시작되면 `hold`에서 그 앱을 빼 다음 배포의 빌드는 붙잡히지 않게 한다
  - 확인 중(`observeFails`로 붙잡음): 다음 push는 `queued`, 컨테이너 삭제 명령 없음, 서비스 중 버전 그대로
  - 확정 뒤: 실패·단계 `build`, 다음 배포는 그 뒤에 시작해 성공. 늦은 성공 뒤에도 중단된 배포의 기록과 서비스 중 버전이 그대로이고, 그 배포의 `start`·`switch` 명령이 없음
  - 파일: `internal/remote/external_build_recovery_db_test.go`, `internal/remote/runner_db_test.go`
  - 확인: `make test RUN=TestRunnerExternalBuildSurvivesServerLoss PKG=./internal/remote/`
- [x] 2. 외부 빌드 중 정상 종료 시험. 확인 중인 동안의 단언은 1번에서만 하고 여기서는 결과만 본다.
  - 유예 안에 끝남(서버 하나): 성공으로 기록하고 종료, 종료 중 받은 push는 `queued`
  - 유예를 넘김: 빌더에 취소가 가고 `verifying`으로 종료, 새 서버가 실패로 확정
  - 유예를 넘겼는데 빌더가 답하지 않음: 임대(3초)가 만료돼 다른 서버가 실패로 확정. 그 뒤 빌드가 성공해도 전환 없음. 이 경우 옛 서버의 종료는 보지 않는다
  - 파일: `internal/remote/external_build_recovery_db_test.go`
  - 확인: `make test RUN=TestRunnerShutdownDuringExternalBuild PKG=./internal/remote/`
- [x] 3. 검증 앱에 `/slow?ms=`를 더한다. `test/e2e/testdata/sampleapp/main.go`의 처리기를 옮기고 최대 60초로 자르기만 한다. `app.json` 필드는 더하지 않고 시험은 하나만 둔다. README에는 전환 전·직후 시점을 만드는 방법을 적는다.
  - 파일: `test/cloudverify/main.go`, `test/cloudverify/main_test.go`, `test/cloudverify/README.md`
  - 확인: `cd test/cloudverify && go test ./...`
- [x] 4. 운영 문서의 서버 종료 문단 뒤에 3~4문장만 더한다: 중단된 배포는 자동으로 다시 실행하지 않음, 빌드 중이었으면 실패로 남아 다시 배포해야 함, 늦게 끝난 빌드의 결과는 쓰지 않음. 이미 있는 유예·비용·이미지 정리 설명은 되풀이하지 않는다.
  - 파일: `docs/operations.md`
  - 확인: 1·2의 시험 결과와 내용 대조
- [x] 5. 전체 시험과 리뷰. `make test`, `make lint`, 복구와 관련된 e2e 시험 3개(`TestInterruptedWorkIsSettledNotRerun`, `TestShutdownFinishesOrHandsOver`, `TestServersDownAppKeepsServing`)를 돌리고 새 컨텍스트에서 리뷰받아 반영한다.
  - 파일: `internal/remote/external_build_recovery_db_test.go`, `internal/remote/runner_db_test.go`, `test/cloudverify/main.go`
  - 확인: `make test`, `make lint`, `make e2e RUN='^(TestInterruptedWorkIsSettledNotRerun|TestShutdownFinishesOrHandsOver|TestServersDownAppKeepsServing)$'`
- [x] 6. 운영 확인(아래 `## 테스트`의 운영 절차). 결과를 이 plan에 적고 4단위를 `완료`로 바꾼 뒤 PR을 올린다.
  - 파일: `plan/cloud-deploy-4-recovery.md`, `units/cloud-deploy.md`
  - 확인: 운영 절차 표의 모든 행, `check-spec`

## 테스트
**로컬**: `make dev-up` 뒤 위 명령. 이미 있는 `fakeBuilder`(`hold`, `ignoreCancel`), `fakeAgent`(`observeFails`로 확인 중 상태 붙잡기), `registryImage`, `runnerFixture.eventually`·`query`를 다시 쓴다. 새 시험은 `GOFLAGS=-count=10`을 붙여서도 돌려 흔들림이 없는지 본다. `make e2e`는 공용 프록시를 재시작하므로 한 번에 하나만 돌린다.

**운영 준비**
1. 사용자 확인을 받고 NAT → 앱 VM 순서로 켠다. 두 앱의 HTTPS 응답과 에이전트 연결을 확인한다. 앞 단위에서 남은 확인(NAT 자동 복구, `liftoff-builder-prune.timer` 실행 기록)도 이때 보지만 이 단위의 완료 조건은 아니다.
2. 사용자가 `app-a`에 새 검증 앱 코드(`health_delay_ms` 15000, 기본 헬스체크 대기 30초 안)를 push한다. 이후 배포는 최신 버전 배포 API로 만들어 push를 더 하지 않는다. 응답의 배포 ID로 버전을 구분한다.
3. 바깥에서 `app-a`와 `app-b`를 1초마다 호출해 시각·상태 코드·배포 ID를 남긴다.

**운영 절차**: 서버는 GCP VM에서 `docker kill liftoff-server`, 에이전트는 앱 VM에서 `docker kill liftoff-agent`로 멈춘다. 둘 다 systemd가 다시 켠다. 명령을 칠 세션은 미리 열어 둔다.

행마다 멈추기 직전의 배포 상태(`running`)와 응답한 배포 ID, 멈춘 시각, 확정 시각을 남긴다. 멈추기 전에 이미 확정됐으면 그 회차는 버리고 다시 한다.

| 시점 | 멈출 것 | 기대 |
|---|---|---|
| CodeBuild 빌드 중 | 서버 | 실패. 빌드가 나중에 성공해도 기존 버전 응답. 로그의 CodeBuild ID로 빌드가 끝난 것을 확인한 뒤 응답을 다시 본다 |
| 새 컨테이너가 헬스체크를 기다리는 중 | 서버, 에이전트 각각 | 실제 전환됐으면 성공, 아니면 실패 |
| 새 버전이 응답하지만 이력은 진행 중(헬스체크를 기다리는 동안, 옛 버전이 응답할 때 `/slow?ms=45000`을 걸어 드레인을 최대 30초로 늘림) | 서버, 에이전트 각각 | 성공, 새 버전 응답 |
| 배포가 없을 때 서버를 1분 동안 내림(`systemctl stop` 뒤 `start`) | 서버 | 앱 계속 응답, 다시 켠 뒤 새 배포 성공 |

모든 행에서 1초 호출이 전부 200이고, 확정된 뒤 이력의 서비스 중 배포 ID가 응답과 같아야 한다. 드레인을 늘리려고 건 `/slow` 요청은 이 판정에서 뺀다. 끝나면 앱 VM → NAT 순서로 끈다.

**운영 결과**(2026-12-16, 시각은 UTC). 제품 코드가 바뀌지 않아 5단위 때 올린 이미지로 확인했다.

| 시점 | 멈춘 것 | 배포 | 멈춘 시각 → 확정 시각 | 결과 |
|---|---|---|---|---|
| CodeBuild 빌드 중 | 서버 | 26 | 07:28:11 → 07:28:26 | 실패(`build`). 빌드는 07:28:33에 성공했지만 기존 25가 계속 응답 |
| 헬스체크 대기 중 | 서버 | 27 | 07:30:28 → 07:30:44 | 프록시가 전환을 마쳐 성공, 27 응답 |
| 헬스체크 대기 중 | 에이전트 | 28 | 07:32:27 → 07:32:37 | 프록시가 전환을 마쳐 성공, 28 응답 |
| 전환 직후, 이력은 `running` | 서버 | 29 | 07:34:11 → 07:34:27 | 성공, 29 응답 |
| 전환 직후, 이력은 `running` | 에이전트 | 30 | 07:36:43 → 07:36:51 | 성공, 30 응답 |
| 배포가 없을 때 1분 | 서버 | 31 | 07:37:27 ~ 07:38:27 내림 | 앱 계속 응답, 켠 뒤 새 배포 성공 |

- 07:24:01~07:40:12 동안 두 앱을 1초마다 712번씩 호출했고 모두 200이었다. 가장 느린 응답은 0.98초다. 확정 뒤마다 서비스 중 배포 ID가 응답과 같았다.
- 운영의 헬스체크 대기 행은 두 번 다 전환이 끝난 경우다. 전환되지 않아 실패로 확정하는 경우는 e2e `TestInterruptedWorkIsSettledNotRerun`이 본다.
- NAT와 앱 VM은 중지했다 켠 뒤 손대지 않아도 복구됐다. `liftoff-builder-prune.timer`는 켜져 있지만 서비스가 돈 기록은 아직 없다(이 단위의 완료 조건이 아니다).

## 결정·메모
- 제품 코드에 시험용 훅, 새 설정, 추가 오류 처리를 넣지 않는다. 시험은 기존 대역과 함수를 쓰고 범용 다중 서버 도구를 만들지 않는다. 두 시험이 함께 쓰는 확인은 작은 함수 하나까지만 둔다.
- 일어나지 않아야 하는 일은 기존 시험처럼 0.5~1초 한 번 기다린 뒤 조회한다. 걸린 시간은 단언하지 않는다(`test/e2e/shutdown_test.go`가 이미 본다).
- 중단된 빌드는 이어받지 않고 실패로 확정한다. `plan/cloud-deploy-5-build-service.md`가 미뤄 둔 결정이다. 빌드 ID를 DB에 저장하지 않고 스키마도 바꾸지 않는다. 서버 갱신 때문에 긴 빌드를 자주 다시 하게 되면 그때 다시 정한다.
- 서버가 강제 종료되면 남은 CodeBuild 빌드를 찾아 멈추지 않는다. 제한 시간 안에 끝나고 결과를 쓰지 않는다.
- 외부 빌드 시험은 실제 DB와 Runner에 빌더만 대역으로 쓴다. 서버 프로세스를 실제로 죽이는 시험은 e2e가 에이전트 빌드로 이미 하고, 확정 절차는 두 방식이 같다.
- 제품 코드를 고치지 않으면 서버·에이전트 이미지를 새로 올릴 필요가 없어 PR 전에 운영 확인을 한다. 고치게 되면 이 plan의 파일 목록을 고치고 로컬 시험으로 확인한다. 이미지 게시는 6단위 범위이므로, 고친 이미지를 이번에 올려 운영에서 확인할지는 그때 사용자에게 묻는다.
- CodeBuild 시작 응답을 잃으면 서버가 종료 유예 뒤에도 최대 약 5분 응답을 확인하느라 남을 수 있고, 운영에서는 180초에 강제 종료된다. 유예가 끝나면 임대 갱신이 멈춰 다른 서버나 다시 켜진 서버가 실패로 확정하므로 결과는 같다. 그래서 종료 경로는 고치지 않고 2번 시험으로 이 성질을 지킨다.
- 전체 `make e2e` 대신 복구와 관련된 시험 3개만 돌린다(사용자 결정). 제품 코드가 바뀌지 않았다.
- `liftoff` PR 하나다. `liftoff-infra`는 바뀌지 않는다.
- 구현은 별도 세션에 맡기고 리뷰는 다른 모델의 새 세션이 한다. 클라우드 VM 켜기, 운영 서버·에이전트 멈추기는 시작 전에 사용자 확인을 받는다.
