상위: `spec/user-onboarding-4-app-deploy.md`

# user-onboarding-4-app-deploy

> 이후 바뀜: 비공개 저장소도 배포한다(→ `spec/user-onboarding-7-private-repo.md`).

> 이후 바뀜: 만들면 첫 배포의 상세로 간다(2026-12-25 사용자 결정 → spec의 완료 기준 8).

## Context
3단위까지 승인된 사용자는 저장소와 브랜치를 고를 수만 있다. 이번 단위에서는 고른 저장소로 앱을 만들고, GitHub App 웹훅으로 push를 받아 자동 배포한다. 첫 화면에서는 내 앱의 주소와 배포 결과를 본다.
- 배포 흐름은 그대로 쓰고 앱 주인, App 웹훅, 빌드 직전 확인을 더한다.
- 토큰으로 등록한 앱과 토큰 API, 기존 웹훅은 그대로 둔다.

## 바뀌는 파일
경로 앞에 `liftoff-infra/`가 없으면 `liftoff`의 파일이다.

서버
- `internal/github/app.go`, `internal/github/app_test.go`(새 파일) — GitHub App으로 인증하는 호출과 기존 설치 확인
- `internal/github/repositories.go`, `internal/github/repositories_test.go` — 사용자 토큰으로 하는 조회 추가와 POST 도우미, 응답 상태 검사와 토큰 발급 거절 구분
- `internal/webhook/webhook.go`, `internal/webhook/webhook_test.go` — push의 저장소·설치 ID, 설치 이벤트 읽기
- `internal/store/migrations/0014_user_apps.sql`(새 파일, 접근 확인 재시도 횟수 포함)
- `internal/store/apps.go`, `internal/store/deployments.go`, `internal/store/users.go`, `internal/store/*_test.go`
- `internal/appaccess/`(새 패키지) — 저장소 접근 확인. 빌드 전 확인과 알림 뒤 다시 확인이 함께 쓴다.
- `internal/queue/turn.go`, `internal/queue/queue.go`, `internal/queue/*_test.go` — 대기 중인 다음 배포와 종류를 시작하지 않고 읽기, 그 배포를 커밋 고정·건너뜀·실패로 끝내기, 재시도와 차례 반납
- `internal/remote/runner.go`, `internal/remote/runner_test.go` — `Runner.Gate`(nil이면 통과)
- `internal/api/userapps.go`, `internal/api/userapps_test.go`(새 파일) — 사용자 앱 API와 상태 코드 시험
- `internal/api/appwebhook.go`, `internal/api/appwebhook_test.go`(새 파일) — App 웹훅
- `internal/api/api.go`, `internal/api/users.go`, `internal/api/session.go`, `internal/api/webhook.go`, `internal/api/repositories.go`
- `internal/deploy/deploy.go`, `internal/dockerrt/runtime.go`, `internal/dockerrt/*_test.go` — 컨테이너에 `PORT` 전달
- `cmd/liftoff-server/main.go`, `cmd/liftoff-server/login.go`, `cmd/liftoff-server/login_test.go` — 새 설정
- `Dockerfile` — CVE 수정(`f0708c7`, 이미 커밋함)

e2e
- `test/e2e/testdata/sampleapp/main.go` — `PORT`가 있으면 그 포트에서 듣고, `/`를 `/login`으로 보낼 수 있다
- `test/e2e/e2e_test.go`, `test/e2e/system_test.go`
- `test/e2e/userapps_test.go`(새 파일)

화면
- `web/src/screens/NewApp.tsx`, `web/src/screens/NewApp.module.css` — 만들기 폼
- `web/src/githubSource.ts`(새 파일) — 처음 보일 계정 고르기와 미리 불러오기
- `web/src/screens/Home.tsx`, `web/src/screens/Home.module.css` — 앱 목록
- `web/src/screens/Waiting.tsx` — 승인 취소 안내 한 줄
- `web/src/api.ts`, `web/src/queries.ts`, `web/src/test/server.ts`, `web/src/App.test.tsx`

문서
- `docs/operations.md`, `docs/design.md`, `intent/user-onboarding.md`, `plan/user-onboarding-4-app-deploy.md`

`liftoff-infra`(별도 PR)
- `liftoff-infra/control-plane/gcp/secrets.tf`, `liftoff-infra/control-plane/gcp/cloud-init.yaml`, `liftoff-infra/control-plane/gcp/iam.tf`, `liftoff-infra/control-plane/gcp/ops.auto.tfvars`, `liftoff-infra/app-runtime/aws/ops.auto.tfvars`, `liftoff-infra/docs/`, `liftoff-infra/README.md`

## 작업 순서
먼저 `make dev-up`으로 시험 환경을 띄운다. `make e2e`는 한 번에 하나만 돌린다.

- [x] 1. **스키마와 저장.**
  - 마이그레이션 `0014_user_apps.sql`
    - `apps`에 열을 더한다:
      - 앱 주인과 저장소: `owner_id`(users 참조, 토큰으로 등록한 앱은 NULL), `github_repo_id`, `github_installation_id`, `repo_full_name`
      - 접근 상태: `access_lost_reason`(NULL이면 정상), `access_checked_at`(결과를 낸 확인의 시작 시각)
      - 다시 확인 요청: `access_check_requested_at`, `access_check_after`(재시도 시각), `access_check_lease_until`
      - 색인: `(github_repo_id, branch)`, `(owner_id)`
    - `deployments`에 `check_attempts`를 더한다.
  - 앱 만들기 `CreateUserApp`는 트랜잭션 하나로 한다.
    - 주인 행을 `FOR UPDATE`로 잠그고 앱 수를 센다. 상한 이상이면 `ErrAppLimit`다.
    - 앱과 첫 배포(`deploy_latest`)를 넣는다. 이름이 겹치면 지금처럼 UNIQUE 위반을 `ErrNameTaken`으로 바꾼다.
  - 앱 조회 `ListUserApps(owner)`와 `UserAppByName(owner, name)`은 앱마다 서비스 중인 배포와 마지막 배포를 함께 읽는다.
  - 자동 배포 `CreateAutoDeployments`가 앱을 찾는 조건:
    - 저장소별 웹훅: `owner_id IS NULL AND repo_key`
    - App 웹훅: `owner_id IS NOT NULL AND github_repo_id`
    - push의 저장소 이름·주소·설치 ID로 앱을 고치지 않는다. 늦게 온 push가 옛 이름을 되돌릴 수 있어서다. 이 값들은 빌드 전 확인이 GitHub에서 읽은 현재 값으로 고친다(5번).
  - 접근 확인 요청과 처리
    - 요청: 설치 ID나 저장소 ID에 맞는 앱에 요청 시각을 적는다.
    - 차례 잡기: `access_check_after`가 지난 앱 하나를 SQL 문 하나로 잡는다(`FOR UPDATE SKIP LOCKED`로 고르고 `access_check_lease_until`에 임대를 적는다). GitHub를 부르는 동안 트랜잭션과 연결을 잡지 않는다.
    - 결과 저장: 그 확인의 시작 시각이 `access_checked_at`보다 늦을 때만 결과를 적는다. 그래서 늦게 끝난 확인이 빌드 전 확인이 낸 새 결과를 덮지 않는다. 요청은 요청 시각이 그대로일 때만 지운다.
    - 일시 오류면 요청을 두고 `access_check_after`를 미룬다(`Retry-After`, 없으면 10초부터 두 배씩 최대 5분).
  - 승인 판단 `store.User.EffectiveStatus(adminIDs)`: 지금 `userStatus`의 관리자 규칙을 옮긴다. API와 빌드 전 확인이 이것 하나만 쓴다.
  - 파일: `internal/store/migrations/0014_user_apps.sql`, `internal/store/apps.go`, `internal/store/deployments.go`, `internal/store/users.go`, `internal/store/*_test.go`, `internal/api/users.go`, `internal/api/session.go`
  - 확인: `make test PKG=./internal/store/` 시험 다섯 가지
    - 두 연결에서 같은 이름이나 상한을 넘는 요청을 동시에 넣으면 하나만 성공한다.
    - 토큰으로 등록한 앱과 사용자 앱이 서로의 웹훅에 잡히지 않는다.
    - 이름을 바꾼 저장소는 ID로 찾고, 옛 이름을 쓰는 다른 저장소는 무시한다.
    - 접근 확인 차례는 한 서버만 잡는다.
    - 늦게 끝난 확인이 새 요청을 지우거나 더 새 결과를 덮지 않는다.
- [x] 2. **GitHub 호출.**
  - App으로 하는 호출(`app.go`)
    - JWT는 발급 시각을 60초 앞당기고 10분 안에 만료한다(GitHub 문서의 권장값).
    - 앱을 만들 때와 설치를 다시 찾을 때는 `GET /repos/{full_name}/installation`을 쓴다. 설치 토큰을 받은 뒤 `GET /repositories/{id}`로 저장소를 읽는다.
    - 결과의 구분
      - 접근 끊김: 설치 찾기 404, 일시 중지된 설치(`suspended_at`), 설치 토큰으로 저장소 읽기 404
      - 일시 오류: 요청 한도(3단위의 `*RateLimitError`), 5xx, 시간 초과, 토큰 발급의 그 밖의 403·422. GitHub는 422를 요청 과다에도 쓰므로 접근 끊김으로 보지 않는다.
      - 401은 App 설정 오류다. 일시 오류로 다루고 ERROR 로그를 남긴다.
  - 사용자 토큰으로 하는 호출: `GET /repos/{o}/{r}`(연결된 저장소만 보인다), `GET /repos/{o}/{r}/branches/{b}`, `GET /repos/{o}/{r}/contents/Dockerfile?ref=`.
  - 개인 키, JWT, 설치 토큰은 오류 문구와 로그에 넣지 않는다.
  - 파일: `internal/github/app.go`, `internal/github/app_test.go`, `internal/github/repositories.go`, `internal/github/repositories_test.go`
  - 확인: `make test PKG=./internal/github/`
    - 공개 키로 JWT 서명을 검증한다.
    - 가짜 GitHub로 404·일시 중지·422·429·5xx·지연을 시험한다.
    - 오류 문구에 비밀값이 없다.
- [x] 3. **사용자 앱 API.**
  - 경로: `GET /api/apps`, `POST /api/apps`, `GET /api/apps/{name}`. 모두 `requireApproved` 뒤에 둔다.
  - 다른 사람의 앱은 404 `app_not_found`로 답한다. 관리자도 같다.
  - 만들 때 확인하는 순서:
    1. 이름·포트·경로를 검사한다.
    2. 사용자 토큰으로 저장소를 읽는다. 비공개면 400 `private_repository`다.
    3. 브랜치와 `Dockerfile`이 있는지 본다.
    4. App으로 설치 ID를 찾는다.
       사용자 토큰으로 조회한 설치 목록에 이 ID가 없으면 404 `repository_not_found`로 거절한다.
    5. 저장한다.
  - GitHub 오류는 3단위의 `githubError`(409·429·503)를 그대로 쓴다.
  - 기본값: 포트 8080, 경로 `/`. 토큰 API의 기본값은 바꾸지 않는다.
  - 앱 목록 응답에는 사용자 앱의 상한과 지금 앱 수를 함께 담는다. 상한은 `LIFTOFF_USER_APP_LIMIT`(기본 3)다.
  - 파일: `internal/api/userapps.go`, `internal/api/userapps_test.go`, `internal/api/api.go`
  - 확인: `make test PKG=./internal/api/`(아래 `API 계약`의 상태별 시험)
    - 401·403과 관리자, 다른 사용자의 앱
    - 서버 두 개에서 같은 이름과 상한
    - 생성 중 GitHub 오류가 나면 앱과 배포가 생기지 않는다.
- [x] 4. **App 웹훅.**
  - 경로는 `POST /webhooks/github-app`이다. 저장소별 웹훅(`/webhooks/github`) 옆에 둔다. 서명은 `LIFTOFF_GITHUB_APP_WEBHOOK_SECRET`으로 검사하고, 틀리면 401이다.
  - 이벤트별 처리:
    - `push`: 브랜치 push만 받고 태그와 브랜치 삭제는 무시한다. 같은 전달 ID는 한 번만 처리하고, 배포 생성은 1번의 `CreateAutoDeployments`로 한다.
    - `installation`(deleted·suspend·unsuspend·created·new_permissions_accepted), `installation_repositories`(added·removed): 해당 설치 ID나 저장소 ID의 앱에 접근 확인을 요청한다.
    - 그 밖의 이벤트는 2xx로 답하고 무시한다.
  - 핸들러는 DB에만 쓰고 GitHub를 부르지 않는다. 그래서 10초 안에 답한다.
  - 파일: `internal/webhook/webhook.go`, `internal/webhook/webhook_test.go`, `internal/api/appwebhook.go`, `internal/api/appwebhook_test.go`, `internal/api/webhook.go`, `internal/api/api.go`
  - 확인: `make test PKG='./internal/api/ ./internal/webhook/'`
    - 서명 누락·변조
    - 서버 두 개에 같은 전달
    - 다른 브랜치·태그·삭제
    - 이름 바꾼 저장소
    - 저장소별 웹훅과의 구분
    - 설치 이벤트가 요청만 남기고 GitHub를 부르지 않는다.
- [x] 5. **빌드 전 확인과 접근 확인.**
  - `remote.Runner.Gate`(인터페이스)는 `runner.go`의 `StartNext` 바로 앞, 프록시 확인 뒤에서 부른다. 이때 차례는 잡혀 있고 배포는 아직 `queued`이며 빌드 자리도 잡지 않았다. 토큰으로 등록한 앱(`owner_id` NULL)은 바로 통과한다.
  - 사용자 앱은 아래 순서로 판단한다.
    1. 주인 승인: `EffectiveStatus`가 승인이 아니면 `failed`(단계 `check`, 이유 승인 취소)다.
    2. `appaccess.Check`로 설치, 저장소, 비공개 여부를 확인한다.
       - 끊김이면 앱에 `access_lost_reason`을 적고 배포는 `failed`다.
       - 비공개면 `failed`(미지원)다.
       - 정상이면 `access_lost_reason`을 지운다. GitHub에서 읽은 현재 저장소 이름·주소·설치 ID도 저장한다.
    3. `auto`와 `deploy_latest`만 브랜치 최신 커밋을 읽어 그 배포의 커밋으로 고정한다. 롤백과 다시 배포는 승인과 접근을 확인한 뒤 접수 때 고른 커밋을 그대로 쓴다.
       - 서비스 중인 배포와 같은 커밋이면 `skipped`(이미 배포됨)다.
       - 브랜치가 없으면 `failed`다.
    4. 일시 오류면 `release(retryAfter, "GitHub 확인 대기")`로 미루고 `check_attempts`를 올린다.
       - 기다리는 시간은 `Retry-After`를 따르고, 없으면 10초부터 두 배씩 최대 1분이다.
       - 다섯 번째 실패이거나 `Retry-After`가 1분을 넘으면 기다리지 않고 `failed`로 끝낸다.
  - 확인하는 동안 새 push가 대기 중인 배포를 바꿀 수 있다. 지금의 `StartNext`는 다음 배포를 다시 고르므로(`internal/queue/turn.go:154`) 그대로 두면 확인하지 않은 배포가 시작된다. 그래서 확인한 배포 ID와 고정할 커밋을 `StartNext`에 넘기고, 커밋 고정과 시작을 한 문장에서 한다. 대기 중인 배포가 바뀌었으면 시작하지 않고 바로 다시 확인한다.
  - 미루거나 끝내는 쓰기는 모두 차례(`generation`) 확인 아래에서 한다. GitHub 호출은 합쳐 10초로 제한하고, 그동안 DB 트랜잭션과 연결을 잡지 않는다. 임대는 이미 `keepLease`가 확인 전부터 갱신한다(`internal/remote/runner.go:281`).
  - 접근 확인 루프(`appaccess.Worker`)는 서버마다 하나다.
    - 요청이 있는 앱을 하나씩 잡아 같은 `Check`를 부르고 결과만 적는다(쓰는 조건은 1번).
    - GitHub에서 현재 상태를 다시 읽으므로, 늦게 온 알림이 복구된 상태를 되돌리지 않는다.
  - 파일: `internal/appaccess/`, `internal/queue/turn.go`, `internal/queue/queue.go`, `internal/queue/*_test.go`, `internal/remote/runner.go`, `internal/remote/runner_test.go`, `cmd/liftoff-server/main.go`
  - 확인: `make test PKG='./internal/remote/ ./internal/queue/ ./internal/appaccess/'`
    - 대기 중 승인 취소와 다시 승인(관리자는 DB가 대기여도 통과)
    - 설치 삭제·일시 중지·저장소 제외·비공개 전환 뒤 다시 연결
    - 알림이 빠지거나 순서가 바뀌어도 결과가 같다. 늦게 끝난 접근 확인이 빌드 전 확인의 복구를 덮지 않는다.
    - 확인 중에 새 push가 와도 확인하지 않은 배포를 시작하지 않는다.
    - 첫 배포와 같은 커밋의 push가 첫 배포가 대기 중일 때와 실행 중일 때 각각 겹쳐도 그 커밋의 배포는 하나다.
    - GitHub가 복구되는 경우와 끝까지 실패하는 경우
    - 역순 push에서 최신 커밋만 배포된다.
    - 사용자 토큰 없이 동작한다.
- [x] 6. **`PORT`와 설정.**
  - `deploy.ContainerSpec`에 `Port`를 더하고 `dockerrt`가 `PORT=<port>`를 넣는다. 토큰으로 등록한 앱도 저장된 포트가 들어가므로 동작이 같다.
  - 옛 에이전트는 이 필드를 무시해 앱이 준비 확인에서 실패한다. 그래서 운영 적용은 에이전트를 먼저 올린다(8번).
  - 서버 설정
    - 필수 두 개: `LIFTOFF_GITHUB_APP_PRIVATE_KEY`(base64로 쓴 PEM, `encryptionKey`와 같은 방식), `LIFTOFF_GITHUB_APP_WEBHOOK_SECRET`.
    - 선택: `LIFTOFF_USER_APP_LIMIT`.
    - DB에 연결하기 전에 키를 파싱한다. 오류 문구에는 설정 이름만 넣는다.
  - e2e 샘플 앱은 `PORT`가 있으면 그 포트에서 듣고, 설정으로 `/`를 `/login`으로 리다이렉트한다.
  - 파일: `internal/deploy/deploy.go`, `internal/dockerrt/runtime.go`, `internal/dockerrt/*_test.go`, `cmd/liftoff-server/main.go`, `cmd/liftoff-server/login.go`, `cmd/liftoff-server/login_test.go`, `test/e2e/testdata/sampleapp/main.go`, `test/e2e/e2e_test.go`, `test/e2e/system_test.go`, `test/e2e/userapps_test.go`
  - 확인:
    - `make test PKG=./cmd/liftoff-server/`(설정 누락·손상된 키). `make lint`, `go vet -tags e2e ./test/e2e/`.
    - `make e2e RUN=TestUserApp`: 기본 포트·경로, 바꾼 포트·경로, `/` 리다이렉트, 준비 확인 실패, 승인 취소·접근 끊김 중 기존 버전 응답. 가짜 GitHub를 쓴다.
    - 기존 시험은 `make e2e RUN='TestDeploy|TestServersDownAppKeepsServing|TestTwoServers'`.
- [x] 7. **화면.**
  - `/apps/new`: 브랜치를 고르면 폼이 열린다.
    - 앱 이름은 저장소 이름을 규칙에 맞게 바꿔 미리 채운다. 고급 설정은 배포 상세의 "진행 단계"와 같은 줄이고, 접혀 있으면 지금 포트와 경로를, 펼치면 바꿀 칸을 보인다.
    - 비공개 저장소는 폼 대신 미지원 안내를 보인다.
    - 오류 코드별 안내: 이름 규칙, 이미 쓰는 이름, 상한(API가 준 `count/limit`), Dockerfile 없음, GitHub 오류는 다시 시도.
    - 만들면 첫 배포의 상세(`/deployments/<ID>`)로 간다. 만들기 화면의 기록을 바꿔 뒤로 가면 그 앞 화면이 나온다.
  - 첫 화면(`Home`): 앱이 있으면 목록을, 없으면 지금의 빈 화면을 보인다.
    - 카드: 이름, `https://<이름>.<도메인>` 링크, 저장소·브랜치, 서비스 여부, 마지막 배포 상태. 마지막 배포 상태는 서비스 여부와 따로 보인다.
    - 접근이 끊긴 앱에는 이유와 재연결 링크를 둔다.
    - 진행 중인 배포가 있으면 5초마다 다시 읽는다.
  - 승인 취소 화면(`Waiting`): "새 배포는 중지되고, 서비스 중인 앱은 계속 응답합니다." 한 줄을 더한다. 기존 화면의 합니다체에 맞췄다.
  - 기존 공통 처리를 그대로 쓴다: 로그아웃할 때 앱 쿼리를 지우고, 401·403이면 `me`를 다시 읽는다. `FakeServer`의 관리자 검사 앞에 `/api/apps`를 더한다.
  - 사용자 원문 기준: "UI UX 디자인 잘해줘 그 미적으로도 사용자가 이용하고 싶어하는 디자인이어야하고 그 처음 사용하는 사용자도 자연스럽게 쉽게 이용하기 좋아야해". astryx를 쓰고 Render·Railway·Fly.io 방식을 따르며, "준비 중"이나 `예시` 표시 없이 오류 문구를 짧게 쓴다.
  - 파일: `web/src/screens/NewApp.tsx`, `web/src/screens/NewApp.module.css`, `web/src/githubSource.ts`, `web/src/screens/Home.tsx`, `web/src/screens/Home.module.css`, `web/src/screens/Waiting.tsx`, `web/src/api.ts`, `web/src/queries.ts`, `web/src/test/server.ts`, `web/src/App.test.tsx`
  - 확인:
    - `make web-check`: 위 상태마다, 이름 미리 채우기, 고급 설정, 접근 끊김 링크, 진행 중일 때만 다시 읽기.
    - 1440px·390px·320px에서 라이트와 다크를 캡처한다.
- [x] 8. **문서, 실제 확인, 리뷰, 운영 적용.**
  - 문서
    - `docs/design.md`: 사용자 앱과 토큰으로 등록한 앱의 구분, 웹훅은 알림으로만 쓰고 상태는 GitHub에서 다시 읽음, 빌드 직전 확인.
    - `docs/operations.md`: 새 설정, App 웹훅 설정, 개발용 웹훅 전달(smee.io, GitHub 문서의 방법).
  - 사용자가 개발용 App을 설정한다.
    - 웹훅을 켜고 smee 주소와 비밀값을 넣는다. Push 이벤트를 구독한다.
    - 개인 키를 받아 `dev-login.env`에 base64로 넣는다. 에이전트는 이 파일을 읽지 않는다.
    - 개발용 App의 저장소 권한이 Contents와 Metadata 읽기뿐인지 확인한다.
  - 실제 저장소로 확인한다: 생성, 병합, 직접 push, 저장소 이름 변경 뒤 push, 저장소 제외, 다시 연결한 뒤 push.
  - 새 세션의 코드 리뷰(`pr-review`)를 받고 PR을 올린다.
  - 운영 적용은 머지 뒤에 한다. apply와 공개는 사용자 승인을 받는다.
    1. `liftoff-infra` PR: 비밀 두 개(App 개인 키, App 웹훅 비밀값)와 서버 환경 변수, 문서. 값은 사용자가 Secret Manager에 직접 넣는다.
    2. 에이전트 이미지를 먼저 적용한다. 그다음 서버 이미지를 적용한다.
    3. 사용자가 운영용 App에서 웹훅을 켜고 Push를 구독한다. 주소는 저장소별 웹훅과 같은 API 호스트의 `https://api.mainship.cloud/webhooks/github-app`이다. 저장소 권한이 Contents와 Metadata 읽기뿐인지도 확인한다.
    4. 화면을 공개한다. 운영팀 계정으로 앱 생성, push 배포, 저장소 제외와 복구를 확인한다.
    5. 전체 시험과 운영 확인을 마친 뒤 `check-spec`을 돌리고, 통과하면 `intent/user-onboarding.md`의 4단위를 `완료`로 바꾼다.
  - 파일: `docs/design.md`, `docs/operations.md`, `intent/user-onboarding.md`, `plan/user-onboarding-4-app-deploy.md`, `liftoff-infra/control-plane/gcp/secrets.tf`, `liftoff-infra/control-plane/gcp/cloud-init.yaml`, `liftoff-infra/control-plane/gcp/iam.tf`, `liftoff-infra/control-plane/gcp/ops.auto.tfvars`, `liftoff-infra/app-runtime/aws/ops.auto.tfvars`, `liftoff-infra/docs/`, `liftoff-infra/README.md`
  - 확인: `make test`, `make lint`, `make web-check`, `make e2e` 전체(한 번에 하나), 위의 실제 확인, `check-spec`

## 테스트
| 완료 기준 | 확인 |
|---|---|
| 1~4, 21 만들기 화면·조건·오류·이름 | `web/src/App.test.tsx`, `internal/api/userapps_test.go`, `internal/github/repositories_test.go` |
| 5 같은 이름·상한 동시 요청 | `internal/store/apps_test.go`, `internal/api/userapps_test.go`(서버 두 개) |
| 6~7 401·403·관리자·본인 앱만 | `internal/api/userapps_test.go` |
| 8, 20, 22, 23 실제 배포·`PORT`·경로·리다이렉트·기존 버전 유지 | `test/e2e/userapps_test.go`, 기존 `TestServersDownAppKeepsServing` |
| 9~10, 12, 14, 25 웹훅·서명·중복·이름 변경·저장소별 웹훅 구분 | `internal/api/appwebhook_test.go`, `internal/store/apps_test.go`(`TestUserAppAccessAndPush`) |
| 11 응답한 서버가 멈춰도 처리 | `internal/api/appwebhook_test.go`(접수만 하고 다른 Runner가 처리) |
| 13 역순 push | `internal/remote/runner_test.go`, `test/e2e/userapps_test.go` |
| 15~19, 26 빌드 전 확인·알림 누락·역순·일시 오류·토큰 없이 | `internal/remote/runner_test.go`, `internal/appaccess/*_test.go` |
| 24 목록 표시 | `web/src/App.test.tsx`, `internal/api/userapps_test.go` |
| 27~28 필수 설정·비밀 노출 없음 | `cmd/liftoff-server/login_test.go`, 각 시험에서 시험용 개인 키·웹훅 비밀값·설치 토큰·사용자 토큰을 로그, 응답, DB의 배포 기록(`deployments`의 실패·대기 이유)에서 찾는 검사 |
| 29 기존 시험 | `make test`, `make e2e`, `make web-check` |
| 26, 30 App 권한과 운영 확인 | 8번의 App 설정 화면과 운영 확인 |

## 결정·메모
- 만든 뒤 첫 배포로 갈지는 응답의 `last_deployment`가 `app_create`인지로 정한다. 이름이 겹쳐 확인한 앱은 만들기 응답을 놓친 적이 있을 때만 첫 배포로 보내고, 그 밖에는 예전에 만든 앱이라 첫 화면으로 간다(2026-12-25).
- 접은 고급 설정에서 비운 값은 "없음"으로 보인다(2026-12-25). 비워도 기본값으로 만들지 않고 오류로 알리므로 기본값을 보이면 틀린 안내가 된다.
  - 확인(2026-12-25): `make web-check` 통과(시험 572건). 헤드리스 브라우저 1280·390·320px 라이트·다크에서 접힘·펼침·오류·긴 경로 모두 넘침이 없고, 줄의 높이는 "진행 단계"와 같은 44px다.
- 빌드 전 확인을 미루면 앱의 `retry_after` 동안 프록시 점검·복구와 중단된 작업의 확정도 멈춘다. 그 앱의 점검이 오래 멈추지 않게 한 번에 1분까지만 기다린다. 설치 알림 뒤 접근 확인은 앱의 차례를 막지 않으므로 기존 간격을 유지한다.
- `FakeRuntime`은 `ContainerSpec` 전체를 저장하므로 포트 전달에 별도 수정이 필요 없다. 사용자 앱 e2e는 시험 프로세스에서 API와 Runner를 띄워 가짜 GitHub를 연결하고, 에이전트의 Git 주소만 시험 저장소로 바꾼다. 운영 서버에 시험용 설정을 두지 않는다.
- 6번의 lint 검사에서 `internal/api/userapps_test.go`와 `internal/github/repositories.go`의 상태 코드 표기와 조건식도 정리했다.
- 공개 저장소는 설치에서 빠져도 읽힌다. 저장소 ID로 현재 이름을 읽고 App JWT로 `GET /repos/{full_name}/installation`을 확인한다(404면 저장소 제외). 기존 설치로 읽을 수 없을 때만 저장한 이름으로 재설치를 찾고, 설치 ID가 바뀌면 새 토큰으로 같은 저장소 ID를 확인한다.
- 기존 호출은 `StartNext`를 유지하고 사용자 앱만 `StartChecked`로 확인한 배포를 시작한다. 확인을 미룰 때는 서버가 중간에 멈춰도 대기 시각과 횟수가 일치하도록 `DeferOrFinish`에서 차례까지 함께 놓는다.
- 서버가 바뀌어도 접근 확인의 재시도 간격을 이어 가도록 `access_check_attempts`를 앱에 둔다. 첫 배포에는 생성 때 확인한 커밋을 적어 같은 push를 걸러 내고, 시작할 때 최신 커밋을 다시 고정한다. 이름 중복은 기존 `ErrAppNameTaken`을 쓴다.
- 빌드 전 확인은 빌더를 감싸지 않고 `Runner.Gate`로 둔다. 빌더를 감싸면 배포가 이미 `running`이라 미룰 수 없다. `Gate`를 빌더나 배포 대상과 같은 방식의 교체 가능한 필드로 두면, 배포 흐름을 고치지 않고 확인 규칙을 바꿀 수 있다.
- 사용자 앱의 자동 배포와 최신 배포는 빌드 직전에 브랜치 최신 커밋으로 고정한다. push 순서와 관계없이 최신 커밋이 이긴다(기준 13). 배포 기록에는 실제로 빌드한 커밋이 남는다.
- 설치·저장소 알림은 상태를 직접 바꾸지 않고 다시 확인할 앱만 표시한다. 알림에는 순서 번호가 없고 GitHub는 실패한 전달을 다시 보내지 않는다. 그래서 현재 상태는 GitHub에서 읽고, 빌드 직전에 한 번 더 확인한다.
- 저장소는 이름이 아니라 GitHub 저장소 ID로 찾는다. 이름을 바꾸거나 옛 이름을 다른 저장소가 써도 맞게 찾는다. 이름·주소·설치 ID는 push 내용이 아니라 빌드 전 확인에서 GitHub가 준 현재 값으로만 고친다.
- 접근 상태는 확인을 시작한 시각이 더 늦은 결과만 남긴다. 알림 뒤 확인과 빌드 전 확인이 동시에 돌아도 옛 결과가 새 결과를 덮지 않는다.
- App JWT의 `iss`에는 이미 있는 client ID를 쓴다. GitHub 권장이라 App ID 설정을 따로 두지 않는다.
- 설치 토큰은 캐시하지 않는다. 배포 한 번에 GitHub 호출이 4번 정도라 App 한도(시간당 5,000)에 여유가 있다.
- 기본 포트 8080과 경로 `/`는 사용자 앱에만 적용한다. 토큰 API의 기본값(80, `/up`)은 기존 호출을 바꾸지 않으려고 둔다.
- 컨테이너의 `PORT`는 옛 에이전트가 무시하므로, 운영 적용은 에이전트 다음에 서버 순서로 한다. 버전 확인 장치는 만들지 않는다. 지금 에이전트는 운영 VM 한 대뿐이다.
- 마이그레이션은 열만 더하고 기본값이 NULL이나 0이라, 서버를 이전 이미지로 되돌려도 DB가 호환된다. 새 설정 두 개가 필수라서, 이 이미지는 인프라 PR 없이 운영에 올리지 않는다.
- 범위 밖으로 남긴 것(Fable 검토 의견): 사용자별 배포 요청 수·동시 빌드 상한, HTTPS로 강제 리다이렉트하는 앱 안내, 리다이렉트를 따라간 GET의 외부 요청. 출시 준비나 6단위에서 다룬다.
- CVE 수정 커밋 `f0708c7`을 이 PR에 함께 넣는다.
- 화면은 `/apps/new`의 제목과 첫 화면 버튼을 "저장소 가져오기"로 하고(Vercel·Netlify의 Import 방식), 목록 아래 GitHub 버튼은 "GitHub에서 권한 설정"으로 하며, 첫 화면에 사용 중인 앱 수와 상한을 보이며 상한이면 그 버튼을 막는다. 배포 실패 이유(`failure_reason`)는 지금 서버의 영어 내부 문구라 보이지 않고 6단위에서 다룬다.
- "저장소 가져오기" 버튼에 마우스가 100ms 머물거나 포커스·터치하면, 처음 보일 계정의 저장소 목록과 가져오기 화면 코드를 미리 받는다(TanStack Query 문서의 이벤트 미리 읽기, React Router `prefetch="intent"`와 같은 방식). 버튼 위에서는 30초 안에 같은 목록을 다시 부르지 않고, 실패했어도 그동안은 다시 부르지 않는다. 다른 계정은 고를 때 읽는다(Vercel과 같음).
- 앱 카드의 저장소와 브랜치는 한 줄에 두고, 좁으면 저장소 이름만 줄인다.
- 실측(2026-12-18, 개발용 App): 설치에서 뺀 공개 저장소도 설치 토큰으로 `GET /repositories/{id}`가 읽혔고, JWT의 `GET /repos/{o}/{r}/installation`은 404였다. 그래서 이 설치 조회로 제외를 판단하고, 다시 넣으면 복구됨을 확인했다. 빠진 저장소의 push는 GitHub가 보내지 않는다.
- 받아들인 한계: 설치 삭제 → 저장소 이름 변경 → 옛 이름으로 새 저장소 → 새 이름으로 재설치가 겹치고 그 사이 확인이 없으면 접근 끊김이 풀리지 않는다. 그때는 앱을 다시 만든다. 재설치 때 저장소를 빼면 이유가 설치 삭제로 나와 화면 문구를 "삭제되었거나 이 저장소가 빠졌습니다"로 넓혔다.
- 사용자 앱의 롤백도 빌드 전 GitHub 확인을 거쳐, GitHub 장애 때 약 2분 뒤 실패하고 접근이 끊긴 앱은 롤백할 수 없다. 사용자에게 롤백을 여는 6단위에서 정한다.
- 화면 첫 번들이 1,099KB로 빌드 경고 한도(1,100KB)에 가깝다. 다음 화면 작업에서 경고가 나면 나눠 받는다.
- 맡기는 방식: 1~6은 Astra 6.3, 7은 Opus 5.5가 각각 Paseo 별도 세션에서 구현한다. 리뷰는 구현한 세션과 다른 새 세션이 한다. 8번의 클라우드 적용은 구현 세션이 아니라 이 작업을 조율하는 메인 세션이 사용자 승인을 받아 한다.

### API 계약
| 요청 | 성공 응답 |
|---|---|
| `GET /api/apps` | `{apps: [App], limit, count}` |
| `GET /api/apps/{name}` | `App` |
| `POST /api/apps` `{name, owner, repo, branch, port?, health_path?}` | 201 `App` |

`App` = `{name, url, repository: {full_name, html_url}, branch, port, health_path, serving, last_deployment: {status, commit_sha, created_at, failure_reason?} | null, access: {lost: bool, reason?, reconnect_url?}}`

| 상태 | `error.code` |
|---|---|
| 400 | `invalid_name`, `invalid_port`, `invalid_health_path`, `private_repository`, `dockerfile_missing` |
| 401 / 403 | `not_logged_in` / `approval_required` |
| 404 | `app_not_found`, `repository_not_found`, `branch_not_found` |
| 409 | `name_taken`, `app_limit_reached`, `github_reconnect_required` |
| 429 / 503 | `github_rate_limited`(`Retry-After`) / `github_unavailable` |

- `access.reason`은 `installation_deleted`, `installation_suspended`, `repository_removed`, `private_repository` 중 하나다. 비공개 전환도 접근 끊김으로 표시하고 다시 공개되면 다음 확인에서 지운다.
- `app_limit_reached`에는 숫자를 넣지 않는다. 화면은 `GET /api/apps`의 `limit`을 쓴다.
- `last_deployment.status`는 `store.Status` 그대로 `queued`, `running`, `verifying`, `succeeded`, `failed`, `skipped`, `canceled` 중 하나다.
- 화면은 `POST /api/apps`에 `Content-Type: application/json`으로 `port`와 `health_path`를 채워 보낸다. 생략하면 서버가 8080과 `/`를 쓴다.
- 실제 확인(2026-12-19, 로컬 서버·개발용 App·smee, 저장소 `sena-1212/liftoff-sample-app`): 생성, 직접 push, `--no-ff` 병합, 이름 변경(`liftoff-test-app`) 뒤 push가 배포까지 됐다. 이름을 바꿔도 앱 이름은 그대로다(공개 주소라서). 저장소를 제외하면 `repository_removed`가 표시되고, 다시 연결하면 지워졌다. 다시 연결 뒤 push의 첫 배포는 전날 다른 DB에서 남은 같은 이름 컨테이너와 충돌해 실패했고, 다시 배포하면 성공했다(실행 환경 문제, 문제 4-A).
- 운영 확인(2026-12-19, 서버·에이전트 `7969272`, 화면 `7969272`): 운영용 App 웹훅은 API 호스트로 받는다(ping 서명 통과). 운영 화면에서 `sena-1212/liftoff-sample-app`으로 앱을 만들어 첫 배포, 직접 push 배포, `--no-ff` 병합 배포, 저장소 제외 시 접근 끊김 표시, 다시 연결 뒤 push 배포까지 확인했다. 운영용 App 저장소 권한(Contents·Metadata 읽기)은 사용자가 설정 화면에서 확인했다.
- `internal/api/repositories.go`도 바뀌었다. 설치 목록 확인을 사용자 앱 생성과 같이 쓰려고 함수로 뺐고 동작은 같다.
