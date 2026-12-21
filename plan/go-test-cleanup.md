# go-test-cleanup

## 바뀌는 파일
- `internal/queue/queue.go`, `internal/queue/queue_test.go`, `internal/queue/turn_test.go`, `internal/queue/restart_test.go`, `internal/queue/requests_test.go`, `internal/queue/timeouts_test.go`, `internal/queue/limits_test.go`
- `internal/remote/timeouts_test.go`, `internal/remote/` 아래 `*_test.go`(잠금 헬퍼)
- `internal/api/api_test.go`, `internal/api/apps_internal_test.go`, `internal/api/requestlog_test.go`, `internal/api/timeouts_test.go`, `internal/api/auth_internal_test.go`
- `internal/store/timeouts_test.go`, `internal/store/export_test.go`, `internal/agent/` 아래 `*_test.go`(실행 틀 헬퍼), `internal/deploy/deploy_test.go`, `internal/dockerrt/` 아래 `*_test.go`
- `cmd/liftoff-server/main_test.go`
- `test/e2e/history_test.go`(삭제), `test/e2e/rollback_test.go`, `test/e2e/cluster_test.go`, `test/e2e/proxycheck_test.go`, `test/e2e/proxyfacts_test.go`
- `plan/go-test-cleanup.md`

## 작업 순서
- [x] 1. **빠진 시험 보강.** 앱별 동시성 시험(`TestClaimConcurrently` 등)을 실제 운영 경로인 `ClaimTurn`+`StartNext`로 바꾸고, 시험에서만 쓰는 `ClaimNext`를 지운다. 파일: `internal/queue/queue.go`, `internal/queue/queue_test.go`. 확인: `make test PKG=./internal/queue/`를 `-race`로 돌리고, 차례 잡기의 잠금을 일부러 빼면 실패하는지 본다.
- [x] 2. **잘못된 단언과 타임아웃 중복.** queue·remote·e2e 세 층에 겹친 "시작 때 고정한 타임아웃" 시험을 한 층만 남긴다. 항상 참인 단언은 동작이 깨지면 실패하는 단언으로 바꾼다. 파일: `internal/queue/timeouts_test.go`, `internal/remote/timeouts_test.go`. 확인: 같은 명령에 더해, 타임아웃 고정을 일부러 깨면 남긴 시험이 실패하는지 본다.
- [x] 2-1. **빌드 자리 예약 실패 시험.** `StartNext`의 빌드 자리 예약이 0행이면(준비 확인 뒤 다른 서버가 마지막 자리를 먼저 가져간 경우) 배포를 시작하지 않는다는 것을, 경쟁 운에 기대던 `TestStartNextReservesOneBuildSlotConcurrently` 대신 매번 확인하는 `TestStartNextDoesNotStartWhenTheLastBuildSlotIsTakenFirst`로 본다. 파일: `internal/queue/limits_test.go`. 확인: `make test PKG=./internal/queue/`, `make lint`에 더해, 예약 0행을 무시하게 깨면 새 시험이 `-count=30`에서 30번 모두 실패하고 되돌리면 30번 모두 통과하는지 본다.
- [x] 3. **e2e 층 중복 정리.** 아래 층이 같은 분기를 이미 확인하는 e2e를 지우거나 합친다(`TestHistoryShowsEveryState`, `TestResumePicksCanceledAutoButNotRedeploy`, `TestAgentOfflineQueuesWithReason`, rollback·redeploy 거절 목록, proxycheck·proxyfacts 일부). 거절 목록은 api에 "오류 → HTTP 코드" 표 시험 하나로 옮긴다. 시험 주석에 적힌 spec "기준 N"은 남는 시험으로 옮겨 적는다. 파일: `test/e2e/` 다섯 파일, `internal/api/` 시험 하나. 확인: `go vet -tags e2e ./test/e2e/`, 바뀐 파일의 `make e2e RUN=...`.
- [x] 4. **부분집합·구현 세부 시험 정리.** 다른 시험과 완전히 겹치거나, 컴파일만으로 보장되거나, 표준 라이브러리를 다시 확인하는 시험을 지우거나 table 행으로 합친다(점검 목록의 api·store·queue limits·agent·deploy·cmd 항목). 파일: 위 `internal/api/`·`internal/store/`·`internal/queue/limits_test.go`·`internal/agent/switch_test.go`·`internal/deploy/deploy_test.go`·`cmd/` 시험. 확인: `make test`, `make lint`.
- [x] 5. **반복 준비 코드 헬퍼.** agent의 Run 실행 틀(헬퍼 둘을 하나로), remote의 잠금 반복, dockerrt 빌더 준비를 헬퍼로 묶는다. 시험의 뜻은 바꾸지 않는다. 파일: `internal/agent/grant_test.go`, `internal/remote/` 아래 `*_test.go`, `internal/dockerrt/` 아래 `*_test.go`. 확인: `make test`, `make lint`.
- [x] 6. **전체 확인과 리뷰.** `make test`, `make lint`, `make e2e` 전체(한 번에 하나), 시험 줄 수 비교. 다른 회사 모델로 로컬 리뷰를 받고 PR을 올린다. 확인: 위 명령의 결과.

## 테스트
| 완료 기준 | 확인 |
|---|---|
| 운영 경로의 앱별 동시성이 시험된다 | 1번의 `-race` 시험, 잠금을 뺐을 때 실패 |
| 남긴 시험이 동작이 깨지면 실패한다 | 2번 시험, 지운 시험이 맡던 분기를 깨뜨렸을 때 남은 시험의 실패 |
| 시험이 줄어도 기존 동작은 그대로다 | `make test`, `make lint`, `make e2e` 전체 |

## 결정·메모
- Fable 점검(2026-12-18) 기준으로 줄인다. 예상 감소는 시험 약 1,650줄(6~7%)이다.
- 줄이지 않는 것: 동시성·임대, 보안(인증·서명·비밀값), 데이터·트래픽 손실 관련 시험.
- `TestSlowWebhookBodyIsCutOff`는 지운다. 운영 설정 값은 `TestHTTPServerReadTimeouts`가 계속 확인한다.
- 이번 범위 밖: 오류 문구 전체 비교를 뜻 비교로 바꾸는 일, 5.2초 기다리는 agent 시험의 `synctest` 전환. 효과에 비해 바뀌는 곳이 많아 따로 한다.
- PR #40과 겹치는 파일이 있어, PR #40이 머지되면 이 브랜치를 main 위로 rebase한다.
- 구현은 16:00까지 Fable, 그 뒤 모델은 사용자가 정한다. 로컬 리뷰는 다른 회사 모델로 한다.
- 1번: `ClaimNext`를 쓰던 시험 헬퍼 `claim()`은 work 자리로 `ClaimTurn`→`StartNext`를 부르게 바꿨다(시험 76곳이 운영 경로를 지난다). `ClaimTurn`은 오래 기다린 기록 순이 아니라 점검 기한 순으로 앱을 고르므로 `TestClaimTurnPurposeAndOrder`의 준비 순서만 바꿨다. `Queue.Release`도 시험에서만 쓰이지만 제품 코드는 `ClaimNext`만 지우기로 해서 남겼다.
- 2번: remote의 `TestRunnerSendsAppTimeoutsToTheAgent`는 지우지 않고 줄였다. 작업의 값을 전환·삭제 명령에 싣는 배선을 깨뜨리면 단위 시험 가운데 이것만 실패한다(e2e는 CI에서 돌지 않는다). 값 고정(진행 중 수정)과 정하지 않은 앱의 0은 queue 시험에만 남겼다. queue의 `TestJobCarriesAppTimeouts`는 항상 참이던 단언을 "앱의 값을 바꾼 뒤에도 서비스 중인 배포의 대기는 시작 때 값"으로 바꾸고, `TestStartNextReadsTheTimeoutsWhenTheDeploymentStarts`와 겹치는 끝부분을 지웠다. e2e `apptimeouts_test.go`는 실제 컨테이너 종료 코드까지 보는 유일한 층이라 그대로 둔다.
- 3번: api에 `TestActionRejections`(거절 → HTTP 코드 표)와 `TestHistoryShowsServingFailureAndTimes`(기준 24의 응답 모양)를 더했다. e2e `TestRollbackRejections`는 실제 전환 중·롤백 중 거절만, `TestRedeployFailedDeployment`는 작업 중 거절만 남겼다. `TestProxyRepairWithAppDomain`은 재등록 절반(remote 단위 시험과 겹침)만 지우고 `TestDeployWithAppDomain`으로 남겼다. `LIFTOFF_APP_DOMAIN`이 실제 프록시 호스트까지 이어지는지 보는 시험은 이것뿐이다. `TestProxyRepairRunsBeforeQueuedWork`는 같은 준비에 서버 종료를 더한 `TestProxyRepairSurvivesServerKill`에 포함돼 지웠다.
- 4번에서 남긴 것: `TestListUsersPages`(기본 10명·total·가장 큰 page는 `TestListUsersAPI`가 보지 않는다), `TestExpiredSessions`와 `TestRunRejectsBadOperatorToken`(세션 만료·비밀값 검증이라 보안 시험으로 보고 줄이지 않았다), `TestWarnDockerCPUCapacity`(같은 분기를 보는 다른 시험이 없다), `TestPollSubtractsEachStartedBuildOnce`(빌드 자리 1개 시험은 0에서 잘려, 넘긴 빌드를 두 번 빼도 통과한다. 깨뜨려 확인했다).
- 4번: `TestOperatorAuthRejectsBeforeValidation`은 경로 14 × 헤더 9를 "첫 경로 × 헤더 9 + 나머지 경로 × 헤더 2"로 줄였다. 토큰 검사는 한 곳(`requireOperator`)이라 경로마다 검사를 거치는지와 헤더 모양을 따로 보면 된다. store의 `TestConnectionTimeoutsCancel`은 PostgreSQL이 제한 시간을 지키는지를 다시 보는 시험이라 지우고, 값이 연결에 걸리는 것은 `TestConnectionTimeoutDefaults`로 확인한다.
- `TestStartNextReservesOneBuildSlotConcurrently`는 예약 실패(0행)를 무시하는 변경을 30회 가운데 9회만 잡아서(실제 경쟁이 일어나야 한다) 2-1에서 `TestStartNextDoesNotStartWhenTheLastBuildSlotIsTakenFirst`로 바꿨다. 새 시험은 다른 트랜잭션이 `machines` 행을 잠근 채 마지막 자리를 빼고, `pg_blocking_pids`로 `StartNext`의 예약 UPDATE가 그 잠금을 기다리는 것을 확인한 뒤 커밋해 0행을 매번 만든다(제품 코드에 시험용 갈고리 없음). 예약 감소도 같은 시험이 보므로 옛 동시 시험은 따로 남기지 않았다.
- 5번: agent는 "에이전트를 돌려 결과 n건을 받고 멈추는" 틀을 `runUntil` 하나로 묶고 `runSwitchAgent`를 `runAgent`에 합쳤다(같은 틀을 직접 쓰던 시험 9곳도 바꿨다. `synctest` 시험은 틀이 달라 그대로다). remote는 `fakeAgent.set`으로 잠금 반복 21곳을, dockerrt는 `isolateGit`·`dockerfileRepo`·`stubCommands`로 빌더 준비를 묶었다. 단언은 바꾸지 않았다.
- 로컬 리뷰 반영: 위 파일 목록 안에서 다섯 가지 검증을 보강했다. queue는 두 자리 중 한 건을 시작한 직후 다음 폴링 전에 잔여량을 확인한다. remote는 두 배포의 종료 대기를 20초와 3초로 구분한다. api는 서로 다른 IP를 보낸 두 헤더 중 설정한 값을 기록하는지 확인한다.
- 재개 요청의 `deploy_latest=false` 전달은 `internal/api/api_test.go`에서 건너뛴 배포가 있는 앱의 응답·일시 정지 해제·이력으로 확인한다. 프록시 복구는 `TestProxyRepairSurvivesServerKill`에서 등록 완료 시각을 대기 배포의 빌드 명령 생성 시각과 비교한다.
