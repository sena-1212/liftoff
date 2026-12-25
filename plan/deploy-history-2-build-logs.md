상위: `spec/deploy-history-2-build-logs.md`

# deploy-history-2-build-logs

> 이후 바뀜: 처리기는 해시 태그가 아니라 이미지 다이제스트로 받고, 받지 못하면 로그 없이 빌드하지 않고 실패한다(→ `spec/build-script-image.md`).

## 바뀌는 파일
저장소·공통
- `internal/store/migrations/0023_build_logs.sql`(새 파일), `internal/store/migrations/0024_build_logs_prune_index.sql`(새 파일), `internal/store/migrations/0025_deployments_pruned_log_stage.sql`(새 파일), `internal/store/buildlogs.go`(새 파일), `internal/store/userdeployments.go`, `internal/store/deployments.go`, `internal/store/apps.go`, `internal/store/*_test.go`
- `internal/deploy/deploy.go`, `internal/deploy/buildlog.go`(새 파일), `internal/deploy/redact.go`, `internal/deploy/*_test.go`
- `internal/queue/`

로컬 Docker 경로
- `internal/dockerrt/builder.go`, `internal/dockerrt/*_test.go`
- `internal/agent/buildlog.go`(새 파일), `internal/agent/agent.go`, `internal/agent/client.go`, `internal/agent/*_test.go`
- `internal/protocol/protocol.go`, `internal/remote/queue.go`, `internal/remote/offline.go`

CodeBuild 경로
- `internal/buildscript/`(새 폴더, 클라우드와 무관한 공통 스크립트), `internal/awsbuild/build_adapter.sh`(새 파일), `internal/awsbuild/start_adapter.sh`(새 파일), `internal/awsbuild/builder.go`, `internal/awsbuild/awsbuild.go`, `internal/awsbuild/*_test.go`
- `cmd/liftoff-buildlog/main.go`(새 파일), `cmd/liftoff-buildlog/main_test.go`(새 파일), `internal/logship/`(새 폴더), `Dockerfile`
- `.github/workflows/main-ci.yml`, `.github/actions/image/action.yml`(처리기 이미지 게시)

서버 API·정리
- `internal/api/api.go`, `internal/api/buildlogs.go`(새 파일), `internal/api/userhistory.go`, `internal/api/*_test.go`
- `cmd/liftoff-server/main.go`, `cmd/liftoff-server/prune.go`, `cmd/liftoff-server/*_test.go`

화면
- `web/package.json`, `web/package-lock.json`, `web/src/api.ts`, `web/src/screens/deploymentsQueries.ts`, `web/src/screens/DeploymentDetail.tsx`
- `web/src/components/DeploymentStages.tsx`(새 파일), `web/src/components/DeploymentStages.module.css`(새 파일), `web/src/components/DeploymentLog.tsx`, `web/src/components/DeploymentLog.module.css`
- `web/src/test/server.ts`, `web/src/test/setup.ts`, `web/src/App.test.tsx`, `web/src/deploymentText.ts`

e2e·문서
- `test/e2e/appstatus_test.go`, `test/e2e/relay_test.go`, `test/e2e/testdata/sampleapp/main.go`
- `docs/operations.md`, `intent/deploy-history.md`, `plan/deploy-history-2-build-logs.md`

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
  - 파일: `internal/buildscript/build.sh`, `internal/awsbuild/builder.go`, `internal/awsbuild/awsbuild.go`, `internal/awsbuild/*_test.go`, `internal/remote/offline.go`, `internal/remote/queue.go`, `internal/queue/`, `internal/api/buildlogs.go`, `internal/api/api.go`, `cmd/liftoff-server/main.go`, `internal/api/*_test.go`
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
- [x] 8. **CodeBuild 처리기 구조 바꾸기(2026-12-22 사용자 결정).** GitHub Actions runner·Buildkite agent처럼 처리기가 명령을 실행하고, 전송은 빌드마다 상주 프로세스 하나가 맡는다.
  - `liftoff-buildlog run --stage --what --timeout -- 명령`: 명령을 직접 실행해 종료값·시간 초과를 재고, 원문 끝 2000B로 분류하고, 가린 끝 2000B를 요약으로 낸다. 네트워크는 쓰지 않는다. build.sh의 `tee`·`PIPESTATUS`·처리기 대기·경과 시간 추정은 없앤다.
  - `serve`(빌드당 하나): seq·개인 키 상태·4MiB 큐를 메모리에 두고 명령 사이에도 보낸다. `run`은 가린 줄을 `serve`가 만든 상한 있는 스풀에 덧붙이고 기다리지 않으며, 넘치면 seq를 건너뛴다. 가릴 값 등록은 소켓으로 한다. post_build `flush`가 남은 조각과 끝 표시를 10초 안에 보낸다. 명령마다 뜨던 처리기의 `state`·`gap` 파일과 가리기 전 스풀은 없앤다.
  - 전송기는 에이전트 `buildLogShipper`와 한 벌로 합친다(`internal/logship`).
  - 처리기는 main-ci가 작은 컨테이너 이미지로 빌드해 빌더가 쓰는 레지스트리에 게시한다. 서버는 처리기 바이너리의 SHA-256(이미지 태그)만 넘기고, 빌더는 그 태그로 받아 꺼낸 뒤 해시를 확인한다(GitLab Runner helper image·Tekton 방식). 레지스트리는 모든 클라우드에 있고 빌더는 앱 이미지를 올리느라 이미 권한이 있다. 로그 저장·API·가림·전송 규약과 처리기 코드는 클라우드와 무관하고, 받는 방법만 클라우드별 빌더 패키지(지금은 `internal/awsbuild`)가 안다. `GET /build/v1/helper`와 그 토큰·DB 검사는 없앤다. infra `app-runtime/aws/`에는 처리기 이미지 저장소와 게시·CodeBuild 역할 권한을 더한다(별도 PR).
  - 처리기를 받지 못하거나 해시가 다르면 로그 없이 빌드하고, 가리지 않은 출력은 내보내지 않으며, 분류할 수 없는 실패는 면제한다. `run`이 비정상 종료하면 빌더 장애(면제)로 본다.
  - 사용량 구간은 시작이 PRE_BUILD 끝, 끝이 BUILD 단계 끝이다. 로그 때문에 늘어나는 시간은 10초 안이다(spec 16).
  - 파일: `cmd/liftoff-buildlog/main.go`, `internal/logship/`, `internal/agent/buildlog.go`, `internal/agent/*_test.go`, `internal/buildscript/`, `internal/awsbuild/build_adapter.sh`, `internal/awsbuild/start_adapter.sh`, `internal/awsbuild/builder.go`, `internal/awsbuild/awsbuild.go`, `internal/awsbuild/*_test.go`, `internal/api/api.go`, `internal/api/buildlogs.go`, `internal/api/*_test.go`, `internal/store/buildlogs.go`, `internal/store/*_test.go`, `cmd/liftoff-server/main.go`, `Dockerfile`, `.github/workflows/main-ci.yml`, `.github/actions/image/action.yml`, `docs/operations.md`
  - 확인: `make test`, `make lint`, `make e2e RUN='TestAppStatus'`, `docker buildx build --target server`. build.sh 시험은 실제 buildspec 단계를 별도 셸로 돌리고 가짜 레지스트리·로그 서버를 붙여 바깥에서 보이는 것만 본다.
    - 표식 줄이 10초 안에 조회된다. 명령 사이에도 전송이 이어진다.
    - 처리기 없음·해시 불일치·로그 서버 멈춤·`serve` 종료에서 결과·종료값이 같고 사용량 증가가 10초 안이다. 가리지 않은 출력이 export·stdout에 없다.
    - 시간 초과·메모리 부족 판정과 사용량의 월이 로그 처리와 무관하다.
- [x] 9. **전체 확인과 운영 문서.** `docs/operations.md`에 `LIFTOFF_PUBLIC_URL`, 로그 보관·정리, 출시·되돌리기 순서를 적는다.
  - 파일: `docs/operations.md`, `plan/deploy-history-2-build-logs.md`
  - 확인: `make test`, `make lint`, `make web-check`, 필터 없는 `make e2e`, `check-spec`
- [x] 10. **운영 확인(사용자 승인).** infra(`liftoff-infra`)의 처리기 이미지 저장소·권한을 적용하고, main-ci가 처리기 이미지를 게시한 뒤 tfvars `aws_build.build_log_helper_repository`를 넣고(서버에 `LIFTOFF_PUBLIC_URL`도 함께 들어간다) 서버·에이전트·화면을 출시한다. spec 검증 방법의 운영 확인을 하고 결과를 결정·메모에 적은 뒤 2단위를 `완료`로 바꾼다.
  - 파일: `intent/deploy-history.md`, `plan/deploy-history-2-build-logs.md`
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
| 전체 흐름 | 10의 운영 확인 |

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
- **CodeBuild 로그는 빌더 안의 Go 처리기가 명령을 실행하며 가리고, 상주 전송 프로세스가 보낸다(2026-12-22 사용자 결정).**
  - bash로 로그 상태를 다루다 리뷰 세 번 같은 경로에서 꼭 고칠 것이 나와 Go 처리기로 바꿨다("Go 처리기를 서버에서 받기").
  - 그 뒤에도 bash가 명령을 실행하고 처리기는 명령마다 뜨며 상태를 파일로 넘기는 구조라, 4·5차 리뷰에서 시간 초과 판정·과금·키 상태 유실이 계속 나왔다.
  - Fable 설계 재검토 뒤 사용자가 다음을 정했다: 처리기가 명령을 실행한다, 처리기는 해시로 고정한 컨테이너 이미지로 받는다(GitLab Runner helper image와 같은 방식, 다이제스트 대신 해시 태그를 쓴 이유는 아래). 사용자 앱은 AWS 뒤에 GCP·Azure·OCI에도 올리므로 클라우드별 빌더 패키지 밖은 특정 클라우드에 묶이지 않는다, 로그 처리로 늘어나는 사용량은 10초 안이면 허용한다(GitHub Actions·CodeBuild는 준비·정리 시간도 과금, spec 16 문구 수정).
  - 가리지 않은 출력은 어떤 경우에도 CodeBuild export·stdout(CloudWatch)으로 내보내지 않는다(기준 11). 처리기를 쓰지 못한 빌드의 실패는 분류할 수 없으므로 면제하고 실패 이유는 출력 없는 일반 문구다.
  - 로그를 끈 빌드(`LIFTOFF_PUBLIC_URL` 없음)는 main과 같고, 가리기 전 실패 출력이 export되는 main의 한계도 그대로다. 운영은 언제나 공개 주소를 넣는다.
  - 프로그램이 한 줄 비밀값을 스스로 두 줄로 나눠 출력하면 가리지 못한다(GitHub Actions·Buildkite와 같은 한계).
  - 구현에서 정한 것.
    - 공통 빌드 스크립트는 `internal/buildscript/`에 있다. 새 클라우드 빌더는 어댑터 셸 함수(토큰 읽기, 레지스트리 암호·이름·사용자, 처리기 받기, 레지스트리 계정, 자격 증명 주소 차단)만 구현하고 `buildscript.Build`·`StartLogs`·`FinishLogs`를 자기 빌드 단계에 싣는다.
      빌더 셸의 자격 증명 주소 차단은 어댑터가 정한다(`block_build_credentials`는 빌드 내내, `credential_access`는 로그인·게시 때만 연다). AWS는 169.254.169.254를 빌드 내내 막고 169.254.170.2를 여닫으며, 메타데이터에서 자격 증명을 받는 GCP·Azure·OCI 어댑터는 169.254.169.254를 여닫는다(그 주소가 DNS면 53번은 연다). 빌드 컨테이너에서 169.254.169.254를 막는 것은 공통 스크립트에 남는다.
    - 처리기 이미지는 main-ci의 server 게시 job이 서버 이미지보다 먼저 올린다. 처리기를 못 올리면 서버 커밋 태그가 생기지 않아 release가 운영을 바꾸기 전에 실패한다(새 클라우드 권한 없음). 게시 뒤 처리기 이미지가 지워지거나 서버의 처리기 저장소 설정이 틀린 경우는 잡지 못한다.
    - 처리기 이미지는 다이제스트 대신 바이너리의 SHA-256을 태그로 가리킨다(`저장소:해시`, 저장소는 태그 불변). 서버 이미지에 해시를 넣으면 출시 흐름을 바꾸지 않고 서버마다 자기 처리기를 가리킨다. 다이제스트는 게시 뒤에야 정해져 서버 설정을 출시마다 바꿔야 하고, 버전이 섞인 출시 중에 빌드 스크립트와 처리기가 어긋난다. 무결성은 꺼낸 바이너리의 해시로 확인한다. main-ci는 두 이미지의 해시가 다르면 게시하지 않는다(재현 가능한 빌드).
    - 저장소 설정은 빌더마다 둔다(`LIFTOFF_AWS_BUILD_LOG_HELPER_REPOSITORY`, `LIFTOFF_AWS_APP_REGISTRY`와 같다). 빌더는 자기 클라우드의 레지스트리에서 이미 가진 권한으로 받는다.
    - `serve`는 `pre_build`가 처리기를 받은 뒤 띄운다(토큰은 표준 입력). 로그를 이어 갈 수 없으면(가릴 값·상태 파일을 읽지 못함, 로그인 값 등록 실패) 빌드 스크립트가 소켓 이름을 `s.halted`로 바꿔 끝 표시 없이 남은 조각만 보내게 한다. 가릴 값은 바이트 그대로(JSON base64) 넘기고, 64KiB를 넘는 값은 등록하지 않는다(잘린 값을 등록하면 나머지가 드러난다).
    - 사용량 구간(시작 `pre_build` 끝, 끝 build 단계 끝)은 로그를 끈 빌드에도 쓴다. 준비 시간(프로비저닝·소스 받기)이 빠져 기존보다 적게 센다.
    - 레지스트리 계정은 클라우드마다 호스트 모양이 달라 빌더 스크립트가 `--registry-account`로 넘긴다(처리기는 호스트를 해석하지 않는다).
    - `run`과 `secret`은 `serve`에 묻지 않고 빌드의 로그 폴더(0700) 파일만 쓴다(GitHub Actions runner SecretMasker·add-mask, Tekton entrypoint 파일 넘기기와 같다). 가릴 값은 `secrets`(0600, `serve`가 뜰 때 토큰·레지스트리로 만들고 `secret`이 JSON 한 줄씩 덧붙임, 끝이 줄바꿈이 아닌 기록이 있으면 읽지 못한 것으로 봄), 다음 조각 번호와 개인 키 상태는 `state`(임시 파일 뒤 이름 바꾸기)로 명령 사이에 넘긴다. 둘 중 하나를 읽지 못하면 그 명령부터 로그를 넘기지 않고(빌드 스크립트가 `s.halted`로 바꿈) 결과·분류는 같다. 스풀은 빌드 전체에 한 줄로 이어 번호를 붙여, 앞 명령이 남긴 조각까지 4MiB(조각 16개) 안이다.
    - post_build가 로그가 서버에 다 갔는지 보고, 아니면 분류 단어(`serve_missing`·`serve_dead`·`serve_unresponsive`·`log_halted`·`log_dropped`·`log_unsent`)만 `LIFTOFF_LOG_HELPER_FAILURE`로 내보낸다(build 단계가 정한 값이 우선. CodeBuild는 post_build 끝까지 내보낸 값을 바꿀 수 있고 0.2는 모든 단계를 한 셸에서 돌린다). 서버는 `build log incomplete` 경고를 까닭과 함께 남긴다(Buildkite partial build log, GitLab trace 잘림 표시와 같다). `serve` 재시작은 CI runner에 흔하지 않아 하지 않는다.
    - 시험 변경: `TestBuildScriptLogServerDiesOrStops`의 빌드 전 kill·stop은 이제 요약까지 로그를 끈 빌드와 같다(전에는 `serve` 응답이 없어 요약이 없었다).
    - 없앤 구조의 시험은 지웠다: `internal/logship/logship_test.go` 전체(파일 상태·gap·스풀·Pipe), `TestBuildScriptSpoolStaysBounded`, `TestBuildTimingWithoutPostBuildTimes`, `TestBuildLogHelper`(API), `TestBuildLogTokenValid`(store).
  - **받아들인 한계(마지막 리뷰, 2026-12-22).**
    - 처리기 받기는 공통 `start_logs.sh`가 전체 60초(강제 종료 +5초)로 제한한다. 어댑터는 안에서 `timeout`을 쓰지 않는다(프로세스 그룹이 갈라져 `docker pull`이 살아남는다).
    - 로그를 켠 빌드가 처리기 없이 돌거나 로그가 서버에 다 가지 못하면 분류 단어만 내보내고 서버는 경고 로그만 남긴다(저장소에 지표 수집이 없음).
- **e2e 중계기는 쿼리를 넘긴다.** 시험용 relay가 경로만 넘겨 로그 API의 `stage`·`seq`가 빠졌다. 실제 프록시처럼 `RequestURI`를 넘긴다. 표식을 내고 기다리는 빌드는 sampleapp의 `fail-after`로 만든다(이미지에 셸이 없다).
- **운영 확인(2026-12-22).** infra PR 28을 적용하고 `5f2bd55`를 서버 → 서버 VM 재부팅 → 에이전트 → 화면 순서로 출시했다. 공개 저장소 `liftoff-sample-app`에 커밋 두 개를 올려 실제 CodeBuild로 확인했다.
  - 실패 배포(54): 표식을 5초마다 내는 동안 조각이 약 5초마다 서버에 들어왔다. `build_failed`로 끝났고 로그 158줄이 빠짐없이 끝 표시까지 저장됐다. 가짜 GitHub 토큰·AWS 키는 `[redacted]`로 저장됐고 CodeBuild 기록·CloudWatch에도 없다.
  - 되돌린 배포(55): 성공, 146줄, 빠진 부분 없음. 빌드하는 동안 앱은 계속 200이었다.
  - `serve`는 CodeBuild 단계 사이에 살아 있고, 처리기는 CodeBuild 역할로 ECR에서 받는다. `pre_build`는 약 14초다(사용량에 넣지 않음).
  - 화면은 사용자가 운영 주소에서 확인했다. "로그 복사"와 "전체 로그 복사"를 구분하기 어렵다고 해 단계 버튼을 "소스 로그 복사"·"빌드 로그 복사"로 바꿨다(사용자 결정). 예전 기록의 출력 끝부분은 버튼이 하나뿐이라 "로그 복사"를 그대로 쓴다.
