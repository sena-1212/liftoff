상위: `spec/reduce-db-polling-1-notify.md`

# reduce-db-polling-1-notify

## 결정·메모
- 찾는 동안 다른 트랜잭션이 행을 잠가 건너뛴 일은, 잡을 수 있는 일이 실제로 남아 있을 때만 0.5초 뒤 다시 찾는다 — 알림은 잠그기 전에 이미 받았을 수 있다 — 틀렸을 때 비용: 행이 오래 잠겨 있는 동안 0.5초마다 찾는다.
- 빈손으로 끝난 조회 사이의 0.1초를 알림과 예정 시각에 똑같이 둔다 — 예정 시각용 최소 간격을 따로 두지 않아도 쉬지 않고 돌지 않는다 — 틀렸을 때 비용: 없음(0.5초 한도 안이다).
- 예정 시각이 지났는지는 찾기를 시작한 때보다 0.1초 앞부터 본다 — 서버와 DB가 시간을 재는 사이의 오차로 막 지난 것을 놓치지 않는다 — 틀렸을 때 비용: 한 번 더 찾는다.
- 일시 중지·삭제와 외부 빌드 ID 기록이 정확히 동시에 커밋되면 멈출 빌드를 알리지 못한다 — 막으려면 빌드 기록마다 앱 행을 잠가야 한다 — 틀렸을 때 비용: 그 빌드를 최대 1분 늦게 멈춘다.
- 단계가 끝났다는 알림은 빌드 단계에서만, 다른 일이 없어도 보낸다 — 빌드 자리를 기다리는 배포가 있는지 보려면 조회가 더 든다 — 틀렸을 때 비용: 빌드마다 빈손 조회 한 번.
- 이어받을 배포와 새 차례를 한 트랜잭션에서 찾는다 — 빈손이면 잠근 것이 없고, 쉬는 서버의 트랜잭션이 1분에 4번 준다 — 틀렸을 때 비용: 없음(고른 배포를 이어갈 수 없으면 새로 시작한다).
- 쉬는 서버의 트랜잭션은 spec에 적은 `pg_stat_database`가 아니라 서버의 연결만 지나는 시험용 프록시에서 센다 — 통계에는 PostgreSQL의 자동 정리도 섞여, 다른 시험과 함께 돌리면 서버가 약 30번 하는 동안 86번으로 나왔다 — 틀렸을 때 비용: 없음(상한 40은 그대로다).
- 차례를 놓는 것과 그 알림을 한 묶음의 두 문장으로 보낸다 — 한 문장이면 앱의 잠금을 기다리는 동안 접수된 배포를 보지 못해, 다른 서버가 최대 15초 늦게 시작한다(리뷰에서 찾음) — 틀렸을 때 비용: 없음(왕복과 커밋 수는 그대로다).
- 서버당 DB 연결은 6개를 유지한다(사용자가 8개를 검토한 뒤 정함) — VM을 교체하는 동안 서버가 세 대가 되어 8개면 24개로 상한 22를 넘는다 — 틀렸을 때 비용: 연결을 기다리는 일이 보이면 `pool_max_conns`로 늘린다.

### 확인한 결과
- 기준 1·14: `TestIdleServerRarelyUsesDatabase`가 1분에 31번(바꾸기 전 약 714번), 요청이 몰릴 때 연결 6개. 혼자 돌린 때의 `pg_stat_database`로는 33번. 배포 16개는 `TestTwoServersFinishAllDeploymentsWithSmallPool`이 풀 5개로 통과.
- 기준 2~12, 15, 16: `make test`(패키지별로 나눠 실행, `-race`) 실패 0. 새 시험은 `internal/{store,queue,remote,appaccess}`와 `cmd/liftoff-server`의 `signals_test.go`·`notify_test.go`·`notify_db_test.go`·`access_test.go`에 있다.
- 기준 13(`dfaf9a2` 서버와 새 서버를 함께 띄워 손으로 확인): 웹훅과 에이전트의 요청을 받는 서버를 바꿔 가며 배포 8번이 모두 성공했다. 새 서버가 전환 중인 배포와 대기 배포를 남기고 정상 종료, 강제 종료했을 때 이전 버전만으로 둘 다 성공했다. 결과를 이전 버전이 받으면 알림이 없어 배포가 1~3초 길어진다. 출시하는 동안만이다.
- 기준 17: 배포 5번의 중앙값이 바꾸기 전 2.99초, 뒤 2.89초.
- 기준 18: `internal/agent`, `cmd/liftoff-agent`, `internal/protocol`, `internal/store/migrations`의 차이가 없다.
- `make e2e`(spec의 RUN): 시험 27개 통과. `make lint`: `0 issues.`
- `make e2e-faults`: `SEED=11` 고장 9번 1m34s, `SEED=22` 고장 9번 1m35s, `SEED=33` 고장 9번 1m49s. 모두 통과했다.
- 일부러 망가뜨린 3건: 예정 시각을 보지 않으면 `TestScheduledWorkStartsOnTime`과 `TestSleepingServerChecksOnSchedule`이, 종료 신호와 함께 LISTEN을 닫으면 `TestStoppingServerStillHearsResults`가, 다시 연결된 뒤 깨우지 않으면 `TestWorkDuringLostListenerIsFound`가 잡았다.
- 리뷰 뒤: `ReleaseTurn`의 알림을 없애면 `TestWaitingDeploymentStartsWhenUnblocked`의 "same app on a stopping server"가 잡았다.
- 앱 2천 개·배포 20만 건에서 다음 예정 시각 조회는 7~12ms로, 차례 찾기(12~17ms)보다 짧다. 색인을 더하지 않았다.
- 운영 확인(배포, 트랜잭션 수, 연결 수, LISTEN 연결 30분)은 출시 뒤에 한다.
