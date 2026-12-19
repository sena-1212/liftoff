# redeploy-any-deployment

## 바뀌는 파일
- `internal/queue/requests.go`, `internal/store/deployments.go`, `internal/api/actions.go`
- `internal/queue/requests_test.go`, `internal/queue/queue_test.go`, `internal/api/api_test.go`
- `internal/appaccess/access_test.go`, `internal/remote/external_build_db_test.go`(다시 배포 반환값 변경에 따른 호출부)
- `test/e2e/rollback_test.go`, `test/e2e/cluster_test.go`, `test/e2e/userapps_test.go`
- `spec/local-deploy-rollback.md`, `docs/operations.md`, `plan/redeploy-any-deployment.md`

## 작업 순서
- [x] 1. **다시 배포 접수와 응답.** `RequestRedeploy`에서 앱 행을 잠근 뒤 그 앱의 원본을 찾고, 미완료·커밋 미정·미완료 롤백을 차례로 검사한다. `hasUnfinishedRollback`을 재사용한다. 같은 트랜잭션에서 `SkipQueuedBranchDeployments`로 이전 대기를 건너뛰고 원본 ID와 SHA로 새 다시 배포를 만든다. 공통 건너뜀 대상에 다시 배포를 넣는다.
  - `ErrNotRedeployable`을 원본 거절 사유별로 나누고 `ErrUnfinishedWork`를 지운다. `writeActionError`와 관련 주석을 고친다. `TestActionRejections`에서 접수 사례를 분리하고 롤백 대기 중 거절은 유지한다.
  - `TestRedeployRules`, `TestRedeployFailedLatestRequiresResolvedCommit`, `TestOnlyLastQueuedAutoDeploymentWaits`의 옛 기대를 바꾼다. 혼합 시험은 성공한 원본을 쓰고 다시 배포 거절은 `ErrRollbackUnfinished`만 허용한다.
  - 파일: `internal/queue/requests.go`, `internal/store/deployments.go`, `internal/api/actions.go`, `internal/queue/requests_test.go`, `internal/queue/queue_test.go`, `internal/api/api_test.go`
  - 확인: `make dev-up` 뒤 `make test PKG=./internal/queue/ RUN='Redeploy|OnlyLastQueuedAutoDeploymentWaits|MixedOperationsKeepInvariants'`, `make test PKG=./internal/api/ RUN='Redeploy|ActionRejections'`.
- [x] 2. **대기와 실행 순서.** 공개 요청으로 이력을 만들고 한 실행기가 작업을 끝내기 전에는 다른 실행기가 같은 앱의 다음 작업을 시작할 수 없는지 본다. 확인 중은 `MarkVerifying`과 `FinishVerifying`으로 제어한다. 새 queue·api 시험 이름에 Redeploy를 넣는다.
  - `TestMixedOperationsKeepInvariants`는 push·최신 배포·다시 배포·롤백·재개를 시작 신호로 함께 보낸다. 정해진 횟수만큼 반복하고 매회 실행을 풀기 전과 완료 후에 앱별 전체 이력을 읽는다. 시험 시계로 임대를 만료시켜 인계하고, 기존 중복 완료·세대 순서 검사도 유지한다.
  - 파일: `internal/queue/requests_test.go`
  - 확인: `make test PKG=./internal/queue/ RUN='Redeploy|ResumeAutoDeploy|MixedOperationsKeepInvariants'`.
- [x] 3. **사용자 앱.** `TestAccess`의 준비를 공유해 `TestBeforeBuildRedeploy`를 만든다. 승인 취소와 저장소 접근 상실은 자동 배포의 실패 이유와 비교한다. `TestUserApp`에서 브랜치가 앞선 경우에 이어 서비스 중인 SHA도 다시 배포해 새 기록이 서비스하는지 본다.
  - 파일: `internal/appaccess/access_test.go`, `test/e2e/userapps_test.go`
  - 확인: `make test PKG=./internal/appaccess/ RUN='BeforeBuild|^TestAccess$'`, `make e2e RUN='^TestUserApp$'`.
- [x] 4. **서비스 전환과 실패.** 성공·실패 원본 모두 선행 전환을 붙잡은 뒤 다시 배포를 요청한다. 후행 빌드에 걸어 둔 대기는 선행 전환을 풀고 실행 순서를 확인한 뒤 푼다. 서비스 중인 자동 배포의 성공 전환은 대기 사례와 분리한다.
  - 헬스체크 실패는 `TestPauseStaysAfterFailedRollback`처럼 `HealthHeld`로 첫 컨테이너에만 `ready-now`를 보내고, 같은 SHA를 다시 배포할 때 기본 제한 시간으로 복원한다.
  - 파일: `test/e2e/rollback_test.go`
  - 확인: `make e2e RUN='^TestRedeploySucceededDeployment$'`, `make e2e RUN='^TestRedeployFailedDeployment$'`.
- [x] 5. **서버 두 대.** 같은 DB를 쓰는 두 서버에 다시 배포와 다른 SHA의 push를 동시에 보낸다. 선행 빌드가 잡히면 한 신호로 두 요청을 시작한다. 두 응답과 이력을 확인한 뒤 빌드를 푼다.
  - 파일: `test/e2e/cluster_test.go`
  - 확인: `make e2e RUN='^TestTwoServersRedeployAndPushKeepOneQueued$'`.
- [x] 6. **문서와 회귀 확인.** 기존 요구 13과 완료 기준 14의 대상·거절 조건을 새 spec으로 연결한다. 운영 안내에 커밋 선택, 대기 교체, 롤백 중 거절, 멈춤 유지와 서버 교체 절차를 적는다.
  - 파일: `spec/local-deploy-rollback.md`, `docs/operations.md`, `plan/redeploy-any-deployment.md`
  - 확인: `spec/redeploy-any-deployment.md` 요구 1~7과 대조하고 `git diff --check`, `make test`, `make lint`를 차례로 실행한다.

## 테스트
| 완료 기준 | 확인 |
|---|---|
| 끝난 기록 접수 | 1번 queue·api의 Redeploy 시험. 자동·다시 배포 각 4종, 최신 커밋 성공·실패·취소, 롤백 성공·실패마다 202와 새 ID, 대기, 다시 배포 종류, 같은 SHA를 본다. SHA가 있는 최신 커밋 건너뜀도 받는다. |
| 원본 거절 | 1번 api. SHA 없는 최신 커밋의 건너뜀·빌드 전 실패·취소와 대기·진행·확인 중 원본은 409 `not_redeployable`. 커밋 미정과 미완료를 구분하고 실패만 가능하다는 안내와 `unfinished_work`는 없다. 타 앱·없는 기록은 404 `deployment_not_found`. 모든 거절 전후에 공개 이력과 원본 전체를 비교한다(타 앱 포함). |
| 선행 작업 | 1·2번. 자동·최신·다시 배포 진행·확인 중 202, 종료·확정 전에는 다음 실행 불가, 이후 시작. 롤백 대기·진행·확인 중 409 `rollback_unfinished`와 사유, 완료 뒤 202와 실행. 롤백 원본도 새 빌드 작업을 받는다. |
| 대기 하나 | 2번. 자동·최신→다시 배포, 다시 배포→다른 SHA push·최신·다시 배포에서 앞 건은 건너뜀, 뒤 건만 대기. GitHub App의 같은 SHA push는 새 기록 없이 대기를 유지한다. |
| 롤백·멈춤·재개 | 2번. 롤백은 대기 중 다시 배포를 건너뛰고 전환 명령 전 실행은 취소한다. 둘 다 재개 후보에서 빠진다. 멈춘 동안 push는 대기를 보존하고 다시 배포 후에도 멈춰 있다. 마지막 커밋으로 재개하면 보류된 마지막 자동 배포를 고르고, 새 자동 배포가 생길 때만 대기를 교체한다. |
| 동시 요청 | 2번은 앱마다 종류에 관계없이 대기는 최대 한 건이고 진행·확인도 합쳐 최대 한 건이다. 5번은 양쪽 202, 순서와 무관하게 한 건만 대기하고 다른 건은 건너뛴다. 선행 종료 후 대기 건만 실행돼 해당 SHA로 응답한다. |
| 사용자 앱 | 3번. 최신 SHA로 덮어쓰거나 건너뛰지 않고 선택한 SHA로 빌드·응답한다. 미승인·접근 상실은 빌드 전에 실패한다. |
| 실제 전환 | 4번. 서비스 중인 성공 자동 배포와 롤백 원본에서 새 기록이 서비스 중이 되고 `wantAnswer`로 SHA와 새 빌드 ID를 본다. 같은 SHA의 헬스체크 실패는 전환 단계 실패와 기존 서비스 ID·응답 유지로 본다. |
| 실패한 기록 재시도 | 4번. 실패한 다시 배포를 다시 요청해 성공하고 롤백 후 멈춤도 유지한다. 두 시험 모두 202와 대기 상태를 확인하고 후행 빌드가 잡힌 시점에 선행 기록이 끝났는지 본다. |

## 결정·메모
- 앱 행 잠금을 공유하는 push·최신 배포·재개는 새 대기를 만들 때만 이전 대기를 교체한다. 롤백은 이미 모든 대기를 건너뛴다. 빌드·배포 대상과 실행 흐름은 그대로 둔다.
- 시험은 공개 이력·작업·앱 응답으로 판정한다. SQL로 상태를 만들거나 시간 지연으로 순서를 맞추지 않는다. 무거운 검사는 하나씩 돌린다.
- DB 스키마 변경은 없다. 구버전은 대기 중인 다시 배포를 교체하지 못하므로 교체·복귀 때 구·신 서버가 동시에 접수하지 않게 한다. 복귀 전에 접수된 다시 배포를 끝낸다. 복귀해도 새 이력·건너뜀·서비스 전환은 남는다. 서비스 버전 복구는 별도 롤백이다.
- 구현 메모: 거절 사유는 `ErrSourceUnfinished`·`ErrCommitUnresolved`로 나누고 둘 다 `ErrNotRedeployable`을 감싸 `errors.Is`로 함께 걸린다. 응답 코드는 둘 다 `not_redeployable`이고 메시지만 다르다.
- 구현 메모: `TestRedeployRules`는 완료 기준별 시험(`TestRedeployAcceptsFinishedDeployments`, `TestRedeployRejectsSources`, `TestRedeployDuringRollback`, `TestRedeployWaitsForUnfinishedWork`, `TestRedeployKeepsOnlyLastQueued`, `TestRedeployQueuedAndSameCommitPush`, `TestRedeployAndRollback`, `TestRedeployWhilePausedAndResume`)으로 나눴고, api는 `TestRedeployResponses`를 더했다. 브랜치가 앞선 경우를 만들려고 `TestAccess`의 가짜 GitHub에 `advanced` 상황을 더했다.
- 리뷰 1라운드: 다시 배포 202의 `auto_deploy_paused`는 접수와 같은 앱 행 잠금 안에서 읽은 값이다(`RequestRedeploy`가 최신 배포처럼 ID와 함께 돌려준다). 시험 코드에서 큐를 감싸 다시 배포 접수 직전에 실제 재개를 먼저 끝내는 `TestRedeployReportsPauseSeenWhenAccepted`가 확인한다(잠금 대기로 순서를 맞추는 시험은 store·queue에만 둔다). 새 시험의 상태는 공개 이력으로 읽고, 실제 시간에 기대던 에이전트 연결은 차례 직전 폴링·고정 시계로 바꿨다.
