상위: `spec/two-servers-1-rolling-restart.md`

# two-servers-1-rolling-restart

## 결정·메모
- 종료 신호 뒤 대기의 기본값 30초를 VM 설정이 아니라 코드에 둔다 — 로드 밸런서 앞에 서버를 새로 띄울 때 빠뜨리지 않는다 — 틀렸을 때 비용: 로드 밸런서가 없는 곳에서는 종료가 30초 늦고, 로컬에서는 `LIFTOFF_SHUTDOWN_DRAIN=0`으로 없앤다.
- 새 연결을 닫은 뒤 이미 받은 요청은 요청 제한 45초에 5초를 더해 기다린다 — 제한 시간을 다 쓴 요청도 오류 응답은 보내야 한다 — 틀렸을 때 비용: 종료가 최대 5초 늦다(최장 170초, 한도 180초).
- 출시 때 정상인지는 한 번이 아니라 `retry`로 확인한다 — SSH가 잠깐 끊긴 것을 비정상으로 보면 멀쩡한 서버를 먼저 바꾸거나 출시가 멈춘다 — 틀렸을 때 비용: 정말 비정상인 서버가 있으면 출시가 그만큼 늦다.
- 켜진 서버가 한 대뿐이면 정상인지 묻지 않고 재시작한다 — 묻는 결과로 달라지는 것이 없다 — 틀렸을 때 비용: 없음.
- 무작위 시험은 고장 계획 7개(재종료는 고장 두 번이라 실제 8번 이상)를 차례로 낸다 — 앱 3개를 함께 배포하면서 5분 안에 끝난다 — 틀렸을 때 비용: 드문 순서는 seed를 바꿔 더 돌려야 나온다.
- 무작위 시험의 에이전트는 빌드 자리를 앱 수만큼 둔다 — 기본 2개면 앱 3개를 빌드에서 함께 멈출 수 없어 셋째 앱이 자리를 기다린다(SEED=3이 처음에 이 때문에 실패했다) — 틀렸을 때 비용: 자리를 기다리던 배포와 고장이 겹치는 경우는 이 시험이 보지 않는다.
- 무작위 시험은 DB를 끊는 시간(1~6초)과 더 새 커밋을 push할지도 seed로 고른다 — 임대(3초)보다 짧은 끊김과 긴 끊김, 건너뛴 배포까지 본다 — 틀렸을 때 비용: 없음(같은 seed면 같다).

### 확인한 결과
- `make test`(전체, `-race`): 실패 0. `make lint`: `0 issues.`
- `make e2e RUN='RollingRestart|Shutdown|TwoServers'`: `ok`. `RollingRestart`는 두 서버를 모두 바꾸며 3번 통과했고 실패한 요청이 없다.
- `make e2e-faults`: `SEED=1` 고장 9번 1분 42초, `SEED=2` 9번 1분 36초, `SEED=3` `ok`, seed 없이(2885839485) 8번 1분 24초. 제품 결함은 나오지 않았다.
- `make e2e RUN='^TestRandomFaults$'`: 고장을 내지 않고 건너뛴다.
- 배포 하나의 커밋 8개 각각에서 응답만 잃게 해도 배포가 성공했다(`TestTwoServersContinueAfterLostCommitReply`).
- 일부러 망가뜨린 3건: 이전 `release.sh`는 `test/release` 시험 3개가, `LIFTOFF_SHUTDOWN_DRAIN=0`은 `TestRollingRestartKeepsServing`이, 대기와 유예를 더해 기다리는 것은 `TestCloseWaitsForDrainAndWorkTogether`가 잡았다.
- 출시 스크립트는 가짜 `gcloud`로만 확인했다. 실제 로드 밸런서가 서버를 빼는 시간은 2단위에서 본다.
