상위: `spec/user-onboarding-5-app-removal.md`

# user-onboarding-5-app-removal

## Context
4단위까지 사용자는 앱을 만들고 배포할 수만 있다. 관리자가 문제가 되는 앱을 일시 중지할 방법이 없고, 사용자가 앱을 지울 방법도 없다. 이번 단위에서는 관리자의 일시 중지·재개와 사용자의 삭제를 더한다.
- 지금 프록시 경로를 지우는 명령이 없고, 서비스 중인 앱은 30초 점검이 자동으로 다시 등록하거나 다시 시작한다. 앱 행은 배포·명령 기록이 참조해 지울 수 없고, 이름은 `apps.name UNIQUE`다.
- 그래서 일시 중지와 삭제를 앱의 바라는 상태로 DB에 적고, 그 앱의 차례를 잡은 Runner가 에이전트에 새 명령 `retire`를 보내 맞춘다. 앱 행은 지우지 않고 삭제가 끝난 시각을 적는다.
- 토큰으로 등록한 앱은 일시 중지하거나 지우지 않는다. 토큰 API도 일시 중지한 앱과 삭제 중인 앱은 배포하지 못한다.

## 바뀌는 파일
경로 앞에 `liftoff-infra/`가 없으면 `liftoff`의 파일이다.

서버
- `internal/store/migrations/0017_app_removal.sql`(새 파일)
- `internal/store/apps.go`, `internal/store/deployments.go`, `internal/store/*_test.go`
- `internal/queue/requests.go`, `internal/queue/turn.go`, `internal/queue/queue.go`, `internal/queue/*_test.go`
- `internal/protocol/protocol.go`, `internal/agent/agent_test.go`, `internal/agent/client_test.go`, `internal/agent/grant_test.go`, `internal/api/agent.go`, `internal/api/buildcancel_test.go`, `internal/store/migrations/0019_started_commands.sql`, `internal/store/migrations/0020_removal_attempts.sql`(새 파일)
- `internal/store/migrations/0018_external_build_start.sql`, `internal/queue/offline.go`, `internal/queue/queue.go`, `internal/queue/turn.go`, `internal/remote/offline.go`, `internal/agent/agent.go`, `internal/protocol/protocol.go`, `internal/dockerrt/pull.go`, `internal/dockerrt/runtime.go`(4번)
- `internal/remote/remote.go`, `internal/remote/runner.go`, `internal/remote/queue.go`, `internal/remote/*_test.go`, `internal/remote/*_db_test.go`
- `internal/agent/agent.go`, `internal/agent/retire.go`(새 파일), `internal/agent/retire_test.go`(새 파일), `internal/agent/retire_hold_test.go`(새 파일), `cmd/liftoff-agent/main.go`
- `internal/kamalproxy/kamalproxy.go`, `internal/kamalproxy/*_test.go`
- `internal/dockerrt/runtime.go`, `internal/dockerrt/*_test.go`
- `internal/deploy/deploy.go`, `internal/deploy/deploytest/fake.go`
- `internal/awsbuild/awsbuild.go`, `internal/awsbuild/builder.go`, `internal/awsbuild/ecr.go`, `internal/awsbuild/*_test.go`
- `internal/api/adminapps.go`, `internal/api/adminapps_test.go`(새 파일)
- `internal/api/userapps.go`, `internal/api/userapps_test.go`, `internal/api/session.go`, `internal/api/api.go`, `internal/api/actions.go`, `internal/api/apps.go`, `internal/api/apps_test.go`, `internal/api/api_test.go`
- `cmd/liftoff-server/main.go`

e2e
- `test/e2e/removal_test.go`(새 파일), `test/e2e/system_test.go`, `test/e2e/rollback_test.go`, `test/e2e/isolation_test.go`(취소된 배포의 빌드를 멈추게 되어 기대를 고침)

화면
- `web/src/screens/AdminApps.tsx`, `web/src/screens/AdminApps.module.css`, `web/src/screens/adminAppsQueries.ts`(새 파일)
- `web/src/screens/usePager.tsx`, `web/src/components/AppStatus.tsx`, `web/src/components/FormDialog.tsx`, `web/src/components/FormDialog.module.css`, `web/src/screens/DeleteAppDialog.tsx`(새 파일), `web/src/screens/Users.tsx`(페이지 이동을 `usePager`로 뺌), `web/vite.config.ts`(첫 묶음 경고 한도), `web/src/components/PageTabs.tsx`(새 파일)·`web/src/components/PageTabs.module.css`(새 파일)·`web/src/screens/Users.module.css`(두 화면의 탭을 공용으로 모음, PR #61)
- `web/src/screens/Home.tsx`, `web/src/screens/Home.module.css`, `web/src/screens/Root.tsx`, `web/src/screens/Waiting.tsx`, `web/src/components/AppFrame.tsx`, `web/src/App.tsx`
- `web/src/api.ts`, `web/src/queries.ts`, `web/src/test/server.ts`, `web/src/App.test.tsx`

문서
- `docs/design.md`, `docs/operations.md`, `intent/user-onboarding.md`, `plan/user-onboarding-5-app-removal.md`

`liftoff-infra`(별도 PR 둘)
- `liftoff-infra/app-runtime/aws/server_access.tf` — 서버 역할에 `ecr:DeleteRepository`(첫 PR)
- `liftoff-infra/control-plane/gcp/cloud-init.yaml` — `-e LIFTOFF_APP_REMOVAL_ENABLED=true`(둘째 PR, 기존 `LIFTOFF_DEPLOY_LATEST_ENABLED`와 같은 방식)
- `liftoff-infra/docs/`

## 작업 순서
- [x] 1. **스키마와 저장.**
  - 마이그레이션 `0017_app_removal.sql`(열 추가는 모두 NULL이나 0 기본값)
    - `apps`: `taken_down_at`, `takedown_reason`, `taken_down_by`(users 참조), `removal_version`(일시 중지·재개마다 1 증가), `deleted_at`, `deleted_by`, `offline_at`(경로·컨테이너를 지운 것을 확인한 시각), `restore_deployment_id`(deployments 참조), `restore_wanted`(재개했는데 아직 복원이 성공하지 않음), `delete_finished_at`
    - `deployments`: `kind`에 `restore`, `external_build_id`(외부 빌드 ID)
    - `commands_kind_check`에 `retire`
    - 이름: `apps_name_key` 제약을 지우고 같은 이름의 부분 유일 인덱스 `UNIQUE (name) WHERE delete_finished_at IS NULL`을 만든다. 기존 `ErrAppNameTaken` 판정이 이 이름을 보므로 이름을 유지한다.
    - Down은 같은 이름의 행이 둘 이상이면 실패한다(이름을 다시 쓴 뒤에는 되돌릴 수 없다. 결정·메모 참고).
  - 이름 단위 잠금: 앱 만들기 두 경로(`CreateUserApp`, 토큰 API의 `CreateApp`)와 삭제 완료는 같은 트랜잭션에서 `pg_advisory_xact_lock`(앱 이름 해시)을 먼저 잡는다. 그 아래에서 예약을 검사한다: 같은 이름의 삭제가 끝난 앱 가운데 `delete_finished_at`이 7일 안이고 주인이 다른 행이 있으면 `ErrAppNameTaken`이다. 삭제 중인 앱은 부분 인덱스가 막는다.
  - 상한: `owner_id = $1 AND NOT (deleted_at IS NOT NULL AND offline_at IS NOT NULL)`로 센다. 삭제 중이어도 주소가 아직 응답하면 센다. 목록의 앱 수와 상한에 드는 앱 수를 따로 돌려준다.
  - 조회
    - `delete_finished_at IS NULL`인 앱만 본다: `AppByName`, `UpdateApp`, `UserAppByName`, `ListUserApps`. 큐의 `ClaimTurn`은 2번에서 같은 조건을 더한다.
    - 삭제를 요청한 앱(`deleted_at IS NOT NULL`)은 push 배포(`CreateAutoDeployments`)와 접근 확인에서 뺀다.
    - 사용자 앱 응답에 앱 ID, 상태(`active`·`taking_down`·`down`·`restoring`·`deleting`), 일시 중지 이유를 더한다.
  - 관리자 목록 `ListAllUserApps(page, limit, filter)`: `owner_id IS NOT NULL AND delete_finished_at IS NULL`. 주인 GitHub 계정을 붙이고, 목록과 전체 수를 한 스냅숏에서 읽는다(`ListUsers`와 같은 방식).
  - 파일: `internal/store/migrations/0017_app_removal.sql`, `internal/store/apps.go`, `internal/store/deployments.go`, `internal/store/*_test.go`
  - 확인: `make test PKG=./internal/store/`
    - 같은 이름의 동시 생성은 하나만 된다. 삭제 완료와 다른 주인의 생성이 동시에 일어나도 7일 예약이 지켜진다. 7일 뒤(시계 진행)에는 누구나 쓴다.
    - 상한은 주소가 응답하는 동안 빠지지 않는다.
    - 마이그레이션 위·아래, 이전 단계 데이터의 업그레이드(`migrate_upgrade_test.go`)
- [x] 2. **접수와 배포 차단(큐).**
  - 세 요청은 앱 ID로 받아 `lockAppRow`로 잠근 뒤 한 트랜잭션에서 처리한다. 잠근 뒤 사용자 앱인지, 삭제가 끝나지 않았는지를 확인한다. 그래서 같은 이름으로 다시 만든 앱에 옛 요청이 닿지 않고, 서버가 몇 대여도 앱별 순서가 하나다.
    - 일시 중지 `TakeDown(appID, reason, by, version)`
      - 삭제 중이면 `ErrDeleting`, `version`이 다르면 `ErrStale`이다.
      - `restore_wanted`를 끈다. 서비스 버전이 있으면 `restore_deployment_id`를 그 배포로 채운다. 없으면(복원이 끝나기 전에 다시 일시 중지) 기존 값을 둔다.
      - 대기 중인 배포는 `skipped`로 바꾼다. 빌드·시작 단계의 배포는 `canceled`로 바꾸고 `bumpGeneration`한다.
      - 전환을 허락했거나 `verifying`인 배포는 기록을 그대로 둔다. settle이 실제 결과로 확정한다.
    - 재개 `Restore(appID, version)`
      - 같은 검사 뒤 일시 중지 열과 `offline_at`을 비운다.
      - `restore_deployment_id`가 있으면 `restore_wanted`를 켜고 그 배포를 원본으로 하는 `restore` 배포를 대기시킨다. 없으면 배포를 만들지 않는다.
    - 삭제 `Delete(appID, ownerID)`
      - 주인이 아니면 `ErrNotFound`, 일시 중지한 앱이면 `ErrTakenDown`이다. 이미 삭제 중이면 바뀌는 것 없이 성공한다.
      - 배포는 일시 중지와 같은 규칙으로 끝내고, 접근 확인 요청을 지운다.
  - 배포 차단은 SQL 조건 하나(`deployable`: 일시 중지하지 않았고 삭제하지 않음)로 모은다.
    - 접수: `RequestDeployLatest`, `RequestRollback`, `ResumeAutoDeploy`, `RequestRedeploy`. 차단이면 `ErrTakenDown`·`ErrDeleting`이다.
    - push: 일시 중지한 앱의 push는 `skipped`(이유 "일시 중지한 앱")로만 남기고 `held_by_pause`는 남기지 않는다. 그래서 관리자가 재개해도 그때의 커밋이 배포되지 않는다.
    - 시작: `startNext`도 같은 조건을 본다. 일시 중지하거나 지운 앱에서는 `restore` 배포도 시작하지 않는다.
  - 차례 순서: 후보 SQL과 잠근 뒤의 판정 모두 settle → offline → work → check 순서다.
    - offline 차례: 일시 중지했거나 삭제했는데 할 일이 남은 앱.
      - 유지보수 명령 자리를 쓰고, 끝나면 일반 점검으로 넘어가지 않고 차례를 돌려준다.
      - 일시 중지한 앱은 `offline_at` 뒤에도 점검 주기마다 다시 고른다(4번의 다시 맞추기).
    - 일시 중지한 앱과 삭제 중인 앱은 기존 check에서 빼서 자동 재등록·재시작이 일어나지 않는다.
  - 서비스 버전을 적는 모든 경로(`Finish`, `FinishVerifying`)에서 복원 정보를 맞춘다.
    - 일시 중지한 앱이면 `restore_deployment_id`를 새로 서비스하게 된 배포로 고친다.
    - 일시 중지하지 않은 앱이면 `restore_wanted`를 끄고 `restore_deployment_id`를 비운다. 그래서 다시 일시 중지할 때 옛 원본이 남지 않고, 다른 배포(push·롤백)가 먼저 성공하면 복원 재시도가 멈춘다.
  - `restore`는 원본 이미지가 있을 때만 빌드하지 않는 기록으로 본다(`sqlNeedsBuild`에 더한다). 남길 이미지(`PrunePlan`)에 `restore_deployment_id`의 이미지를 더한다.
  - 파일: `internal/queue/requests.go`, `internal/queue/turn.go`, `internal/queue/queue.go`, `internal/queue/*_test.go`
  - 확인: `make test PKG=./internal/queue/`
    - 두 큐에서 일시 중지와 삭제를 동시에 넣으면 먼저 잠근 쪽만 결정되고 다른 쪽은 규칙대로 거절된다.
    - 성공한 일시 중지를 같은 `version`으로 다시 보내면 `ErrStale`이고 재개한 상태가 그대로다. 같은 이름으로 다시 만든 앱에 옛 ID의 삭제·일시 중지·재개가 닿지 않는다.
    - 일시 중지한 동안 네 가지 요청과 push가 배포를 시작하지 못하고, 재개한 뒤 그때의 push도 배포되지 않는다.
    - 전환을 허락한 배포는 일시 중지한 뒤에도 settle이 확정하고, 그다음 offline이 돈다.
    - 일시 중지 → 재개 → 새 배포 성공 → 다시 일시 중지 → 재개에서 새 배포가 복원된다. 재개 뒤 push가 먼저 성공하면 복원이 그 버전을 덮지 않는다.
- [x] 3. **`retire` 명령(에이전트·프록시·Docker).**
  - `protocol.KindRetire`, `RetirePayload{AppID, AppName, RemoveImages, DryRun, StopTimeouts}`, `RetireResult{Targets, Containers, Images, Networks}`. `NeedsGrant`에 더한다.
  - 에이전트는 다음 순서로 실행한다.
    1. 경로를 지울 때는 프록시 호출을 준비하고 exec 핸들을 보내 허락을 받는다.
    2. `RemoveImages`면 이 에이전트에서 같은 앱 ID로 진행 중인 작업(허락 전 이미지 pull 포함)을 취소하고 끝날 때까지 기다린다. 서버가 void로 바꾼 `delivered` 명령의 pull이 retire 뒤에 끝나 이미지를 남기지 않게 하려는 것이다.
    3. 프록시 경로를 지운다(`kamal-proxy remove <앱>`). 명령이 오류로 끝나면 서비스 목록을 다시 읽어, 그 앱이 없으면 성공으로 본다.
    4. 두 라벨(app-id, app)이 맞는 컨테이너를 모두 정지·삭제한다.
    5. `RemoveImages`면 같은 라벨의 이미지를 지운다. 앱 네트워크는 프록시를 그 네트워크에서만 분리한 뒤 지운다(Docker는 연결된 컨테이너가 있으면 네트워크를 지우지 않는다).
    6. 남은 경로·컨테이너를 다시 읽고, 삭제인 경우 이미지·네트워크도 결과에 담는다.
  - 같은 명령에 `DryRun`을 두어 지우지 않고 남은 것만 읽는다. 일시 중지한 앱의 다시 맞추기가 쓴다.
  - 인터페이스는 에이전트의 경계에 더한다. `agent.ProxyDriver`에 경로 삭제, `agent`의 컨테이너·이미지 경계에 라벨 단위 정리를 둔다. 배포 흐름의 `deploy.Proxy`·`deploy.Runtime`은 바꾸지 않는다.
  - 옛 에이전트는 이 명령을 모르므로 8번의 순서로 적용한다.
  - 파일: `internal/protocol/protocol.go`, `internal/queue/queue.go`, `internal/agent/agent.go`, `internal/agent/retire.go`, `internal/agent/retire_test.go`, `cmd/liftoff-agent/main.go`, `internal/kamalproxy/kamalproxy.go`, `internal/kamalproxy/*_test.go`, `internal/dockerrt/runtime.go`, `internal/dockerrt/*_test.go`, `internal/deploy/deploytest/fake.go`
  - 확인: `make test PKG='./internal/agent/ ./internal/kamalproxy/ ./internal/dockerrt/'`
    - 허락 기한이 지난 retire는 실행하지 않는다.
    - 이름이 같고 ID가 다른 앱의 컨테이너·이미지·네트워크는 남는다.
    - 경로가 이미 없거나 일부만 지워진 상태에서 다시 실행해도 성공한다.
    - 같은 앱의 pull이 진행 중일 때 삭제 retire를 받으면, pull이 끝나거나 취소된 뒤에 정리하고 이미지가 남지 않는다.
- [x] 4. **Runner의 offline 처리, 복원, 삭제 마무리.**
  - offline 차례에서는 다음 순서로 처리한다.
    1. 열린 switch·register·restart와 결과를 잃은 경로 삭제 호출은 기존 settle이 먼저 확정한다. 서비스 버전이 바뀌었으면 `restore_deployment_id`를 그 배포로 고친다. 이 값은 일시 중지 요청 때 한 번 채우고, 이후에는 settle로 서비스 버전이 바뀐 경우에만 고친다.
    2. 그 앱의 명령 가운데 끝나지 않은 것을 처리한다.
       - `pending`·`delivered`는 void로 한다. 허락 전에 시작한 이미지 pull은 삭제 retire가 에이전트에서 먼저 끝낸다(3번).
       - `started`(허락받고 결과가 없는 것)는 기다린다. 결과가 오거나 그 명령을 받은 에이전트 인스턴스가 바뀌면(재시작해 실행하던 프로세스가 없어짐) 끝난 것으로 본다. 같은 인스턴스가 살아 있는데 기한이 지나도 결과가 없으면 계속 기다리고 경보 로그를 남긴다. 늦게 실행될 수 있는 동안에는 정리를 마치지 않는다.
    3. `BeginOffline`이 세대를 확인하고 아직 일시 중지하거나 삭제할 앱이면 `serving_deployment_id`를 비운다. 그때만 `retire`를 보낸다. 일시 중지는 `RemoveImages=false`, 삭제는 `true`다.
    4. 경로와 컨테이너가 없으면 `MarkOffline`으로 처음 확인한 시각을 적는다. 삭제라면 이미지와 네트워크까지 없어야 다음으로 간다.
    5. 외부 빌드는 `external_build_id`로 중지를 요청한다. 일시 중지한 앱이면 다음 점검에서도 중지를 시도한다. 삭제면 종료를 확인한 뒤에만 이미지 저장소를 지운다(`ImageStore.RemoveRepository`, 비어 있지 않아도 지운다. 이미 없으면 성공으로 본다).
       - 레지스트리를 쓰지 않는 서버(에이전트 빌드)만 건너뛴다.
       - 그다음 이름 단위 잠금 아래에서 `delete_finished_at`을 적는다.
  - 실패하면 기존 `retry_after`로 미루고 다음 차례에 이어 한다. 서버나 에이전트가 재시작돼도 DB의 바라는 상태부터 다시 시작한다.
  - 일시 중지한 앱 다시 맞추기: `offline_at` 뒤에도 점검 주기마다 `retire DryRun`으로 남은 경로와 컨테이너를 라벨 단위로 읽는다. 남아 있으면 2~4를 다시 한다. 이때 `restore_deployment_id`는 덮어쓰지 않는다.
  - 복원
    - `restore` 배포는 원본 이미지로 컨테이너를 띄우고 전환한다. 승인·GitHub 확인(`Gate`)과 빌드를 건너뛰고, `StartChecked`에 확인한 ID를 넘긴다.
    - 시작 전에 이 앱의 `started` 명령(이전 retire 포함)이 끝날 때까지 기다린다. 그래서 늦게 끝난 retire가 복원한 컨테이너를 지우지 않는다.
    - 복원이 실패하면(시작·전환 실패, 에이전트 연결 끊김) `restore_wanted`가 켜져 있고 서비스 버전이 없을 때만 같은 원본으로 다시 대기시킨다.
      - 간격은 접근 확인과 같은 10초부터 두 배씩, 최대 5분이다.
      - 성공하거나, 다른 배포가 먼저 서비스되거나, 다시 일시 중지하거나 삭제하면 끝난다(2번).
      - 원본 이미지가 레지스트리에서 사라진 경우처럼 다시 해도 안 되는 실패는 재시도하지 않고, `restore_wanted`를 끈 뒤 실패로 남긴다. 그 뒤에는 다음 push부터 배포된다.
  - 외부 빌드: `deploy`에 선택 인터페이스(빌드 ID 알림, 중지, 종료 확인)를 더하고 `awsbuild`가 구현한다. 시작한 빌드 ID는 그 배포의 `external_build_id`로 적는다. 배포 흐름은 그대로이고, 구현이 없는 빌더는 이 단계를 건너뛴다.
  - 파일: `internal/queue/requests.go`, `internal/queue/removal_test.go`, `internal/store/migrations/0018_external_build_start.sql`, `internal/queue/offline.go`, `internal/queue/queue.go`, `internal/queue/turn.go`, `internal/remote/offline.go`, `internal/agent/agent.go`, `internal/protocol/protocol.go`, `internal/dockerrt/pull.go`, `internal/dockerrt/runtime.go`, `internal/remote/remote.go`, `internal/remote/runner.go`, `internal/remote/queue.go`, `internal/remote/*_test.go`, `internal/remote/*_db_test.go`, `internal/deploy/deploy.go`, `internal/awsbuild/awsbuild.go`, `internal/awsbuild/builder.go`, `internal/awsbuild/ecr.go`, `internal/awsbuild/*_test.go`
  - 확인: `make test PKG='./internal/remote/ ./internal/awsbuild/'`(`fakeAgent`에 retire와 장애 플래그를 더한다)
    - 빌드·pull·전환 중 일시 중지와 삭제, 허락 뒤 정지한 에이전트, 에이전트 재시작, 서버 교대(`TakeOverExpired`), retire·레지스트리·빌드 중지 실패 뒤 복구
    - 일시 중지한 앱에 경로나 컨테이너가 되살아나면 다시 지우고, 복원 원본은 그대로다. 점검이 일시 중지한 앱을 재시작·재등록하지 않는다.
    - 일시 중지하는 중에 재개하거나, 재개하고 바로 다시 일시 중지해도 마지막 요청대로 끝난다. 복원 중 VM 장애가 복구되면 복원이 끝난다. 승인 취소·접근 끊김 중에도 복원된다.
    - 삭제는 started 명령과 외부 빌드가 끝나기 전에 끝나지 않는다. 끝난 뒤 같은 이름의 새 앱에 옛 앱의 명령이 허락되지 않는다.
- [x] 5. **API.**
  - 관리자 API(`requireAdmin`)
    - `GET /api/admin/apps?filter=all|taken_down&page=&limit=`
    - `POST /api/admin/apps/{id}/takedown {reason, version}`
    - `POST /api/admin/apps/{id}/restore {version}`
  - 사용자 API
    - `DELETE /api/apps/{name}?id={id}`는 202와 바뀐 `App`을 돌려준다. 이름과 ID가 같은 앱을 가리키지 않으면 404다.
    - 새 `requireOwner`는 승인됐거나 승인이 취소된 사용자를 통과시킨다(관리자 규칙은 `EffectiveStatus` 그대로). `GET /api/apps`, `GET /api/apps/{name}`, `DELETE`가 이것을 쓴다. `POST /api/apps`는 `requireApproved` 그대로다.
  - 토큰 API는 차단 오류를 409 `app_taken_down`·`app_deleting`으로 답한다. 삭제가 끝난 앱은 404다. `GET /apps/{name}`은 앱 ID를 돌려주며, PATCH와 네 배포 요청에 선택으로 보낸 `?id=`가 다른 앱을 가리키면 404 `app_not_found`다.
  - 기능 스위치 `LIFTOFF_APP_REMOVAL_ENABLED`(기본 꺼짐): 꺼져 있으면 세 변경 API는 404다. 모든 서버·에이전트를 바꾼 뒤 켠다(8번).
  - 일시 중지 이유는 앞뒤 공백을 지운다. 비었거나 길이 상한을 넘으면 400 `invalid_reason`이다. 상한은 유니코드 문자 512개다.
  - 파일: `internal/api/adminapps.go`, `internal/api/adminapps_test.go`, `internal/api/userapps.go`, `internal/api/userapps_test.go`, `internal/api/session.go`, `internal/api/api.go`, `internal/api/actions.go`, `internal/api/apps.go`, `internal/api/apps_test.go`, `internal/api/api_test.go`, `internal/store/apps.go`, `internal/queue/requests.go`, `docs/operations.md`, `cmd/liftoff-server/main.go`
  - 확인: `make test PKG=./internal/api/`
    - 아래 `API 계약`의 상태별 시험
    - 같은 DB를 쓰는 서버 두 개로 기준 7·8·12~15·18·20·22·24
    - 사용자 두 명·관리자·승인 취소 사용자
    - 다시 만든 같은 이름 앱에 옛 요청을 재전송
    - 새 오류 경로의 응답·로그·배포 기록에 시험용 비밀값이 없는지 검사
- [x] 6. **화면.**
  - 관리 화면 `/admin/apps`(lazy)를 관리자 탭의 `Users` 옆에 더한다.
    - "전체"·"일시 중지한 앱" 탭, 표와 `Pagination`(`Users.tsx`와 같은 구성)
    - 열: 앱 이름과 주소, 주인 GitHub 계정, 저장소·브랜치, 서비스 여부, 상태(일시 중지·삭제 중)
    - 일시 중지는 `Dialog`에 이유 `TextArea`를 두고, 재개는 `AlertDialog`로 한 번 더 묻는다. 409는 "이미 변경되어 목록을 새로고침했습니다"로 안내한다.
  - 내 앱(`Home`)
    - 카드에 상태를 더한다: 일시 중지하는 중, 일시 중지한 앱(이유 배너), 재개하는 중, 삭제 중.
    - 카드 메뉴에 "앱 삭제"를 둔다. `Dialog`에서 앱 이름을 그대로 입력해야 삭제 버튼이 켜진다. 일시 중지한 앱은 메뉴 대신 "관리자가 재개해야 삭제할 수 있습니다" 안내를 둔다.
    - 가져오기 버튼과 상한 표시는 상한에 드는 앱 수를 따른다.
    - 진행 중인 배포나 상태(`taking_down`, `restoring`, `deleting`)가 있으면 5초마다 다시 읽는다.
  - 승인 취소 사용자: `Root`가 `Waiting` 대신 `Home`을 보이고, 조회와 삭제만 할 수 있다.
    - 위에 "승인이 취소되어 새 앱을 만들거나 배포할 수 없습니다. 서비스 중인 앱은 계속 응답합니다." 배너를 두고, 가져오기 버튼은 없다.
    - 승인 대기 사용자는 지금처럼 `Waiting`이다. `Waiting`의 승인 취소 안내는 쓰이지 않게 되므로 지운다. `AppFrame`의 탭 조건도 같이 바꾼다.
  - 문구는 화면 문구 기준(한국 유명 서비스의 어투, 클라우드 한국어 콘솔의 용어)으로 정한다. 앱을 멈추고 되살리는 동작은 "일시 중지·재개"로 쓴다(사용자 결정, 2026-12-20. AWS App Runner 한국어 콘솔과 같은 표현).
  - 파일: `web/src/screens/AdminApps.tsx`, `web/src/screens/AdminApps.module.css`, `web/src/screens/adminAppsQueries.ts`, `web/src/screens/usePager.tsx`, `web/src/screens/Users.tsx`, `web/src/components/AppStatus.tsx`, `web/src/components/FormDialog.tsx`, `web/src/components/FormDialog.module.css`, `web/src/screens/DeleteAppDialog.tsx`, `web/vite.config.ts`, `web/src/screens/Home.tsx`, `web/src/screens/Home.module.css`, `web/src/screens/Root.tsx`, `web/src/screens/Waiting.tsx`, `web/src/components/AppFrame.tsx`, `web/src/App.tsx`, `web/src/api.ts`, `web/src/queries.ts`, `web/src/test/server.ts`, `web/src/App.test.tsx`
  - 확인: `make web-check`, 1440px·390px·320px의 라이트·다크 캡처
    - 관리자 외 접근, 일시 중지 이유 필수, 409 안내
    - 이름을 입력하기 전에는 삭제 버튼이 꺼져 있음, 일시 중지한 앱의 삭제 안내
    - 승인 취소 사용자의 목록과 삭제, 상태별 다시 읽기
- [x] 7. **e2e.**
  - `test/e2e/removal_test.go`(실제 Docker와 kamal-proxy)
    - 일시 중지 전 커밋 응답 → 일시 중지 뒤 주소 404, 컨테이너 없음 → 일시 중지한 동안 push → 재개 뒤 같은 커밋 응답
    - 일시 중지한 동안 에이전트를 재시작하고 옛 경로를 `kamal-proxy deploy`로 되살려도 다시 지워진다.
    - 삭제 뒤 주소 404, 컨테이너·이미지·앱 네트워크 없음, 프록시는 다른 앱 네트워크에 그대로 연결돼 있음. 같은 주인이 같은 이름으로 다시 만든 앱이 새 커밋으로 응답한다.
    - 위 과정 내내 같은 VM의 다른 앱이 계속 응답한다.
  - 파일: `test/e2e/removal_test.go`, `test/e2e/system_test.go`
  - 확인: `make e2e RUN='TestRemoval'`, `go vet -tags e2e ./test/e2e/`
- [x] 8. **문서, 실제 확인, 리뷰, 운영 적용.**
  - 문서
    - `docs/design.md`: 일시 중지·삭제는 바라는 상태를 DB에 두고 Runner가 맞춘다. 앱 행은 지우지 않고, 이름은 삭제가 끝난 뒤 7일 동안 같은 주인만 쓴다. 복원은 Gate를 거치지 않는다. 미결 사항의 "허락 뒤 에이전트가 멈춘 경우"에 삭제는 기다리고 일시 중지한 앱은 다시 맞춘다는 것을 더한다.
    - `docs/operations.md`: 적용 순서와 기능 스위치, 처음 쓴 뒤의 되돌리기 범위, 오래 멈춘 삭제를 찾는 방법
  - 새 세션의 코드 리뷰(`pr-review`)를 받고 PR을 올린다.
  - 운영 적용은 머지 뒤에 하고, apply와 공개는 사용자 승인을 받는다.
    1. `liftoff-infra` 첫 PR과 apply: 서버 역할에 `ecr:DeleteRepository`를 더한다.
    2. 에이전트 이미지 → 서버 이미지(스위치 꺼짐) 순서로 적용한다.
    3. 모든 서버와 에이전트가 새 이미지인지 확인한 뒤 `liftoff-infra` 둘째 PR과 apply로 `LIFTOFF_APP_REMOVAL_ENABLED=true`를 켠다.
    4. 화면을 공개한다(스위치보다 먼저 공개하면 그 사이 버튼이 404를 낸다).
    5. 운영 주소에서 운영팀 계정의 시험 앱으로 확인한다: 일시 중지 → 일시 중지한 동안 push → 재개(이전 커밋 응답) → 삭제 → 주소 404, 컨테이너 없음, ECR 저장소 없음.
    6. 전체 시험과 운영 확인 뒤 `check-spec`을 돌리고, 통과하면 `intent/user-onboarding.md`의 5단위를 `완료`로 바꾼다.
  - 파일: `docs/design.md`, `docs/operations.md`, `intent/user-onboarding.md`, `plan/user-onboarding-5-app-removal.md`, `liftoff-infra/app-runtime/aws/server_access.tf`, `liftoff-infra/control-plane/gcp/cloud-init.yaml`, `liftoff-infra/docs/`
  - 확인: `make test`, `make lint`, `make web-check`, `make e2e` 전체, 위의 운영 확인, `check-spec`

## 테스트
| 완료 기준 | 확인 |
|---|---|
| 1~3 관리자 목록·권한 | `internal/api/adminapps_test.go`, `internal/store/apps_test.go`, `web/src/App.test.tsx` |
| 4 이유 필수 | `internal/api/adminapps_test.go`, `web/src/App.test.tsx` |
| 5~6, 9, 11 주소·컨테이너·다른 앱·복원 | `test/e2e/removal_test.go`, `internal/remote/*_db_test.go` |
| 7~8, 12 일시 중지한 동안·재개한 뒤 배포 차단 | `internal/queue/removal_test.go`, `internal/remote/runner_db_test.go`, `internal/api/adminapps_test.go`(토큰 API, 서버 두 개) |
| 10, 25, 26 주인 화면·삭제 안내·승인 취소 주인 | `web/src/App.test.tsx`, `internal/api/userapps_test.go` |
| 13~14 순서·재전송 | `internal/queue/removal_test.go`(두 큐), `internal/api/adminapps_test.go`·`internal/api/userapps_test.go`(서버 두 개, 다시 만든 앱) |
| 15, 20 에이전트 정지·장애 뒤 마무리 | `internal/remote/*_db_test.go`, `internal/awsbuild/*_test.go` |
| 16~17, 21 삭제 확인·남의 앱·삭제 중 표시 | `web/src/App.test.tsx`, `internal/api/userapps_test.go` |
| 18~19, 24 배포·빌드 중지, 정리, 이름 재사용 격리 | `internal/remote/*_db_test.go`, `internal/agent/retire_test.go`, `internal/awsbuild/*_test.go`, `test/e2e/removal_test.go` |
| 22~23 상한·7일 이름 예약 | `internal/store/apps_test.go`, `internal/api/userapps_test.go` |
| 27 비밀 노출 없음 | 5번의 새 오류 경로 검사와 기존 검사 |
| 회귀 | `make test`, `make e2e`, `make web-check` |
| 28 운영 확인 | 8번 |

## 결정·메모
- 경로 삭제도 전환처럼 실행 전에 Docker exec 핸들을 허락과 함께 기록한다. 결과가 불명확하거나 에이전트가 바뀌면 기존 settle이 핸들로 종료를 확인한 뒤에만 복원·재정리·이름 해제를 진행한다. 같은 에이전트가 실행 중이면 컨테이너 정리까지 기다린다.
- 토큰 API의 설정 변경과 네 배포 요청은 이름에 선택적으로 `?id=`를 붙인다(사용자 결정, 2026-12-20). 조회에서 받은 앱 ID를 보내면 변경 트랜잭션에서 이름과 ID가 모두 일치해야 한다. 생략하면 기존처럼 이름으로 가리킨다. 사용자 삭제는 계속 ID가 필수다.
- 일시 중지·삭제의 취소 경계는 전환 실행 허락이다. 폴링에서 실행 중인 빌드 가운데 배포가 진행 중이 아닌 것(취소, 무응답·서버 교대로 실패 확정)을 반복해서 알린다. 이 조회가 실패해도 폴링은 받은 명령을 돌려준다. 같은 인스턴스의 started 명령은 종료 결과를 기다리며, 에이전트는 서버가 일시 오류에서 회복할 때까지 결과를 다시 보낸다. 수신은 명령 ID별로 멱등이고 에이전트 종료 때만 전송 유예를 제한한다. 첫 허락 응답을 잃은 뒤 거절되면 실행하지 않았다고 보고한다.
- 일시 중지·삭제는 상태를 DB에 적고, 그 앱의 차례를 잡은 Runner가 실제 상태를 맞춘다(Kubernetes 컨트롤러처럼 바라는 상태를 맞추는 방식). 요청 핸들러는 에이전트를 부르지 않으므로, 서버가 멈춰도 다른 서버가 이어 한다.
- 앱 행은 지우지 않는다. 배포·명령 기록이 앱을 참조하고, 감사 기록도 남는다. 대신 이름 유일성을 삭제가 끝나지 않은 앱의 부분 인덱스로 바꾸고, 예약 검사와 삭제 완료는 이름 단위 잠금으로 순서를 맞춘다.
- 삭제한 이름은 삭제가 끝난 뒤 7일 동안 같은 주인만 쓴다(사용자 결정, 2026-12-20). 다른 주인이 삭제한 주소를 가져가지 못하게 막는 방법은 서비스마다 다르다(Azure는 이름 예약, Heroku·GitLab Pages는 고유 주소, S3는 경고만). 기간은 일반 관례가 없어 제품 결정으로 정했다. 30일은 길다고 봤고, 주말이나 휴가 중에 실수로 지운 주인이 되찾을 시간을 주려고 1일 대신 7일로 했다.
- 변경 요청은 불변 앱 ID로 받는다. 일시 중지·재개는 `version`도 받아, 화면이 본 상태와 다르면 409다(조건부 요청 방식). 그래서 응답을 잃고 다시 보낸 요청이 그 뒤의 재개나 같은 이름으로 다시 만든 앱을 바꾸지 않는다.
- 상한은 삭제를 요청한 순간이 아니라 주소가 응답하지 않게 된 뒤에 빠진다. 에이전트가 끊긴 동안 생성과 삭제를 반복해 응답하는 앱이 상한을 넘지 않게 하려는 것이다.
- 재개하면 일시 중지 전에 서비스하던 버전을 그 이미지로 다시 띄운다(AWS App Runner의 재개와 같음). 일시 중지한 동안의 push는 배포하지 않는다. 복원은 새 버전이 아니므로 승인·GitHub 확인과 빌드를 거치지 않는다. 4단위의 "서비스 중이던 앱은 승인 취소·접근 끊김에도 계속 응답"과 같은 원칙이다. 일시 실패로 복원을 잃지 않게 `restore_wanted`를 둔다.
- 일시 중지한 앱은 컨테이너를 지우고 이미지는 남긴다. 멈춘 컨테이너를 남기면 기존 sweep과 자동 재시작의 대상이 되어 규칙이 복잡해진다.
- 전환을 허락했거나 확인 중인 배포는 취소하지 않고 settle이 확정한 뒤 일시 중지한다. 기존 롤백이 이런 배포를 거절하는 이유와 같다. 결과를 모른 채 취소하면 서비스 버전을 잃는다.
- 허락받은 에이전트 명령이 끝나면 드레인 유예나 외부 빌드를 기다리지 않고 retire로 경로와 컨테이너를 지운다. 삭제 시 외부 빌드의 종료 확인은 레지스트리 저장소 삭제와 이름 해제에만 필요하다. 같은 에이전트 인스턴스의 명령이 결과 없이 남아 있으면, 이름을 풀지 않고 기다리면서 경보 로그를 남긴다. 프록시 서비스 이름이 앱 이름이라, 늦게 실행된 옛 명령이 같은 이름의 새 앱을 건드리지 않게 하려는 것이다. 레지스트리는 저장소째 지운다(저장소 이름에 앱 ID가 들어 있다).
- 기능 스위치로 변경 API를 늦게 연다. 옛 서버가 남아 있으면 일시 중지한 앱의 push를 받거나 점검으로 다시 살릴 수 있기 때문이다. 마이그레이션은 열 추가와 인덱스 교체라서, 스위치를 켜기 전에는 서버를 이전 이미지로 되돌려도 된다. 켜고 나서 같은 이름을 다시 쓴 뒤에는 Down이 실패하므로, 고칠 때는 앞으로 고쳐 배포한다.
- 승인이 취소된 주인은 조회와 삭제만 할 수 있다(spec 요구 6). 승인 대기 사용자는 앱이 없으므로 화면을 바꾸지 않는다.
- 복원 원본은 서비스 버전을 적는 경로에서 함께 맞춘다. 일시 중지한 동안 settle이나 Runner가 끝낸 배포가 원본이 되고, 일시 중지하지 않은 상태에서 다른 배포가 서비스되면 복원 정보를 지운다.
- 배포 중인 앱은 허락받은 명령이 끝날 때까지 기다리므로 늦게 일시 중지된다. 명령의 실행 시간 외에도 에이전트 재연결과 결과 재전송, 프록시 호출 확정이 필요해 최대 지연을 보장하지 않는다. 정리를 마치지 못하면 연달아 미룬 횟수(`0020`의 `removal_attempts`)마다 간격을 두 배로 늘려 최대 5분까지 미루고, 정리를 마치거나 새 요청을 받으면 처음부터 센다(Kubernetes 작업 큐처럼 항목별 실패 횟수로 정한다). 허락 뒤 실패한 retire를 닫는 확정 차례와 종료 신호로 끊긴 차례는 횟수를 바꾸지 않는다. 남은 경로·컨테이너·이미지·네트워크는 그 경고 로그에 적는다. 삭제 완료 시 해당 앱의 종료된 유지보수 명령도 지운다.
- 5번 구현에서 정한 것
  - 일시 중지 이유는 1~512자로 제한한다(사용자 결정, 2026-12-20). 확인한 사례는 Discord 감사 로그 512자와 Twitch 차단 사유 500자뿐이고, GitHub·GitLab·Mastodon은 상한을 문서에 두지 않는다. 공백을 다듬고 PostgreSQL text에 넣을 수 없는 NUL도 거절한다.
  - 토큰 API 변경 요청의 ID 불일치는 사용자 삭제와 같은 오류 응답을 쓴다. 변경 직후 삭제가 끝나도 같은 ID로 응답하도록 삭제 접수 뒤에도 `AdminAppByID`를 쓰고 주인에게는 사용자 표시 필드만 보낸다.
- 1번 구현에서 정한 것
  - 이름 예약 검사가 앱을 만들 때마다 같은 이름의 삭제가 끝난 앱을 찾으므로 인덱스 `apps_deleted_name_idx (name) WHERE delete_finished_at IS NOT NULL`을 더했다.
  - 상한에 드는 앱 수는 `UserApp.CountsTowardLimit`로 앱마다 돌려준다. `ListUserApps`의 모양을 바꾸지 않고, API(5번)가 이 값을 세어 `count`로 답한다.
  - 일시 중지한 앱의 push를 건너뜀으로 남기는 것은 `CreateAutoDeployments`(store)에 있어서 1번에서 함께 했다. 이유는 `failure_reason`에 `the app is taken down`으로 적는다.
  - Down은 대기 중인 `restore` 기록을 건너뜀으로, 나머지 `restore` 기록의 종류를 `redeploy`로 바꾼 뒤 제약을 되돌린다(이전 코드는 `restore`를 모른다).
- 2번 구현에서 정한 것
  - 이미 일시 중지한 앱을 지금 `version`으로 또 일시 중지하면 `ErrTakenDown`, 일시 중지하지 않은 앱을 재개하면 `ErrStale`이다. 둘 다 요청이 본 상태와 지금 상태가 다른 경우다.
  - `serving_deployment_id`는 retire가 성공한 뒤가 아니라 retire를 보내기 직전에 비운다(`BeginOffline`). 결과를 받기 전에 서버가 멈추면 지워진 컨테이너가 서비스 중으로 남고, 그 상태에서 재개하면 복원 재시도 조건(서비스 버전 없음)이 맞지 않기 때문이다. 재개할 때 다시 띄울 기록은 일시 중지 접수 때 `restore_deployment_id`에 따로 적어 둔다. 지운 것을 확인하면 `MarkOffline`이 `offline_at`만 적는다.
  - 서비스 버전을 적는 경로(`serve`)는 일시 중지하지 않은 앱이면 대기 중인 `restore` 기록도 건너뜀으로 바꾼다. 전환을 허락한 채 일시 중지했다 재개한 배포가 성공한 뒤 복원이 그 버전을 덮지 않게 하려는 것이다. 일시 중지한 앱이면 `offline_at`을 비워 다시 일시 중지하게 한다.
  - 일시 중지·삭제로 건너뛰거나 취소한 기록에는 이유(`the app is taken down`, `the app is being deleted`)를 `failure_reason`에 적는다. 세 접수는 `retry_after`를 비워 바로 차례를 잡게 한다.
  - offline 차례에서 Runner가 쓰는 기록 메서드(`Removal`, `BeginOffline`, `MarkOffline`, `FinishDelete`)도 큐에 있어 2번에서 함께 만들었다. 삭제 완료는 이름 잠금, 앱 행 잠금 순서로 잡는다.
  - 복원이 실패했을 때 다시 대기시키는 것은 4번에서 한다.
- 3번 구현에서 정한 것
  - `kamal-proxy remove`는 없는 서비스에 `Error: service not found`와 종료 코드 1로 답한다(고정한 이미지 v0.10.4에서 직접 실행해 확인, 2026-12-20). 구현은 이 문구에 기대지 않고, 오류로 끝나면 서비스 목록을 다시 읽어 그 앱이 없을 때만 성공으로 본다. 실제 프록시로는 7번 e2e가 한 번 더 확인한다.
  - `retire`는 허락을 물은 때부터 5초(`grantWindow`) 안에 지우기를 시작하지 못하면 아무것도 지우지 않고 실패로 답한다. 시작한 뒤에는 끝까지 한다(4번에서 서버가 같은 에이전트의 `started` 명령이 끝나기를 기다린다). `DryRun`도 허락을 받는다(허락은 명령 종류 단위다).
  - 지우기를 시작한 뒤의 오류는 실패가 아니라 결과 모름(`unknown`)으로 알린다. 일부만 지워졌을 수 있어서다. 서버는 경로 삭제 호출이 끝났는지 확인한 후 다시 보내고, 이미 없는 것은 지운 것으로 본다.
  - 같은 앱의 다른 명령을 멈추는 것은 내용에 앱 ID가 있는 명령(build, start, sweep, prune, retire)만 한다. 전환·등록·삭제·재시작·조회 명령은 앱 ID를 싣지 않고, 허락을 받은 뒤에만 무언가를 바꾸므로 서버의 무효 처리로 막힌다. 실행 자리를 기다리는 명령도 멈춘다.
  - 이미지는 기존 정리(prune)와 같은 규칙으로 지운다: 컨테이너가 쓰는 이미지와 Liftoff가 붙이지 않은 태그가 있는 이미지는 지우지 않는다. 외부 태그가 있어도 앱 라벨이 맞으면 남은 이미지로 보고해 삭제를 완료하지 않는다. 일시 중지와 그 점검은 경로·컨테이너만 조회한다.
  - 라벨 단위 정리는 새 경계 `agent.AppResources`(이미지·네트워크 지우기와 읽기)에 두고 `dockerrt.Runtime`이 구현한다. 이 경계가 없는 에이전트는 삭제 retire에 실패로 답한다.
- 4번 구현에서 정한 것
  - 외부 빌드 시작 전에 `0018`의 `external_build_until`에 기한을 적는다. 서버가 시작 응답을 받기 전에 죽으면 ID를 모르므로 시작 재시도·대기·실행 한도가 모두 지날 때까지 기다린다. ID를 받아도 기한은 유지한다. 종료·해당 ID의 부재가 확인되거나 기한이 지나면 더 기다리지 않는다. 저장소 준비 기한에는 예약 시간도 포함한다. 서버는 이미 같은 빌더를 Images에도 연결해 두어 main 수정이 필요 없었다.
  - 복원 실패와 재접수는 Finish·FinishVerifying 트랜잭션에서 함께 한다. 복원은 Gate를 건너뛰므로 check_attempts로 재시도 횟수를 센다. 앱 전체를 미루면 다음 push도 밀리므로 `0018`의 `deployments.restore_after`로 복원만 미룬다. 롤백이 복원을 취소하면 롤백 뒤에 복원을 남겨 롤백에 실패해도 이어간다.
  - 원본 이미지가 없으면 에이전트가 StartResult.image_missing으로 알린다. Runner는 오류 문자열을 해석하지 않는다. 레지스트리의 명확한 이미지 부재만 영구 실패로 분류한다. 정리 결과가 Clean이 아니면 경고를 남기고 이름을 계속 잡아 둔다.
- 6번(화면) 구현 메모
  - 관리자 메뉴는 `User Apps`(제목 "사용자 앱")다. 기존 `Apps`·`Users`처럼 영어 메뉴와 한글 제목을 짝지었다.
  - 행 단추는 일시 중지하는 중·일시 중지한 앱이면 `재개`, 서비스 중·재개하는 중이면 `일시 중지`, 삭제 중이면 없다(일시 중지하는 중에 재개하거나 재개하는 중에 일시 중지해도 마지막 요청대로 끝난다는 4번에 맞춤). 주인 화면의 삭제 메뉴는 서비스 중·재개하는 중에만 있다(서버 `Delete`가 일시 중지한 앱만 거절).
  - 앱 `id`는 숫자(`apps.id`는 `int64`)로 보고 `?id=`·`/{id}/`에 그대로 쓴다. 이유는 입력칸 안내에 512자 상한을 적고, 서버의 `invalid_reason`은 입력칸 오류("이유를 512자 이내로 적어 주세요.")로 보인다.
  - 이유 입력·이름 입력 대화상자는 `FormDialog`(`Dialog` + 바깥 클릭으로 닫히지 않는 `purpose="form"`), 관리 목록의 페이지 이동은 `Users`와 같아서 `usePager`로 빼 두 화면이 쓴다.
  - 변경 응답을 목록 캐시에 반영하기 전에 진행 중인 목록 조회를 멈춘다(TanStack Query의 낙관적 갱신 방식). 삭제가 접수되면 초점은 화면 제목으로 옮기고 접수 알림 토스트를 띄운다(WCAG 4.1.3 상태 메시지).
  - 삭제 대화상자(`DeleteAppDialog`)는 처음 열 때 받는다. 처음부터 담으면 첫 묶음이 89kB 늘어서다. 그래도 `MoreMenu` 등으로 첫 묶음이 3.5kB 늘어 경고 한도를 1100kB에서 1120kB로 올렸다(`vite.config.ts`).
  - 바뀐 앱을 돌려주는 변경 응답(삭제 202, 일시 중지·재개 200)은 버리지 않고 목록 캐시의 같은 ID에 먼저 반영한 뒤 목록을 다시 읽는다(`replaceApp`). 뒤이은 조회가 실패해도 삭제 메뉴가 남지 않고, 처리 중 상태라 5초 재조회가 이어진다. 거절(404·409) 토스트는 조회가 성공하기 전이라 목록을 새로고침했다고 말하지 않는다.
  - 삭제가 접수되면 메뉴와 카드가 사라지므로 초점을 화면 제목(`h1`)으로 옮긴다(WAI-ARIA APG dialog: 돌려줄 요소가 없으면 논리적인 다른 요소). `Home`의 `titleRef`는 `RefObject`로 받는다.
  - 승인 취소·일시 중지·삭제 중인 앱은 접근이 끊겨도 다시 연결로 배포가 시작되지 않으므로, 접근 끊김 안내에 "다음 push부터 배포합니다"와 다시 연결 버튼을 두지 않고 끊긴 사실과 이유만 알린다.
- 에이전트가 취소된 배포의 빌드를 폴링으로 멈추게 되어(삭제·일시 중지가 빌드 자리를 오래 잡지 않게), 롤백이 취소한 빌드도 끝까지 돌지 않는다. e2e `TestRollbackCancelsHeldBuild`·`TestIsolationImageRetention`은 "취소된 빌드가 이미지를 만든다"는 구현을 기대해 PR #60 뒤 실패했다. 명세(롤백 기준 11: 컨테이너가 남지 않음, 격리 기준 13: 늦게 끝난 빌드의 이미지도 남지 않음)의 결과만 보도록 고쳐, 빌드를 멈추든 끝까지 돌리든 통과한다.
- 운영 확인(2026-12-21): `liftoff-sample-app`을 일시 중지하자 주소가 404가 되고 컨테이너가 지워졌다. 중지 중 push(`7fb047a`)는 `skipped`로만 남았다. 재개하자 중지 전 배포(42번, `5d2a879`)를 원본으로 한 `restore` 배포가 성공해 v6이 다시 응답했다. 삭제는 운영 시험용 앱 app-a·app-b의 정리로 확인했다(주소 404, 컨테이너·이미지·앱 네트워크 없음, ECR 저장소 삭제, `delete_finished_at` 기록). 화면의 삭제 버튼은 운영에서 따로 누르지 않고 `TestRemoval` e2e로 갈음했다(사용자 동의).

### API 계약
| 요청 | 성공 응답 |
|---|---|
| `GET /api/admin/apps?filter=&page=&limit=` | `{apps: [AdminApp], total}` |
| `POST /api/admin/apps/{id}/takedown` `{reason, version}` | 200 `AdminApp` |
| `POST /api/admin/apps/{id}/restore` `{version}` | 200 `AdminApp` |
| `DELETE /api/apps/{name}?id={id}` | 202 `App` |
| `GET /api/apps` | `{apps: [App], count, limit}`(`count`는 상한에 드는 앱 수) |

- `App`에 `id`, `state`(`active`·`taking_down`·`down`·`restoring`·`deleting`), `takedown: {reason, at} | null`을 더한다.
- `AdminApp`은 `App`의 표시 필드에 `owner: {id, login}`, `version`, `takedown: {reason, at, by_login} | null`을 더한 것이다.

| 상태 | `error.code` |
|---|---|
| 400 | `invalid_reason` |
| 401 / 403 | `not_logged_in` / `approval_required`, `admin_required` |
| 404 | `app_not_found` |
| 409 | `app_taken_down`, `app_deleting`, `app_changed`(version 불일치), `name_taken`(예약 포함) |
