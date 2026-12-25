상위: `spec/reduce-db-polling-2-long-poll.md`

# reduce-db-polling-2-long-poll

## 결정·메모
- 폴링의 조회만 쉰 연결을 덜 확인한다(1초 대신 6초 넘게 쉰 것만) — 폴링 간격이 5초가 되면서 폴링마다 확인이 하나씩 붙었고, PostgreSQL은 이것도 트랜잭션으로 세어 1분에 36번으로 기준 1(30번)을 넘었다. 웹훅과 사용자 요청은 실패하면 다시 오지 않으므로 1초를 지킨다 — 틀렸을 때 비용: DB가 다시 시작한 직후의 폴링이 실패할 수 있다. 에이전트가 1초 뒤 다시 묻는다.
- 토큰 확인을 폴링 트랜잭션에 합치지 않는다 — 트랜잭션이 더 줄지만 인증하기 전에 요청 본문을 읽게 된다 — 틀렸을 때 비용: 폴링마다 트랜잭션 하나.
- 기다리는 반복은 큐가 아니라 API 핸들러에 둔다 — 취소 조회가 실패해도 이미 넘긴 명령은 돌려줘야 하고, 종료 신호도 API가 안다 — 틀렸을 때 비용: 없음.
- 취소를 읽지 못한 폴링은 붙잡지 않고 바로 답한다 — 붙잡으면 취소가 최대 5초 늦다 — 틀렸을 때 비용: 없음.
- 알림 연결이 끊기면 붙잡은 요청만 채널로 깨운다 — 할 일 찾기까지 깨우면 다시 연결된 뒤 깨우는 것을 보는 시험이 약해진다 — 틀렸을 때 비용: 없음.
- 깨어났는데 넘길 명령이 없으면 자리를 다시 적지 않는다(요구 3) — 틀렸을 때 비용: 배포가 에이전트의 빌드 자리를 예약한 뒤 빌드 명령을 넘기기 전에 끝나면, 그 자리를 기다리던 배포가 다음 폴링까지 최대 5초 늦다. 빌드를 밖에서 하는 운영에는 해당하지 않는다.
- 자리가 나면 답을 받은 뒤 쉬는 0.5초도 끊는다. 실패 뒤의 1초는 끊지 않는다 — 기준 4를 지키면서, 답하지 못하는 서버에 몰리지 않게 한다 — 틀렸을 때 비용: 없음.
- 자리가 나서 끊은 요청을 서버는 실패로 기록하지 않는다 — 정상 동작이라 오류 로그가 쌓이면 진짜 오류가 묻힌다 — 틀렸을 때 비용: 없음.
- 기존 에이전트 시험 두 개(`TestDeniedBuildReleasesSlots…`, `TestAgentDeduplicates…`)는 답을 보내기 전에 앞서 온 폴링을 비우게 했다 — 요구 4로 자리가 날 때 폴링이 하나 더 와서 답과 폴링의 짝이 밀렸다. 기대값은 그대로다. 원래 시험은 새 구현에서 100번 중 100번 깨지고, 고친 시험은 이전 구현과 새 구현에서 모두 100번 통과한다 — 틀렸을 때 비용: 없음.

### 확인한 결과
- 기준 1: `TestIdleServerRarelyUsesDatabase` 1분에 33번, 쉬는 에이전트를 붙이면 51번(에이전트 몫 18번). 서버가 두 대면 폴링이 나뉘어 확인이 더 붙을 수 있고, 그 값은 3단위에서 잰다.
- 기준 2·3(5번 반복, `-race`): 명령을 만든 뒤 답까지 같은 서버 최대 0.036초, 다른 서버 0.018초, 도착하는 순간에 만든 명령 0.022초, 취소 0.024초(`TestHeldPollReceivesNewCommand`, `TestCommandCreatedWhilePollArrives`, `TestHeldPollReceivesCancel`).
- 기준 4: `TestFreedSlotAsksAgain`(가짜 시간으로 바로), 자리를 기다리던 배포의 빌드는 최대 0.098초 뒤 시작(`TestDeploymentWaitingForAgentSlotStartsWhenFreed`).
- 기준 5: 답을 잃은 명령을 약 2.0초 뒤 다시 넘긴다(`TestHeldPollRedeliversLostCommand`).
- 기준 6~8: `TestOldPollTakesNothing`, `TestStalledPollAfterHeldPollKeepsAgent`(16.0초 동안 보고가 없어도 끊김으로 보지 않음), `TestDeploymentSurvivesAgentRestartWhilePollIsHeld`(빌드·실행·전환·조회) 통과.
- 기준 9: 종료 신호 뒤 붙잡던 요청에 0.002초 안에 답했다(`TestStoppingServerAnswersHeldPolls` 10번).
- 기준 10: 끊긴 것을 아는 동안 약 0.5초, 모르는 동안 약 5.0초에 받는다(`TestAgentReceivesCommandsWithoutSignals`).
- 기준 11: 100대의 마지막 명령까지 최대 0.217초, 다른 요청 최대 0.032초, DB 연결 6개(`TestServerDeliversToHundredHeldPolls` 10번).
- 기준 12: `TestPollPace`, `TestPollRateWhileCanceledBuildStops` 통과.
- 기준 13(버전마다 빌드해 함께 띄움): 에이전트 `6f88801`+새 서버, 새 에이전트+서버 `cee944e`에서 `TestDeployDirectPushAndMerge` 통과. 서버 `cee944e`와 새 서버를 섞고 새 에이전트와 이전 에이전트로 각각 `TestTwoServersShareAgentRequests` 통과. 배포 중에 두 서버를 한 대씩 `cee944e`→새 버전, 새 버전→`cee944e`로 바꾸는 `TestRollingRestartKeepsServing` 통과(새 에이전트).
- 기준 14: 번갈아 5번씩, 배포 10개의 중앙값이 1단위 2.89초, 새 버전 2.04초.
- 기준 15: `internal/store/migrations`에 바뀐 것이 없다. `docs/design.md`의 "할 일을 찾는 방법"과 `docs/operations.md`의 "명령 침묵 한도"를 고쳤다.
- `make e2e`(spec의 RUN): 시험 27개 통과, 건너뜀 0. `make e2e-faults`: `SEED=101` 고장 9번, `SEED=202` 9번, `SEED=303` 11번 모두 통과.
- `make test` 실패 0, `make lint` `0 issues.`, `bash scripts/check.sh` 통과.
- 일부러 망가뜨린 3건: 알림으로 깨우지 않으면 `TestHeldPollReceivesNewCommand`·`TestHeldPollReceivesCancel`이, 옛 요청을 가리는 비교를 빼면 `TestOldPollTakesNothing`이, 자리가 났을 때 다시 묻지 않으면 `TestFreedSlotAsksAgain`이 잡았다.
- 로컬 리뷰 뒤에 고친 것(폴링만 덜 확인, 취소를 읽지 못하면 바로 답)은 `TestClosedIdleConnectionIsReplaced`, `TestPollIsNotHeldWhenCancelsAreUnread`로, 여러 번 깨어도 붙잡는 시간이 늘지 않는 것은 `TestWakeUpsDoNotExtendHold`로 본다. 셋 다 고치기 전이나 일부러 망가뜨린 코드에서 실패했다. 고친 뒤 `make test`, `make lint`, `bash scripts/check.sh`를 다시 통과했다.
- 이전 버전과 맞춰 보는 중에 시험용 컨테이너가 시작되지 못한 일이 두 번 있었다(PostgreSQL 포트 연결 60초 초과, testcontainers 정리 컨테이너 확인 실패). 서버를 띄우기 전이었고 다시 돌려 통과했다. PostgreSQL 컨테이너만 40번 띄워서는 재현되지 않아 원인을 확인하지 못했다.
- 운영(2026-12-25, `00ba5e5`): 에이전트를 멈춘 지 약 5초 뒤에 명령을 만들고, 멈춘 지 15초 뒤에 에이전트를 다시 켰다. 명령은 다시 켜진 에이전트가 1~2초 안에 받았다. 끊김이 Cloudflare와 로드 밸런서를 지나 서버에 바로 전해지는지는 아직 모른다. 요청을 붙잡는 5초가 끝난 때와 겹쳤다. 다음에 운영을 켤 때 멈춘 지 1~2초 안에 명령을 만들어 본다.
