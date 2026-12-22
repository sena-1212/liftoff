상위: `spec/deploy-history-2-build-logs.md`

# deploy-history-2-build-logs

## 바뀌는 파일
저장소·공통
- `internal/store/migrations/0023_build_logs.sql`(새 파일), `internal/store/migrations/0024_build_logs_prune_index.sql`(새 파일), `internal/store/migrations/0025_deployments_pruned_log_stage.sql`(새 파일), `internal/store/buildlogs.go`(새 파일), `internal/store/userdeployments.go`, `internal/store/deployments.go`, `internal/store/apps.go`, `internal/store/*_test.go`
- `internal/deploy/deploy.go`, `internal/deploy/buildlog.go`(새 파일), `internal/deploy/*_test.go`
- `internal/queue/`

로컬 Docker 경로
- `internal/dockerrt/builder.go`, `internal/dockerrt/*_test.go`
- `internal/agent/buildlog.go`(새 파일), `internal/agent/agent.go`, `internal/agent/client.go`, `internal/agent/*_test.go`
- `internal/protocol/protocol.go`, `internal/remote/queue.go`, `internal/remote/offline.go`

CodeBuild 경로
- `internal/awsbuild/build.sh`, `internal/awsbuild/start_logs.sh`(새 파일), `internal/awsbuild/finish_logs.sh`(새 파일), `internal/awsbuild/builder.go`, `internal/awsbuild/awsbuild.go`, `internal/awsbuild/*_test.go`
- `cmd/liftoff-buildlog/main.go`(새 파일), `internal/logship/`(새 폴더), `Dockerfile`

서버 API·정리
- `internal/api/api.go`, `internal/api/buildlogs.go`(새 파일), `internal/api/userhistory.go`, `internal/api/*_test.go`
- `cmd/liftoff-server/main.go`, `cmd/liftoff-server/prune.go`, `cmd/liftoff-server/*_test.go`

화면
- `web/package.json`, `web/package-lock.json`, `web/src/api.ts`, `web/src/screens/deploymentsQueries.ts`, `web/src/screens/DeploymentDetail.tsx`, `web/src/screens/DeploymentDetail.module.css`
- `web/src/components/DeploymentStages.tsx`(새 파일), `web/src/components/DeploymentStages.module.css`(새 파일), `web/src/components/DeploymentLog.tsx`, `web/src/components/DeploymentLog.module.css`
- `web/src/test/server.ts`, `web/src/test/setup.ts`, `web/src/App.test.tsx`, `web/src/deploymentText.ts`

e2e·문서
- `test/e2e/appstatus_test.go`, `test/e2e/relay_test.go`, `test/e2e/testdata/sampleapp/main.go`
- `docs/operations.md`, `units/deploy-history.md`, `plan/deploy-history-2-build-logs.md`

## 작업 순서
- [x] 1. **로그 저장(store).**
  - `0023`에 다음을 더한다.
    - `build_logs`(배포당 한 행): `deployment_id`, `generation`, `token_hash`(유니크), `build_stage_at`, `next_seq`, `next_line`, `bytes`, `trimmed_before_line`, `in_key`, `ended_seq`(끝 표시로 받은 마지막 seq), `gap`(빠진 seq가 있었는지)
    - `build_log_chunks`: `deployment_id`, `seq`, `stage`, `first_line`, `line_count`, `body`
    - `deployments.logs_pruned_at`
  - `0024`는 `0022`처럼 `CONCURRENTLY`로 `(finished_at) WHERE logs_pruned_at IS NULL` 부분 인덱스를 만든다.
  - `StartBuildLog(deploymentID, generation)`: 행을 만든다. 더 새 세대면 앞 조각을 지우고 바꾼다. 같은 세대면 그대로 둔다. CodeBuild용 새 토큰을 돌려주고 해시만 저장한다.
  - `AppendBuildLog(ref, seq, stage, lines, end)`: `build_logs` 행만 `FOR UPDATE`로 잠그고, 배포 상태는 잠그지 않고 읽는다.
    - 세대가 다르거나, 배포가 끝난 지 2분이 지났으면 버린다.
    - `seq`가 기대값보다 작으면 버리고, 크면 `gap`을 켠다.
    - 줄 번호는 배포 전체에 이어 매긴다.
    - `stage=build`인 첫 조각이 오면 `build_stage_at`을 적는다.
    - 합계가 4MB를 넘으면 가장 오래된 조각부터 줄 경계로 잘라 `first_line`·`trimmed_before_line`을 올린다.
  - `ReadBuildLog(owner, id, afterSeq, limit 1MB)`: 1단위 `GetUserDeployment`와 같은 접근 규칙이다.
  - 30일 판단(`expired`)은 store 한 곳에 둔다. 상세·로그·토큰 API가 함께 쓴다.
  - `PruneBuildLogs()`: `PruneDeliveries`처럼 advisory lock을 잡고, 끝난 지 30일이 된 배포를 천 건씩 트랜잭션마다 처리한다. 남은 대상이 없을 때까지 반복한다.
    - 로그를 지운다.
    - `reason_detail.output`을 지운다.
    - `failure_stage='build'`인 기록의 `failure_reason`과 그 배포 `commands`의 `reason`에서 `failed: ` 뒤를 지우고, `result.detail.output`도 지운다.
    - `logs_pruned_at`을 적는다.
  - 파일: `internal/store/migrations/0023_build_logs.sql`, `internal/store/migrations/0024_build_logs_prune_index.sql`, `internal/store/buildlogs.go`, `internal/store/userdeployments.go`, `internal/store/deployments.go`, `internal/store/apps.go`, `internal/store/*_test.go`
  - 확인: `make test PKG=./internal/store/`. 다음을 본다.
    - 중복·늦은 조각과 앞 세대 조각을 버리고, 빠진 seq가 있으면 `gap`이 켜진다.
    - 4MB 경계(정확히·1바이트 초과·긴 줄)에서 줄 경계로 잘리고 원래 줄 번호가 남는다.
    - 다른 사용자·삭제 완료 앱이 없음으로 나온다.
    - 시각 고정으로 30일 직전·도달 때 정리 결과(사용량 불변, 두 연결 동시 정리)를 본다.
    - `0022→0024` 업그레이드를 본다.
- [x] 2. **로그 정리 규칙(deploy).**
  - `BuildRequest.Log`(`json:"-"`, nil이면 버림)에 `BuildLog` 인터페이스(`Stage`, `Write`)를 둔다.
  - `LogStream`은 `Write` 경계에 걸친 ANSI·UTF-8·미완성 줄 상태를 잇는다. 순서는 다음과 같다.
    1. ANSI를 지우고 `\r`를 줄바꿈으로 바꾼다.
    2. 줄 단위로 가린다(주어진 `Secrets` 값 + `Redact` 형식 규칙, `in_key`로 여러 줄 개인 키를 잇는다).
    3. 64KB를 넘는 줄을 나눈다.
  - `LogStream`은 가린 끝 2000B를 줄 경계로 남긴 실패 요약을 준다. 한 줄이 2000B를 넘으면 그 줄의 끝을 남긴다. 분류는 지금처럼 원문 끝부분으로 한다.
  - `BuildTracker`에 `LogToken(ctx)`를 더한다.
  - 파일: `internal/deploy/deploy.go`, `internal/deploy/buildlog.go`, `internal/deploy/*_test.go`
  - 확인: `make test PKG=./internal/deploy/`. 다음을 본다.
    - 색 코드가 낀 값과 쓰기 경계·64KB 경계에 걸친 값을 가린다.
    - `BEGIN` 줄이 잘린 개인 키의 본문이 요약에 남지 않는다.
    - 2000B 넘는 한 줄을 처리한다.
- [x] 3. **로컬 Docker 경로.**
  - `dockerrt.Builder.run`은 원문을 지금의 분류용 끝부분과 `req.Log`에 함께 쓴다. `fetchSource` 앞에서 `Stage(source)`, Dockerfile 확인 앞에서 `Stage(build)`를 부른다. 실패 요약은 2의 요약을 쓴다.
  - 에이전트 `buildLogShipper`는 `LogStream`(에이전트 `BuildSecrets`)을 거친 줄을 모은다.
    - 256KB가 차거나 2초가 지나면 조각 하나를 보낸다. 단계가 바뀌면 조각을 끊는다.
    - 보낼 곳은 `POST /agent/v1/commands/{id}/logs?stage=&seq=&end=`이고 본문은 텍스트다.
    - 버퍼는 4MB까지 두고, 넘치면 오래된 조각을 버린다(seq 건너뜀).
    - 결과를 먼저 보고하고, 남은 조각과 끝 표시는 60초까지 따로 보낸다.
    - 404를 받으면 그 조각만 버리고, 연속 5번이면 그 빌드의 전송만 끈다.
  - 서버 처리기는 인증한 머신의 `build` 명령일 때만 받는다. 무효·옛 세대 명령에는 결과 처리기처럼 200 `accepted:false`로 답한다. 본문이 512KB를 넘으면 413이다. 받은 줄은 `LogStream`(형식 규칙)을 다시 거쳐 저장한다.
  - `remote.Executor.Build`는 빌드 명령을 만들 때 큐를 통해 `StartBuildLog`를 부른다.
  - 파일: `internal/dockerrt/builder.go`, `internal/dockerrt/*_test.go`, `internal/agent/buildlog.go`, `internal/agent/agent.go`, `internal/agent/client.go`, `internal/agent/*_test.go`, `internal/protocol/protocol.go`, `internal/api/api.go`, `internal/api/buildlogs.go`, `internal/api/*_test.go`, `internal/queue/`
  - 확인: `make test PKG='./internal/dockerrt/ ./internal/agent/ ./internal/api/ ./internal/queue/'`. 다음을 본다.
    - 표식 줄을 내고 기다리는 시험 명령에서 끝나기 전 10초 안에 그 줄이 저장된다.
    - 로그 처리기를 막거나 끊어도 결과·취소·빌드 시간이 같다.
    - 에이전트 토큰과 경계에 걸친 값이 가려진다.
- [x] 4. **CodeBuild 경로.**
  - 새 설정 `LIFTOFF_PUBLIC_URL`(모든 인스턴스 같은 https 주소)을 `awsbuild.New`에 넘긴다. 비어 있으면 CodeBuild 로그 전송을 끈다.
  - `trackedBuild`가 큐를 통해 `LogToken`을 구현한다. `BuildTracked`는 `startInput` 전에 부르고, `queueExpired` 뒤 다시 시작해도 seq·줄은 유지한다. `LIFTOFF_LOG_URL`·`LIFTOFF_LOG_TOKEN`을 넘기고 서버 `Secrets`에도 넣는다.
  - `build.sh`
    - 토큰은 지역 변수로 옮기고 `unset`한다. `curl -s`는 stderr를 버리고, 헤더는 `-H @파일`(0600)로 넘긴다.
    - `run`은 `tee --output-error=warn`으로 분류용 `tail -c 2001`과 로그 가지에 나눠 보낸다. 빌드 종료값은 `PIPESTATUS[0]`로 읽는다.
    - 로그 가지는 `sed -u` 필터 하나로 처리한다(ANSI 제거·`\r`, 로그인 값과 파생형을 이스케이프한 0600 스크립트). 이어서 `fold -b -w 65536`으로 한 스풀 파일에 쓴다. 파이프의 버퍼는 `stdbuf -oL`로 줄 단위로 바꾼다.
    - 배경 전송기는 2초마다 바이트 위치로 마지막 줄바꿈까지 256KB씩 `POST /build/v1/logs`에 보낸다.
      - 실패는 무시한다.
      - 안 보낸 양이 4MB를 넘으면 앞을 건너뛴다(seq 건너뜀).
      - 단계 표시는 `fetch_source` 앞과 Dockerfile 확인 앞에서 보낸다.
      - 출력은 `/dev/null`로 보낸다. `main`이 끝나기 전에 끝 표시를 보내고, 최대 15초 비운 뒤 종료시키고 `wait`한다.
    - 원문은 지금처럼 작업 stdout(CloudWatch)으로 나가지 않는다. 요약은 지금처럼 2200B 이하다.
  - 서버 처리기는 토큰 해시로 배포·세대를 찾는다. 그 뒤는 3과 같다.
  - 파일: `internal/awsbuild/build.sh`, `internal/awsbuild/builder.go`, `internal/awsbuild/awsbuild.go`, `internal/awsbuild/*_test.go`, `internal/remote/offline.go`, `internal/remote/queue.go`, `internal/queue/`, `internal/api/buildlogs.go`, `internal/api/api.go`, `cmd/liftoff-server/main.go`, `internal/api/*_test.go`
  - 확인: `make test PKG='./internal/awsbuild/ ./internal/api/ ./internal/queue/ ./internal/remote/'`. build.sh 시험은 `httptest`를 `LIFTOFF_LOG_URL`로 넘겨 다음을 본다.
    - 표식 줄이 끝나기 전에 도착한다.
    - 로그 서버를 끊거나 막아도 결과 변수와 종료가 같다.
    - 스크립트 stdout·stderr에 빌드 출력과 토큰이 없다.
    - 로그인 값·파생형·경계 조각이 없다.
    - 수십 MB 출력에서 빌드 시간이 로그 없을 때와 비슷하다.
- [x] 5. **사용자 API와 정리 실행.**
  - `GET /api/deployments/{id}`에 `stages`(`[{name, status, started_at, finished_at}]`)와 `logs`(`{state, missing, trimmed_before_line}`)를 더한다.
    - `state` 판정: 30일 지남이면 `expired`, 그렇지 않고 로그 행이 있으면 `stored`, 행이 없고 출력이 있으면 `legacy`, 그 밖은 `none`이다.
    - `missing`: 배포가 끝나고 2분이 지났는데 끝 표시가 없거나 `gap`이면 참이다.
  - 단계 규칙은 `deploymentStages` 한 곳에 둔다.
    - `build_started_at`이 없으면 소스·빌드는 건너뜀이다. 검사 실패(`failure_stage='check'`)면 세 단계 모두 건너뜀이고 이유는 위에 보인다.
    - 소스·빌드 경계는 `build_stage_at`이다. 없으면 `branch_missing`은 소스, 그 밖은 빌드다.
    - `failure_stage`가 `start`·`switch`면 배포 단계가 실패다.
    - 대기·건너뜀·취소·확인 중은 spec 2를 따른다.
    - 시간은 있는 시각(`build_started_at`·`build_stage_at`·`build_finished_at`·`finished_at`)으로만 낸다.
  - `GET /api/deployments/{id}/logs?after=` → `{generation, chunks, next, complete}`. 응답은 1MB까지이고 같은 404를 쓴다.
  - 30일이 된 배포는 정리 전이라도 사용자 API·토큰 API(`history.go`) 모두 출력·`failure_reason` 속 출력·로그를 내지 않는다.
  - 로그 정리는 1시간 간격으로 돈다(`prune.go`).
  - 파일: `internal/api/userhistory.go`, `internal/api/buildlogs.go`, `internal/api/*_test.go`, `cmd/liftoff-server/main.go`, `cmd/liftoff-server/prune.go`, `cmd/liftoff-server/*_test.go`
  - 확인: `make test PKG='./internal/api/ ./cmd/liftoff-server/'`. 다음을 본다.
    - 단계 상태 표: 재개·검사 실패·소스·빌드·시작 실패·취소·확인 중·경계 없음.
    - 같은 입력(받기 성공·빌드 실패)을 주면 두 빌더 경로의 `stages`·로그 응답 모양이 같다.
    - 조각을 두 서버에 번갈아·중복·늦게 보내도 읽은 값이 같다.
    - 404 경우들, 30일 도달, `legacy`·`missing`을 본다.
- [x] 6. **배포 상세 화면.**
  - `DeploymentStages`는 단계마다 astryx `Collapsible`을 두고, 머리에 상태와 소요 시간을 보인다.
    - 펼친 단계만 `DeploymentLog`를 그린다. `DeploymentLog`는 `@tanstack/react-virtual`로 보이는 줄만 그리고, 서버 줄 번호와 생략·받지 못함 안내를 보인다.
    - 실패 단계는 펼친 채 열고 "첫 오류로 이동"을 둔다. 오류 줄이 없으면 그 자리에 `DeploymentReason`을 둔다.
    - 단계별 복사와 전체 복사(단계 머리 줄 + 로그)를 둔다.
  - `buildLogQuery`는 마지막 seq 뒤만 받는다. `next`가 있으면 이어 받고, 세대가 바뀌면 처음부터 받는다. `complete`면 멈추고, 실패하면 `pollInterval`로 늘린다.
  - `legacy`는 지금처럼 출력 끝부분, `expired`는 보관 기간 안내를 보인다.
  - 파일: `web/package.json`, `web/package-lock.json`, `web/src/api.ts`, `web/src/screens/deploymentsQueries.ts`, `web/src/screens/DeploymentDetail.tsx`, `web/src/screens/DeploymentDetail.module.css`, `web/src/components/DeploymentStages.tsx`, `web/src/components/DeploymentStages.module.css`, `web/src/components/DeploymentLog.tsx`, `web/src/components/DeploymentLog.module.css`, `web/src/test/server.ts`, `web/src/App.test.tsx`, `web/src/test/setup.ts`, `web/src/deploymentText.ts`
  - 확인: `make web-check`. 다음을 본다.
    - 가짜 시간으로 새 줄이 겹치지 않게 붙고, 끝나면 멈춘다.
    - 실패 단계가 펼쳐지고 첫 오류로 이동한다. 오류 줄이 없으면 이유가 보인다.
    - 복사 내용과 4MB 로그 펼치기를 본다.
    - 생략·받지 못함·legacy·expired 표시를 본다.
- [x] 7. **e2e.** `TestAppStatus`의 실패 push를 표식 출력 → 대기 → 실패로 바꾸고 다음을 본다.
  - 끝나기 전 표식이 보인다.
  - `stages`를 본다.
  - 로그·요약에 비밀값·내부 주소가 없다.
  - 고친 push 뒤 성공 단계를 본다.
  - 파일: `test/e2e/appstatus_test.go`, `test/e2e/relay_test.go`, `test/e2e/testdata/sampleapp/main.go`
  - 확인: `make e2e RUN='TestAppStatus'`
- [ ] 8. **전체 확인과 운영 문서.** `docs/operations.md`에 `LIFTOFF_PUBLIC_URL`, 로그 보관·정리, 출시·되돌리기 순서를 적는다.
  - 파일: `docs/operations.md`, `plan/deploy-history-2-build-logs.md`
  - 확인: `make test`, `make lint`, `make web-check`, 필터 없는 `make e2e`, `check-spec`
- [ ] 9. **운영 확인(사용자 승인).** infra tfvars에 `LIFTOFF_PUBLIC_URL`을 넣고 서버·에이전트·화면을 출시한다. spec 검증 방법의 운영 확인을 하고 결과를 결정·메모에 적은 뒤 2단위를 `완료`로 바꾼다.
  - 파일: `units/deploy-history.md`, `plan/deploy-history-2-build-logs.md`
  - 확인: 운영 확인 결과와 `check-spec` 통과

## 테스트
먼저 `make dev-up`을 띄운다. 시험은 spec의 입력·출력으로 확인하고, SQL·호출 횟수·sleep 길이에 묶지 않는다.

| 완료 기준 | 시험 |
|---|---|
| 1~4, 15 | `make test PKG=./internal/api/`, `make web-check` |
| 5~6 | `make test`(store·api), `make web-check` |
| 7~8, 12, 14 | `make web-check`, `make test PKG=./internal/store/` |
| 9~11, 16 | `make test`(deploy·dockerrt·agent·awsbuild·remote) |
| 13, 17 | `make test`(store·api) |
| 6~7, 10 실제 빌드 | `make e2e RUN='TestAppStatus'` |
| 18 | `make test`, `make lint`, `make web-check`, `make e2e` |
| 전체 흐름 | 9의 운영 확인 |

## 결정·메모
- **로그는 Cloud SQL 테이블에 둔다.** 서버 여러 대가 같은 값을 읽고 정리도 SQL 하나로 끝나기 때문이다. 하루 100배포 × 0.5MB × 30일이면 약 1.5GB로 월 1달러 미만이다.
  - 쓰기는 빌드마다 2초에 한 번(행 잠금 1 + INSERT 1)이라 동시 빌드 한도 안에서 가볍다. 지운 행은 autovacuum에 맡긴다.
  - design.md의 2027-01-15 비용 점검 때 실제 크기를 다시 본다.
- **빌더가 작업 토큰으로 서버에 밀어 넣고, 화면은 커서로 폴링한다.** GitHub Actions·Buildkite·GitLab과 같은 방식이다. 새 빌더도 같은 엔드포인트나 `BuildRequest.Log`를 쓰면 되므로 `deploy.Flow`는 바뀌지 않는다.
- **가림은 보내는 쪽과 서버가 나눠 한다.** 보내는 쪽은 자기만 아는 값(에이전트 토큰, 로그인 값)을 가린다. 서버는 빌더 비밀값을 모르므로 형식 규칙만 다시 적용한다.
- **CodeBuild 토큰은 범위를 좁힌다.** 환경 변수라 `BatchGetBuilds`·콘솔에 보이므로 그 배포 로그에 덧붙이기만 할 수 있게 하고, 배포가 끝나고 2분 뒤 만료하며, DB에는 해시만 둔다.
- **CloudWatch 설정은 바꾸지 않는다.** infra `app-runtime/aws/build.tf`가 14일 보관으로 켜 두었지만, build.sh는 원문을 stdout으로 내지 않는다.
- **다시 빌드하면 새 세대 로그로 바꾼다.** 받지 못함(seq 건너뜀·끝 표시 없음)과 4MB로 지운 부분(`trimmed_before_line`)은 구분한다.
- **되돌리기는 화면 → 에이전트 → 서버 순서다.** 새 테이블·null 열만 더하므로 이전 이미지로 되돌린다. `0021`과 같이 Down은 돌리지 않는다.
  - 새 에이전트 + 이전 서버는 404로 전송을 끈다.
  - 이전 에이전트 + 새 서버는 받지 못함 안내로 보인다.
  - 30일 정리로 지운 출력은 되돌릴 수 없다(사용자 결정).
- **화면에서 더한 것.** 진행 중인 단계도 펼친 채 열고, 저절로 펼친 단계는 끝나도 접지 않는다. 로그를 끝에서 보고 있으면 새 줄을 따라간다.
  - 생략 표시는 `trimmed_before_line`이 아니라 줄 번호가 건너뛴 자리로 정한다. 화면에 이미 받은 줄이 있으면 생략이 없기 때문이다. 화면이 들고 있는 로그는 8M 글자까지다.
  - 로그 `text`는 줄을 `\n`으로 이은 것으로 읽는다(끝 줄바꿈은 있어도 된다).
  - `stages`·`logs`가 없는 응답(서버를 바꾸는 동안의 이전 서버)은 이전 화면으로 보인다.
  - 단계 상태와 소요 시간은 한 글자 덩어리(`실패 · 42초`)로 보인다.
  - jsdom에는 배치·스크롤이 없어 `web/src/test/setup.ts`에서 로그 상자의 크기만 정한다.
- **구현에서 plan과 달라진 것.**
  - 로그 토큰은 `BuildTracker`에 더하지 않고 선택 인터페이스 `deploy.BuildLogTracker`로 둔다. 구현하지 않은 추적기(시험 등)는 로그 없이 빌드한다. `awsbuild.New`도 인자를 바꾸지 않고 `WithPublicURL` 옵션을 받는다.
  - 로그 시작은 `remote.Executor` 대신 `queue.CreateCommand`가 명령과 같은 트랜잭션의 세이브포인트에서 한다. 명령과 로그 세대가 함께 정해지고, 로그를 시작하지 못해도 명령은 만든다. CodeBuild 경로는 `RunnerQueue.BuildLogToken`(`internal/remote/queue.go`)으로 받는다.
  - 서버는 받은 줄을 `deploy.LogStream`으로 저장 전에 한 번 더 가린다(형식 규칙, 개인 키 상태, 64KiB 나누기. 나누는 자리에 걸친 값과 키 시작 표시는 앞 줄에 넣는다). 출력 숨김(30일)은 store가 하므로 `history.go`·`userdeploy.go`는 바뀌지 않았고, 앱 목록의 마지막 배포(`store/apps.go`)도 같이 숨긴다.
  - seq는 1부터다. 이미 받은 seq는 버리고 `accepted:true`로 답한다. 로그 응답의 `next`는 1MB를 넘어 더 읽을 것이 있을 때만 마지막으로 돌려준 seq다.
  - 단계 경계 규칙에 "경계 시각이 없어도 로그 행이 있으면 소스"를 더했다. 빌드 명령을 만든 직후에는 아직 빌드 단계 조각이 없기 때문이다. 실패 코드(빌드 실패·시간 초과·Dockerfile 없음 → 빌드, 브랜치 없음 → 소스)가 로그보다 먼저다. 로그를 보내지 않는 옛 에이전트의 빌드 실패가 소스로 보였기 때문이다.
  - 경계는 조각이 도착한 시각이라 빌드 끝(없으면 배포 끝)보다 늦으면 그 시각으로 맞춘다. 30일 정리로 로그 행을 지울 때 로그 행 유무와 경계를 배포 행(`pruned_log`, `pruned_build_stage_at`)에 옮겨 단계가 바뀌지 않게 한다. 로그를 받을 때 배포 행을 잠그지 않으려고 정리 때 옮긴다.
  - 빌드 명령을 만들며 로그를 시작하는 세이브포인트에는 짧은 잠금·실행 제한(1초·2초)을 걸어 로그 행 잠금 대기가 명령 생성의 10초를 다 쓰지 않게 한다.
  - 줄바꿈이 낀 비밀값은 줄마다 따로 가린다(GitHub Actions와 같은 방식). 줄바꿈 없는 출력을 나눌 때 나누는 자리에 걸친 형식 규칙의 값은 끝까지 앞 줄에 넣고, 잘못된 UTF-8에서는 문자 경계를 3바이트까지만 찾는다.
  - 서버는 외부 빌더의 로그 토큰과 그 인코딩도 가린다.
  - 두 빌더 모두 명령마다 `==> <명령>` 머리 줄을 로그에 쓴다(Render와 같은 방식). `git clone --quiet`처럼 조용한 명령만 있는 소스 단계도 로그가 비지 않는다. 실패 요약에는 넣지 않는다.
  - 로그 정리(`pruneLogsHourly`)는 기존 하루 정리(`pruneDaily`)와 따로 돈다. 기존 정리 시험의 가짜 저장소를 바꾸지 않기 위해서다.
- **CodeBuild 로그는 빌더 안의 Go 로그 처리기가 가리고 보낸다(2026-12-22 사용자 결정).** 상태를 이어야 하는 로그 처리(개인 키 범위, 조각 경계, 유실, 재전송)를 bash로 하다가 리뷰 세 번 모두 같은 경로에서 꼭 고칠 것이 나왔다(규칙 두 벌의 어긋남, 가린 문구로 분류해 과금이 바뀜, 원문 실패 출력이 `LIFTOFF_FAILURE`로 CodeBuild 기록에 남음). GitHub Actions runner·Buildkite agent처럼 빌더 안의 에이전트 프로그램이 가림·전송을 맡는 일반 방식으로 바꿨다.
  - 처리기 `cmd/liftoff-buildlog`(로직 `internal/logship`)는 서버 이미지에 linux/amd64로 들어 있다(infra `app-runtime/aws/build.tf`의 CodeBuild 이미지가 `amazonlinux-x86_64-standard:6.0`). 서버가 `GET /build/v1/helper`(로그 토큰)로 내주고 SHA-256을 환경 변수로 넘긴다. buildspec의 `pre_build`(`start_logs.sh`)가 받아 해시를 확인한다(curl `--fail --connect-timeout 5 --max-time 15 --retry 3 --retry-max-time 45`, 합쳐 약 1분). 받는 시간이 빌드 사용량에 들지 않게 build 단계에서 뺐다(4차 리뷰).
  - 명령마다 `tee --output-error=warn`으로 처리기에 넘긴다(`pipe`). 처리기는 에이전트와 같은 `deploy.LogStream`과 `deploy.Secrets`(로그인 값 `AddBasic`, 로그 토큰, `AddRegistry`)로 보내기 전에 가린다. 그래서 조각을 잃어도 뒤 조각에 키 본문이 없다. 조각은 줄 경계에서 끊고(256KiB·2초), 같은 seq로 다시 보내며, 보내지 못한 것은 4MiB까지 두고 오래된 것부터 버린다(seq 건너뜀). 명령 사이에 잇는 seq·개인 키 상태는 로그 폴더의 파일에 두고(임시 파일+rename, 스풀도 같다), 적지 못하면 그 명령의 남은 로그는 보내지 않고 다음 명령이 번호를 건너뛴다. 명령이 끝나면 기다리지 않고 못 보낸 조각을 스풀에 둔다(전에는 1초까지 보내 봤다. 명령마다 빌드 사용량이 늘어 4차 리뷰에서 뺐다). 처리기가 죽어도 tee가 계속 읽고, 처리기 안에서 가리기가 5초 넘게 멈추면 입력은 읽기만 해 명령을 막지 않는다. 명령이 끝난 뒤 처리기가 10초 안에 끝나지 않으면 빌드 스크립트가 죽인다.
  - 실패 분류는 처리기가 정확히 원문 끝 2000B로 하고(`deploy.BuildError`, 로컬 빌더와 같다), 요약은 `LogStream`이 가린 끝 2000B다. 빌드 스크립트는 코드와 가린 요약만 export하고 `LIFTOFF_FAILURE_CLASSIFIED=1`을 붙인다. 서버는 그 코드를 그대로 쓰고 요약만 다시 가린다(가린 요약으로 다시 분류하면 사용자 실패가 플랫폼 실패로 바뀌는 경우가 있었다, 4차 리뷰). 표시가 없는 실패(로그를 끈 빌드)는 main처럼 서버가 분류한다. 서버는 레지스트리 값을 따로 가리지 않는다(처리기가 보내기 전에 가리고, 서버는 형식 규칙을 적용한다).
  - 남은 로그와 끝 표시는 post_build의 `helper flush`가 보낸다(10초 상한, 별도 셸이어도 된다). post_build 시간은 사용량에서 빼고, 시각이 없으면 `DurationInSeconds`, 그것도 없으면 면제한다. post_build 중 STOPPED가 된 빌드는 build 단계가 성공으로 끝났으면 export된 결과로 판정하고, 결과가 없거나 Liftoff 쪽 실패면 면제한다(사용자 실패만 과금).
  - **로그를 켠 빌드는 공개 주소로 정한다(4차 리뷰, 2026-12-22 결정).** 공개 주소가 있으면 토큰을 받지 못해도(DB 장애 등) 로그 주소를 넘겨 로그를 켠 빌드로 시작한다. 전에는 토큰이 없으면 main 경로로 돌아가 가리기 전 실패 출력이 `LIFTOFF_FAILURE`에 남았다(기준 11 위반).
  - **처리기 없이 돈 빌드는 면제한다(4차 리뷰, 2026-12-22 결정).** 토큰 없음, 처리기 파일 없음, 받지 못함, 해시 불일치, 도중에 죽음·멈춤이면 로그 없이(또는 거기까지) 빌드하고 성공·실패는 같다. 가리지 않은 출력은 내보내지 않으므로 실패 이유는 출력 없는 일반 문구이고, 분류할 수 없으므로 Liftoff 쪽 실패(코드 없음, 면제)로 본다. 전에는 docker build 실패를 `build_failed`로 과금해 Docker 데몬 장애도 사용자에게 과금될 수 있었다(기준 16). 처리기를 버전별로 내주지 않는다. 로그는 받지 못함으로 보인다. 조사한 CI 서비스들(GitHub Actions, Azure Pipelines, Buildkite, GitLab Runner, Cloud Build 등)도 로그를 최선 노력으로 다루고 가리지 않은 출력을 메타데이터로 내보내지 않는다.
  - 로그를 끈 빌드(`LIFTOFF_PUBLIC_URL` 없음)는 main과 같다: buildspec은 build 단계와 기존 export 네 개뿐이고, 명령 실행·실패 이유도 main의 코드 그대로다(로그인 값만 가린 끝부분을 보내고 서버가 분류). 이 설정에서는 가리기 전 출력이 남는 main의 한계도 그대로다. 운영은 언제나 공개 주소를 넣는다.
  - **받아들인 한계.** 처리기 프로세스 자체가 멈추면(SIGSTOP 등) 명령 출력이 파이프 버퍼(64KiB)를 넘을 때 명령이 막힐 수 있다(처리기 안의 멈춤은 5초 뒤 입력만 읽는다). 디스크가 가득 차 상태와 빠짐 표시를 모두 쓰지 못하면 빠진 부분이 표시되지 않을 수 있다. `pre_build`·`post_build`는 로그를 끈 빌드에도 사용량 계산에서 빼지만 그 빌드에는 명령이 없어 거의 0초다.
  - 프로그램이 한 줄 비밀값을 스스로 두 줄로 나눠 출력하면 가리지 못한다(GitHub Actions·Buildkite와 같은 한계).
  - 이전 설계의 `build_log.sh`(gawk 필터·세그먼트 스풀), 서버의 `SafeOutput` 휴리스틱, 저장 로그로 요약을 바꾸던 `BuildLogTail`은 지웠다.
- **e2e 중계기는 쿼리를 넘긴다.** 시험용 relay가 경로만 넘겨 로그 API의 `stage`·`seq`가 빠졌다. 실제 프록시처럼 `RequestURI`를 넘긴다. 표식을 내고 기다리는 빌드는 sampleapp의 `fail-after`로 만든다(이미지에 셸이 없다).
