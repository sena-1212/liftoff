상위: `spec/auto-release.md`

# auto-release

## 작업 순서
1. 에이전트가 서버의 첫 응답을 받으면 로그를 남긴다(요구 5).
2. 출시 스크립트에 건너뛰기, 되돌리기, 끊긴 출시 처리를 넣고 화면 공개를 스크립트로 옮긴다(요구 2·5·7·8).
3. 출시 절차를 재사용 워크플로로 옮기고, 손으로 하는 두 워크플로와 `auto-release`가 함께 부른다(요구 1·3·4·10).
4. 실패를 이슈로 알린다(요구 9).
5. 문서를 고친다(요구 11). infra 문서는 그 저장소의 PR로 한다.
6. PR을 올리기 직전에 `production` environment의 승인자를 없앤다(요구 6).

## 테스트
- 명령과 방법은 spec의 `## 검증 방법`을 따른다. 가짜 `gh`가 Deployment 상태와 이슈를 저장하게 해서 실행 여러 번에 걸친 기준(7·8·12·14·15)도 스크립트로 본다.
- 단계 사이의 조건(`auto-release.yml`의 `if`)은 시험이 그대로 옮겨 쓴 것이라, 워크플로 자체는 actionlint와 첫 실행으로 확인한다.

## 결정·메모
- 자동 출시는 `workflow_run` 대신 `main-ci`의 마지막 job이 `workflow_dispatch`로 시작한다 — 자동 머지한 커밋의 `main-ci`는 GITHUB_TOKEN으로 시작돼, 그 실행의 `workflow_run`이 뜨는지 공식 문서로 확인하지 못했다. dispatch는 되는 것이 문서에 있다 — 틀렸을 때 비용: `main-ci`에 job 하나.
- 시도했는지는 Deployment의 `in_progress` 기록으로 안다. 운영을 바꾸기 전에는 `queued`다 — 따로 저장할 곳이 필요 없고 실행이 끊겨도 남는다 — 틀렸을 때 비용: Deployment를 지우면 시도한 버전을 한 번 더 출시한다.
- 대상은 `publish-record` 아티팩트로 고른다 — `main-ci`가 성공했을 때만 생기고, 자동 출시는 그 `main-ci`가 끝나기 조금 전에 시작한다 — 틀렸을 때 비용: 보관 기간(90일)이 지나면 `main-ci`를 다시 실행해야 한다.
- 에이전트가 서버의 응답을 받았는지는 로그로 본다 — VM 안에서만 확인해 서버나 DB의 권한이 더 필요 없다 — 틀렸을 때 비용: 로그 문구를 바꾸면 에이전트 출시가 실패한다(`TestLogsConnectionOnceServerAnswers`가 잡는다). 이 로그가 없는 이전 버전은 손으로 출시할 수 없다.
- 취소 신호를 받으면 그 자리에서 되돌리지 않고 뒤의 `after-failure` job이 되돌린다 — GitHub은 취소 뒤 약 10초 만에 강제로 끝낸다 — 틀렸을 때 비용: 되돌리기가 job 하나를 준비하는 만큼 늦다.
- `main-ci`의 주간 검사 실패도 알린다 — 새 취약점을 찾는 검사라 사람이 봐야 한다 — 틀렸을 때 비용: 이슈 하나.

## 확인한 결과
- 기준 2~16: `make test PKG=./test/release/` 통과(`ok … 24.3s`). 14의 출시 겹침은 `concurrency` 설정(`group: release`, `queue: max`)으로 하고, 시험은 대상 고르기까지 본다.
- 기준 5의 연결 기록: `make test PKG=./internal/agent/` 통과.
- 일부러 망가뜨려 본 3건을 시험이 모두 잡았다: 대신할 서버 확인, 시도한 버전 건너뛰기, 에이전트 연결 확인.
- `actionlint` 1.7.12: `concurrency.queue`를 모른다는 지적만 남는다(이미 쓰던 설정). `shellcheck` 경고 0건.
- 전체: `make test`, `make lint`(`0 issues.`), `bash scripts/check.sh`(`모든 검사 통과`).
- 기준 1·17·18과 실제 클라우드에서의 동작은 아직 확인하지 않았다. 머지한 뒤 운영 자원을 켤 때 본다.
