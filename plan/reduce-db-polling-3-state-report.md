상위: `spec/reduce-db-polling-3-state-report.md`

# reduce-db-polling-3-state-report

## 결정·메모
- 최근에 보고했는지는 읽을 때 계산하지 않고, 보고를 받을 때 그 끝나는 때(`machines.reports_until`)를 적는다 — 찾기의 조건과 예정 시각이 같은 값을 쓰고, 보고 간격이 다른 에이전트가 섞여도 서버가 간격을 몰라도 된다 — 틀렸을 때 비용: 점검 간격 설정을 바꾸면 다음 보고부터 반영된다.
- 읽기 시작한 뒤에 재시작을 허락했는지에 더해, 배포에 속하지 않는 명령을 허락받아 끝낸 때도 본다 — 허락한 뒤 Docker가 실제로 시작하기 전에 읽은 보고가 멈춤을 다시 적을 수 있다. 이전 서버가 만든 명령에도 듣는다 — 틀렸을 때 비용: 재시작·재등록 직후의 보고 하나를 그 앱에만 쓰지 않는다.
- 배포 중이거나 낡은 보고의 앱은 잠그지도 않는다 — 배포를 시작하려는 서버가 보고를 기다리지 않는다 — 틀렸을 때 비용: 없음.
- 차례를 넘겨받을 때도 점검할 앱으로 표시한다 — 배포를 끝내고 차례를 놓기 전에 죽은 서버의 남은 컨테이너를 지금과 같은 때에 정리한다 — 틀렸을 때 비용: 점검 한 번.
- 에이전트 인스턴스가 바뀐 것만으로는 보고가 끊긴 때를 다시 세지 않는다. 침묵 한도를 넘겼다가 돌아온 때만 센다 — 보고하다 죽어 되풀이 재시작하는 에이전트의 머신에서도 앱마다 하는 점검이 돌아와야 한다 — 틀렸을 때 비용: 에이전트를 다시 띄운 뒤 25초 안에 보고하지 못하면 점검이 한 번씩 더 돈다.
- 이미지 정리 주기(한 시간)는 예정 시각에 넣지 않고 예비 조회(15초)가 찾는다 — 앱마다 깨면 쉬는 서버의 트랜잭션이 는다 — 틀렸을 때 비용: 정리가 최대 15초 늦다.
- 건너뛴(skipped) 기록만 새로 생긴 앱의 이미지 정리는 다음 배포나 정리 주기에 한다 — 지울 이미지가 생기지 않는다 — 틀렸을 때 비용: 없음.
- 쉬는 서버의 찾기는 뒷정리(만료된 차례, 대기 사유)할 것이 있는지를 읽기 한 번으로 먼저 본다(요구 6) — 기준 1을 재니 1분에 100번으로 여유가 없었다. 뒷정리의 수정 문장을 한 트랜잭션으로 묶으면 사용자 요청과 교착할 수 있어 묶지 않았다 — 틀렸을 때 비용: 배포가 대기 중일 때 찾기마다 트랜잭션 하나가 는다.
- `apps.machine_id`에 색인을 넣지 않는다 — 앱 1만 개·머신 100대에서 앱 100개의 보고 하나가 5.4ms다 — 틀렸을 때 비용: 앱이 훨씬 늘면 보고마다 앱 전체를 훑는다. 그때 색인만 더하면 된다.
- 큐와 Runner가 점검 간격과 자동 재시작 설정을 따로 갖고, 서버를 만드는 곳에서 같은 값을 넣는다 — 보고는 API가 큐로 처리하고 고치는 것은 Runner가 한다 — 틀렸을 때 비용: 둘이 다르면 보고가 표시한 앱을 고치지 않고 점검만 되풀이한다.
- 대상 불일치인 앱에 남은 컨테이너가 있으면 30초마다 점검이 이어진다 — `SweepPlan`의 조건은 불일치를 보지 않는데 점검은 불일치인 동안 지우지 않는다(지금과 같다) — 틀렸을 때 비용: 사람이 불일치를 풀 때까지 그 앱만 이전처럼 점검한다.
- 마이그레이션을 표마다 나눈다(`0030` machines, `0031` apps) — 한 트랜잭션에서 둘을 바꾸면 출시 중에 이전 서버의 폴링·찾기와 교착한다(리뷰에서 재현, 40P01) — 틀렸을 때 비용: 없음.
- 보고 둘이 겹쳐 번호가 작은 쪽이 앱을 잠근 동안 큰 쪽이 오면, 큰 쪽은 그 앱을 건너뛰고 다음 보고가 맞춘다(요구 6) — 에이전트는 한 번에 하나만 보내 제한 시간을 넘긴 때만 겹친다 — 틀렸을 때 비용: 그 앱의 상태가 다음 보고(10초)까지 이전 보고의 것이다.
- 기존 시험의 기대값은 고치지 않았다. 시험 틀만 바꿨다: 가짜 에이전트 서버에 보고 받기(요구 1), 시험 서버의 큐에 점검 설정 넣기, 가짜 머신에 재시작과 앱별 `retire`(머신에 앱이 여럿인 시험을 쓰려고).
- 배포 결과를 몰라 확인을 기다리며 차례가 풀린 사이(`verifying`)에는 보고가 그 앱을 비교하지 않지만 `checked_at`은 보고 시각으로 보인다 — 요구 7의 조건을 그대로 따랐고, 에이전트가 돌아오면 서버가 곧 차례를 잡아 확인한다 — 틀렸을 때 비용: 그 사이 확인 시각이 실제보다 새롭게 보인다.

### 확인한 결과
- 기준 1: `TestTwoIdleServersWithReportingAgent` 1분에 83번(보고 6번, 서버 두 대의 합). 찾기를 합치기 전에는 100번이었다.
- 기준 2: `TestHundredAppsOfOneMachine`(앱 100개를 60번 보고해도 명령 0개, 앱 행 쓰기 0번), `TestReportWritesOnlyChanges`. 앱 1만 개·배포 5만 건에서 빈손 찾기의 조회 3개가 읽은 배포 기록은 0행, 각각 1~22ms(`TestIdleSearchDoesNotReadHistory`).
- 기준 3: 기본 설정의 e2e `TestStoppedAppsAreFoundByReports` 두 번에서 고치기 시작까지 멈춤 5.7·6.2초, 대상 유실 5.3·5.7초, 네트워크 분리 6.3·5.6초, 일시 중지한 앱 5.9·6.4초. 고친 결과와 남은 컨테이너는 `TestReportedDifferenceIsRepaired`, `TestRevivedPausedAppIsRemovedAgain`. 배포 뒤 정리는 1.3초(점검 간격 1초, `TestCleanupAfterDeploymentDoesNotWaitForReport`).
- 기준 4: 같은 e2e에서 불일치 기록 6.3·5.5초, 해소 5.2·4.9초(대상은 그대로), 삭제한 컨테이너의 상태 기록 5.5·5.9초(점검 명령 0개). 나머지 상태는 `TestReportComparesServingApp`.
- 기준 5: `TestUnrepairableAppIsCheckedOncePerInterval` 점검 간격 2초에서 2.09~2.16초마다.
- 기준 6: `TestUnreadableMachineIsNotReported`, `TestTooLargeReportWaitsForNextInterval`, `TestHTTPServerReport`, `TestAllTargetsFailsWhenUnreadable`, `TestListAppsFailsWhenUnreadable`. Docker 조회는 앱 1개와 100개 모두 3번(`TestListAppsCallsDoNotGrow`), 프록시는 실행 1번.
- 기준 7: `TestStaleReportChangesNothing`, `TestReportOfAnotherMachinesApp`, `TestStateReportReachesAnyServer`(두 서버에 HTTP로).
- 기준 8: `TestReportReadBeforeChangeIsStale`, `TestReportDuringDeployment`.
- 기준 9: `TestChecksEachAppOnlyWithoutReports`(25초), `TestReportWindow`, `TestPeriodicChecksReplaceMissingReports`(끊긴 것으로 보는 시간을 1초로 줄여 1.06초 뒤 점검).
- 기준 10: `TestReportFreshensCheckedAt`, `TestStateReportReachesAnyServer`(토큰 API). e2e에서 정상 앱은 30초 안.
- 기준 11: `TestReportsDoNotDeadlock`(겹치는 순서 10가지, 끝난 뒤의 차례·세대·기록까지), `TestReportSkipsLockedApp`.
- 기준 12(버전마다 빌드해 함께 띄움, 점검 간격 30초): 에이전트 `6f88801`·`0945ac7`+새 서버, 새 에이전트+서버 `cee944e`·`0945ac7`, 새 서버와 `cee944e`·`0945ac7`을 두 순서로 섞기, 새 서버를 `cee944e`·`0945ac7`로 되돌리기. 10가지 모두 배포가 되고, 멈춤·대상 유실·네트워크 분리·일시 중지한 앱의 되살아남을 11.3~24.8초 안에 고치기 시작했다.
- 기준 13(남긴 시험만): 한 머신의 앱 100개가 함께 멈추면 2.5초 안에 모두 다시 시작(`TestHundredAppsOfOneMachine`, 점검 간격 1초). 1만 앱 시험은 리뷰 뒤에 한다.
- 기준 14: 번갈아 5번씩, 배포 10개의 중앙값이 2단위 1.66초, 새 버전 1.67초(잰 값의 흔들림 0.2초 안).
- 요구 6: `TestHousekeepingDue`(만료된 차례나 끊긴 빌드만 있을 때 참, 정리한 뒤와 할 일이 없을 때 거짓).
- 기준 15: `TestMigrateStateReport`(`0030`·`0031` 모두 더하기만 함, 되돌리면 열이 전과 같음).
- 일부러 망가뜨려 본 3건을 시험이 모두 잡았다: 낡은 보고 가리기, 최근 보고가 끊긴 머신의 예비 점검, 못 읽었을 때 보내지 않기.
- spec의 `make e2e RUN=` 37개를 네 묶음으로 나눠 함께 돌려 통과(건너뜀 0), `make e2e-faults` SEED 31·32·33 통과.
- 배포 시간을 재는 중에 시험용 PostgreSQL 컨테이너의 포트에 60초 동안 연결하지 못해 한 번 실패했다(`run postgres: … wait until ready: external check: dial: context deadline exceeded`). 컨테이너 안의 PostgreSQL은 1초 만에 준비됐고 Liftoff 서버를 띄우기 전이었다. 2단위에서 본 것과 같고, Docker Desktop의 원인은 찾지 못했다.
- `make test` 통과, `make lint` 지적 0건. 바꾼 가짜 머신(`fakehost_db_test.go`)으로 이전 구현 `0945ac7`의 `internal/remote` 시험 105개도 모두 통과했다(건너뜀 0). 나머지 시험 틀 수정은 새 메서드·필드를 부르는 한 줄이라 이전 구현에서는 컴파일되지 않는다.
