상위: spec/user-onboarding-3-connect-repo.md

# user-onboarding-3-connect-repo

> 이후 바뀜: 목록의 1,000개 상한을 없애기로 했다(2026-12-23 사용자 결정 → `spec/repo-list-paging.md`). 아래의 최대 10쪽, 5쪽씩 읽기, 상한 안내와 시험, `truncated`는 상한이 있던 때의 기록이다.

> 이후 바뀜: 로그인하지 않고 연 화면은 `to`에 그 화면의 주소를 적어 로그인 뒤 돌아간다(2026-12-25 → spec의 완료 기준). `to=new-app`은 GitHub에 다시 연결할 때 쓴다.

승인된 사용자가 GitHub에서 저장소를 고르고, 고른 저장소와 브랜치를 화면에서 본다. 4단위의 앱 만들기가 이 화면에서 이어진다.
목록은 저장하지 않고 사용자의 GitHub 토큰으로 매번 읽는다. 토큰은 암호화해 DB에 두고 만료되면 서버가 갱신한다.

## 바뀌는 파일
경로 앞에 `liftoff-infra/`가 없으면 `liftoff`의 파일이다.

서버
- `internal/secretbox/secretbox.go`, `internal/secretbox/secretbox_test.go`(새 파일) — AES-256-GCM 암호화. 8단위의 앱 비밀값도 쓴다
- `internal/store/migrations/0013_github_tokens.sql`, `internal/store/github_tokens.go`, `internal/store/github_tokens_test.go`(새 파일)
- `internal/github/login.go`, `internal/github/login_test.go` — 로그인이 사용자와 함께 토큰을 돌려주고, 토큰 갱신을 더한다
- `internal/github/repositories.go`, `internal/github/repositories_test.go`(새 파일) — 설치, 저장소, 브랜치 목록
- `internal/api/githubtoken.go`, `internal/api/githubtoken_test.go`(새 파일) — 저장한 토큰 꺼내기와 갱신
- `internal/api/repositories.go`, `internal/api/repositories_test.go`(새 파일) — 화면이 부르는 API
- `internal/api/login.go`, `internal/api/login_test.go` — 로그인 때 토큰 저장, 로그인 뒤 돌아갈 화면
- `internal/api/session.go`, `internal/api/api.go` — 승인된 사용자 검사, 경로와 설정
- `go.mod` — `golang.org/x/sync`(errgroup)를 직접 쓴다
- `cmd/liftoff-server/login.go`, `cmd/liftoff-server/login_test.go`, `cmd/liftoff-server/main.go` — 필수 설정 두 개
- `test/e2e/system_test.go` — 서버 환경 변수 두 개
- `internal/remote/containers_db_test.go` — 이 단위와 무관하게 가끔 실패하던 시험. CI를 막을 수 있어 함께 고친다

화면
- `web/src/screens/NewApp.tsx`, `web/src/screens/NewApp.module.css`(새 파일) — 저장소 고르기
- `web/src/App.tsx`, `web/src/screens/Login.tsx`, `web/src/screens/Home.tsx`, `web/src/screens/Home.module.css`
- `web/src/api.ts`, `web/src/queries.ts`, `web/src/test/server.ts`, `web/src/App.test.tsx`
- `web/src/components/AppFrame.tsx`, `web/src/components/AppFrame.module.css`, `web/src/components/Icon.tsx`, `web/src/theme.ts` — `/apps/new`에서도 Apps 탭 선택, 검색 아이콘, 안내 상자의 색

문서
- `docs/operations.md`, `docs/design.md`, `intent/user-onboarding.md`, `plan/user-onboarding-3-connect-repo.md`, `plan/user-onboarding-2-web-release.md`, `plan/landing-page.md`

`liftoff-infra`(별도 PR)
- `liftoff-infra/control-plane/gcp/secrets.tf`, `liftoff-infra/control-plane/gcp/iam.tf`, `liftoff-infra/control-plane/gcp/cloud-init.yaml`, `liftoff-infra/control-plane/gcp/server.tf`, `liftoff-infra/control-plane/gcp/variables.tf`, `liftoff-infra/control-plane/gcp/terraform.tfvars.example`, `liftoff-infra/control-plane/gcp/ops.auto.tfvars` — 암호화 키의 비밀, App 이름 설정, 서버 이미지
- `liftoff-infra/app-runtime/aws/` — 에이전트 이미지
- `liftoff-infra/docs/`, `liftoff-infra/README.md` — 비밀 등록과 회전 절차

## 작업 순서
- [x] 1. **암호화와 토큰 저장.**
  - 암호문은 매번 새 난수를 쓰고, 사용자 ID와 값의 종류를 함께 인증해 다른 행이나 열로 옮기면 풀리지 않는다.
  - `github_tokens`: 사용자마다 한 행. access token과 refresh token의 암호문, 만료 시각, `refreshing_until`(갱신 중인 서버의 임대). 만료되지 않는 토큰도 저장할 수 있게 refresh token과 만료 시각은 비어 있을 수 있다.
  - 갱신 차례 잡기와 놓기, 새 토큰으로 바꾸기, 지우기는 각각 한 문장의 SQL이다. 바꾸기와 지우기는 읽었던 토큰이 그대로일 때만 되어, 그사이 새로 로그인한 토큰을 덮지 않는다. 만료와 임대는 DB 시각으로 본다.
  - 파일: `internal/secretbox/secretbox.go`, `internal/secretbox/secretbox_test.go`, `internal/store/migrations/0013_github_tokens.sql`, `internal/store/github_tokens.go`, `internal/store/github_tokens_test.go`
  - 확인: `make test PKG=./internal/secretbox/`(되돌리기, 다른 키, 바뀐 암호문, 옮긴 암호문), `make test PKG=./internal/store/`(동시에 차례를 잡으면 하나만, 임대가 지나면 다시 잡힘, 새로 로그인한 토큰을 덮거나 지우지 않음)
- [x] 2. **로그인 때 토큰 저장과 갱신.**
  - 로그인이 끝나면 토큰을 저장한다. 저장하지 못하면 지금의 `login_error=server`다.
  - 만료 시각이 없는 토큰은 갱신하지 않고 그대로 쓴다. GitHub App의 토큰 만료 설정이 꺼져 있을 때 받는다.
  - 만료 1분 전부터 갱신한다. 차례를 잡은 서버만 GitHub를 부르고, 나머지 요청은 새 토큰이 저장될 때까지 DB를 짧은 간격으로 다시 읽는다. GitHub를 기다리는 동안 DB 연결이나 트랜잭션을 잡지 않는다.
  - 갱신과 저장은 브라우저가 요청을 끊어도 끝까지 한다(10초 제한, 임대는 20초). refresh token은 한 번만 쓸 수 있어, 받고 저장하지 못하면 다시 연결해야 한다.
  - GitHub가 refresh token을 거절하거나(`bad_refresh_token`), 목록을 읽을 때 401로 답하면 토큰을 지우고 다시 연결하게 한다. 그사이 토큰이 바뀌어 지워지지 않았으면 새 토큰을 읽어 쓴다. 5xx, 시간 초과, 앱 설정 오류는 토큰을 두고 일시적인 오류로 답한다. 저장한 토큰이 없거나(이 단위 전에 로그인한 사용자) 암호문을 풀 수 없으면 다시 연결하게 하고, 풀 수 없는 암호문은 지우지 않는다.
  - 로그인 시작 주소에 `?to=new-app`을 붙이면 로그인 뒤 `/apps/new`로, 없거나 모르는 값이면 지금처럼 `/`로 간다. 이 표시는 로그인 쿠키에 함께 둔다. 실패하면 같은 화면의 주소에 `login_error`를 붙인다.
  - 파일: `internal/github/login.go`, `internal/github/login_test.go`, `internal/api/githubtoken.go`, `internal/api/githubtoken_test.go`, `internal/api/login.go`, `internal/api/login_test.go`, `internal/api/api.go`
  - 확인: `make test PKG=./internal/github/`, `make test PKG=./internal/api/`(만료 시각이 없는 토큰, 서버 두 개가 만료된 토큰을 동시에 써도 갱신 한 번에 둘 다 성공, 갱신 거절과 일시적인 오류의 구분, 요청이 끊겨도 저장, 다른 키를 쓰는 서버, 다른 주소로 돌아가지 않음, DB에 암호문만 있고 로그에 토큰 없음)
- [x] 3. **저장소와 브랜치 API.** 아래 `API 계약`대로 한다.
  - 승인된 사용자인지는 `userStatus`로 판단한다. 관리자는 DB 상태가 대기여도 쓸 수 있다.
  - 일시 중지된 설치(`suspended_at`)는 목록에서 빼고, 그 설치의 저장소를 물으면 없는 것으로 답한다.
  - 소유자와 저장소 이름은 GitHub 이름에 쓰는 문자만, 설치 ID는 양의 정수만 받는다. 아니면 GitHub를 부르지 않고 404다.
  - 100개씩 최대 10쪽을 읽는다. 첫 쪽에서 마지막 쪽 번호를 알면 나머지를 5쪽씩 함께 읽고, 모르면 차례로 읽는다. 요청 하나에서 GitHub에 쓰는 시간은 갱신을 기다린 시간까지 12초다.
  - 요청 한도는 403이나 429이면서 `x-ratelimit-remaining: 0`이거나 `retry-after`가 있을 때다. 다시 할 수 있는 시각은 `retry-after`, 없으면 `x-ratelimit-reset`으로 정한다. 두 헤더가 없는 429는 1분 뒤로, 그 밖의 403은 일시적인 오류로 답한다. 어느 쪽도 토큰은 지우지 않는다.
  - 파일: `internal/github/repositories.go`, `internal/github/repositories_test.go`, `internal/api/repositories.go`, `internal/api/repositories_test.go`, `internal/api/session.go`, `internal/api/api.go`, `go.mod`
  - 확인: `make test PKG=./internal/github/`, `make test PKG=./internal/api/`(401·403일 때 GitHub를 부르지 않음, 101개와 1,001개, 일시 중지, 다른 사용자의 설치와 저장소, 이름에 `/`·`?`·`..`를 넣은 요청, 5xx·지연·한도, 이때 GitHub를 다시 부르지 않음, 응답과 로그에 토큰 없음)
- [x] 4. **서버 설정.**
  - 필수 설정 두 개를 더한다. `LIFTOFF_ENCRYPTION_KEY`(base64로 쓴 32바이트), `LIFTOFF_GITHUB_APP_SLUG`(GitHub App 주소의 이름, 설치 링크에 쓴다). DB에 연결하기 전에 검사하고 오류에는 이름만 넣는다.
  - 파일: `cmd/liftoff-server/login.go`, `cmd/liftoff-server/login_test.go`, `cmd/liftoff-server/main.go`, `test/e2e/system_test.go`
  - 확인: `make test`, `make lint`, `go vet -tags e2e ./test/e2e/`, e2e는 서버가 뜨는지만 보게 `make e2e RUN=TestDeployDirectPushAndMerge`
- [x] 5. **화면.**
  - `/apps/new`는 승인된 사용자만 본다. 로그인 전이면 `/login`으로(로그인 뒤 돌아온다), 승인 전이면 `/`로 간다. 관리 화면처럼 파일을 따로 받는다.
  - 계정이 여럿이면 계정을 고르고, 저장소는 이름으로 찾아 고른다. 고르면 브랜치 선택이 열리고 기본 브랜치가 골라져 있다.
  - 상태: 연결한 저장소 없음, 목록, 찾는 이름 없음, 1,000개 상한, 브랜치 없음, 승인 요청 뒤(`setup_action=request`), 다시 연결, GitHub 오류, 한도 초과(다시 할 수 있는 시각).
  - `/login`은 `to=new-app`을 받으면 로그인 주소에 넘기고, 이미 로그인했으면 `/apps/new`로 보낸다. `/apps/new`에 `login_error`가 오면 로그인 전에는 그 값과 함께 `/login`으로 보내고, 로그인돼 있으면 이유를 보인 뒤 주소에서 지운다.
  - GitHub가 붙여 보낸 `installation_id`는 읽지 않고, 처음 열 때 주소에서 지운다.
  - 첫 화면의 "아직 앱이 없습니다" 옆에 저장소를 고르러 가는 버튼을 둔다.
  - `ApiError`에 서버의 `error.code`와 다시 할 수 있는 시각을 담는다. GitHub 목록은 실패하면 자동 재시도와 창으로 돌아올 때의 재조회를 하지 않는다. 성공했을 때는 창으로 돌아오면 다시 읽어, GitHub에서 바꾼 것이 보인다.
  - 파일: `web/src/screens/NewApp.tsx`, `web/src/screens/NewApp.module.css`, `web/src/App.tsx`, `web/src/screens/Login.tsx`, `web/src/screens/Home.tsx`, `web/src/screens/Home.module.css`, `web/src/api.ts`, `web/src/queries.ts`, `web/src/test/server.ts`, `web/src/App.test.tsx`, `web/src/components/AppFrame.tsx`, `web/src/components/AppFrame.module.css`, `web/src/components/Icon.tsx`, `web/src/theme.ts`
  - 확인: `make web-check`(위 상태마다, 101번째 저장소와 브랜치 찾기, 로그인 전·승인 전, 로그인 취소, 주소 정리, 실패한 뒤 창으로 돌아와도 다시 부르지 않음), 1440px·390px·320px 라이트와 다크 캡처
- [x] 6. **문서, 로컬 실제 확인, 리뷰.**
  - 사용자가 개발용 GitHub App을 바꾼다: 권한 Contents 읽기, Setup URL `http://localhost:5173/apps/new`와 `Redirect on update`, 사용자 토큰 만료 켬, 설치 중 로그인 요청(`Request user authorization`) 끔.
  - 실제 계정으로 개인과 조직 저장소 연결, 저장소 빼기, 일시 중지, 설치 지우기, 로그인 허용 철회, 조직 구성원의 승인 요청과 승인을 확인한다. 갱신은 DB의 만료 시각을 앞당겨 확인한다.
  - 저장소 1,000개인 조직으로 응답 시간을 쟀다. 차례로 읽으면 12초를 넘어, 첫 쪽 뒤의 나머지를 5쪽씩 함께 읽기로 사용자와 정했다.
  - 새 세션의 코드 리뷰를 받는다.
  - 파일: `docs/operations.md`, `docs/design.md`, `plan/user-onboarding-3-connect-repo.md`, `internal/remote/containers_db_test.go`
  - 확인: `make test`, `make lint`, `make web-check`, 위의 브라우저 확인
- [x] 7. **운영 적용.** PR이 머지된 뒤 순서대로 한다. 켜기, apply, 공개는 사용자 승인을 받는다.
  1. Cloud SQL과 서버 VM을 켜고, 지금 이미지로 2단위의 남은 확인 1·2를 한다(`plan/user-onboarding-2-web-release.md`).
  2. `liftoff-infra` PR: 암호화 키의 비밀과 App 이름 설정. 키는 만들어 화면에 찍지 않고 바로 Secret Manager에 넣는다.
  3. 사용자가 운영용 GitHub App에서 사용자 토큰 만료를 켜고 권한을 6번과 같게 바꾼다. 지금 서버는 토큰을 저장하지 않아 먼저 바꿔도 영향이 없다.
  4. 새 서버와 에이전트 이미지를 적용하고, 배포와 롤백을 한 번씩 해 앱 조회의 컨테이너가 `running`인지 본다(앱 실행 구조 변경의 남은 확인).
  5. 관리자 탭을 열어 둔 채 화면을 공개한다. 소개용 메인 화면도 이때 함께 공개된다. 열어 둔 탭의 `Users`, `/login` 직접 열기, CSP 위반을 본다. 그다음 사용자가 운영용 App의 Setup URL을 `https://app.mainship.cloud/apps/new`로 바꾼다.
  6. 운영 주소에서 연결, 브랜치 고르기, 접근 끊기를 확인한다. `check-spec`을 돌린다. 서버와 DB는 끄지 않는다(사용자 결정, user-onboarding 작업이 끝날 때까지 켜 둔다).
  - 파일: `intent/user-onboarding.md`, `plan/user-onboarding-3-connect-repo.md`, `plan/user-onboarding-2-web-release.md`, `plan/landing-page.md`, `liftoff-infra/README.md`, `liftoff-infra/control-plane/gcp/iam.tf`, `liftoff-infra/control-plane/gcp/secrets.tf`, `liftoff-infra/control-plane/gcp/cloud-init.yaml`, `liftoff-infra/control-plane/gcp/server.tf`, `liftoff-infra/control-plane/gcp/variables.tf`, `liftoff-infra/control-plane/gcp/terraform.tfvars.example`, `liftoff-infra/control-plane/gcp/ops.auto.tfvars`, `liftoff-infra/app-runtime/aws/`, `liftoff-infra/docs/`
  - 확인: 아래 표 전체, `check-spec`

## 테스트
| 완료 기준 | 확인 방법 |
|---|---|
| 연결, 돌아온 화면, 빼기·지우기·일시 중지, 승인 요청 안내 | 6번의 실제 계정, `web/src/App.test.tsx` |
| GitHub에서 바로 돌아와도 로그인 오류 없음, 설치 ID 안 씀 | `web/src/App.test.tsx` |
| 101개와 1,000개 상한 | `internal/github/repositories_test.go`, `web/src/App.test.tsx` |
| 본인이 볼 수 있는 것만, 401·403, 관리자 | `internal/api/repositories_test.go` |
| 만료와 동시 갱신, 거절과 일시 오류 | `internal/api/githubtoken_test.go`, `internal/store/github_tokens_test.go` |
| 철회, 풀 수 없는 암호문, 이전에 로그인한 사용자는 다시 연결하고 목록을 봄 | `internal/api/githubtoken_test.go`, `web/src/App.test.tsx`, 6번의 철회 |
| 다시 로그인하면 토큰 교체 | `internal/api/login_test.go` |
| 돌아가는 화면은 둘뿐, 토큰은 암호문으로만 | `internal/api/login_test.go` |
| 오류·지연·한도, 정한 시간 안에 끝남 | `internal/api/repositories_test.go`, `web/src/App.test.tsx` |
| 키가 없거나 틀리면 시작하지 않음 | `cmd/liftoff-server/login_test.go` |
| 기존 로그인·승인·토큰 API, 1단위의 토큰 기준 교체 | `make test`, `internal/api/login_test.go` |
| App 권한과 설정 | 개발용과 운영용 App의 설정 화면 |
| 운영 주소에서 연결, 브랜치, 접근 끊기 | 7번 |

## 결정·메모
- 토큰을 갱신하는 동안 DB 행을 잠그지 않고 임대를 쓴다. GitHub가 느릴 때 요청마다 연결을 하나씩 잡으면, 서버마다 8개뿐인 연결이 동나 배포까지 멈출 수 있다.
- 갱신이 일시적인 오류로 끝나면 차례를 바로 놓는다. 놓지 않으면 사용자가 다시 시도해도 임대 20초가 끝날 때까지 실패한다.
- 코드 교환과 사용자 조회는 한 호출로 두고 토큰을 함께 돌려준다. 나누면 로그인 하나에 걸던 10초 제한을 부르는 쪽이 다시 묶어야 한다.
- 다른 요청의 갱신을 기다리다 그 갱신이 실패하면, 이어서 갱신하지 않고 일시적인 오류로 답한다. GitHub를 되풀이해 부르지 않고 요청의 시간도 넘기지 않는다.
- 목록을 읽다 401을 받아도 다른 서버가 갱신 중이면 토큰을 지우지 않는다. 갱신하면 옛 토큰이 거절되는데, 이때 지우면 곧 저장할 새 토큰을 잃는다.
- 저장소 고르기 주소를 `/apps/new`로 한다. 4단위의 앱 만들기가 같은 화면에서 이어져 GitHub App의 Setup URL을 다시 바꾸지 않아도 된다.
- GitHub에서 돌아오면 새로 연결한 계정을, 없으면 보던 계정을 먼저 보인다. 주소의 설치 ID를 쓰지 않으므로, 브라우저 탭(`sessionStorage`)에 계정 목록의 ID를 두고 비교한다.
- 로그인하지 않은 채 승인 요청에서 돌아오면, 로그인한 뒤에는 승인 요청 안내가 나오지 않는다. 로그인을 거치며 주소의 표시가 사라진다.
- GitHub 오류를 502나 504로 답하지 않는다. Cloudflare가 자기 오류 화면으로 바꿔 화면이 이유를 읽지 못할 수 있다.
- 일시 중지된 설치도 GitHub는 저장소와 함께 계속 돌려준다. 조직 승인이 끝나면 요청한 사람이 아니라 승인한 관리자가 돌아온다. 둘 다 공식 문서에 없어 6번에서 확인했다. 일시 중지는 서버가 목록에서 뺐고, 관리자가 승인한 직후 관리자의 브라우저가 목록을 읽었다.
- 2026-12-18 개발용 App으로 확인했다: 개인·조직 저장소 연결, 저장소 빼기, 일시 중지, 설치 지우기, 승인 요청과 승인, 로그인 허용 철회와 다시 연결, 만료 시각을 당긴 뒤의 갱신. GitHub는 틀린 refresh token에 상태 200과 `bad_refresh_token`으로 답한다.
- 저장소 목록은 요청마다 사용자의 설치 목록을 먼저 읽어, 본인의 설치이고 일시 중지되지 않았는지 본다. GitHub 호출이 한 번 늘지만 설치 하나만 사용자 토큰으로 조회하는 API가 없다. 브랜치 조회는 설치를 확인하지 않지만, 일시 중지된 설치의 비공개 저장소는 GitHub가 404로 답한다(6번에서 확인).
- 저장소를 더하고 뺄 때도 App 설치 주소(`install_url`) 하나로 보낸다. 설치마다 있는 설정 주소는 조직 관리자가 아니면 404다. 설치 주소는 조직 관리자가 아닌 구성원이 이미 설치된 조직의 저장소를 바꾸려 하면 GitHub가 조직 관리자만 할 수 있다고 알려 준다(6번에서 확인).
- 조직 저장소의 관리자 권한이 있는 구성원은 조직 관리자의 승인 없이 바로 설치된다. 승인 요청은 그 권한이 없는 구성원에게만 나온다(6번에서 확인).
- 저장소 1,000개를 읽는 데 차례로 20.4초, 3쪽씩 9.5초, 5쪽씩 6.6초 걸려 5쪽씩 함께 읽는다. GitHub는 차례로 부르기를 권하지만 동시 요청 한도는 100이라, 목록 하나에 5개는 그 안에 든다.
- 공개 저장소의 브랜치는 연결하지 않았어도 조회된다. 누구나 볼 수 있는 정보라 막지 않는다. 앱을 만들 때 연결된 저장소인지 확인하는 것은 4단위에서 한다.
- 암호화 키를 잃거나 바꾸면 모든 사용자가 GitHub에 다시 연결해야 한다. 로그인은 유지된다.
- 새 테이블만 더하므로 서버를 이전 이미지로 되돌려도 DB는 호환된다. 화면은 새 API를 쓰므로 서버를 먼저 적용하고 화면을 나중에 공개한다.
- 새 설정이 필수라서, 이 PR이 들어간 이미지는 7번의 2 없이 운영에 올리지 않는다.
- 2026-12-18 운영 적용(liftoff-infra #17, #18): 서버·에이전트 이미지 `29b63e9`, 화면 공개. 운영용 App으로 연결, 브랜치 고르기, 접근 끊기를 확인했다. 이 단위 전에 로그인한 계정은 409(다시 연결) 뒤 목록을 봤다. 서버 로그에 토큰이 없다.
- 1~4는 Fable 5.2, 5는 Opus 5.5 별도 세션에 맡기고, 리뷰는 작성자와 다른 새 세션이 한다. 클라우드 적용은 이 세션에서 한다.

### API 계약
서버(3)와 화면(5)이 함께 따르는 기준이다. 모두 `GET`이다.

| 요청 | 응답 |
|---|---|
| `/api/github/installations` | `{installations: [{id, account: {login, avatar_url}}], install_url}`. `install_url`은 연결한 것이 없어도 준다 |
| `/api/github/installations/{id}/repositories` | `{repositories: [{id, name, full_name, private, default_branch}], truncated}`. 이름순 |
| `/api/github/repositories/{owner}/{repo}/branches` | `{branches: [이름], truncated}` |

`truncated`는 없애기로 한 1,000개 상한의 표시다(→ `spec/repo-list-paging.md`).

| 상태 | `error.code` | 화면 |
|---|---|---|
| 401 | `not_logged_in` | 로그인으로 |
| 403 | `approval_required` | 첫 화면으로 |
| 404 | `installation_not_found`, `repository_not_found` | 목록을 다시 읽음 |
| 409 | `github_reconnect_required` | 다시 연결 |
| 429 | `github_rate_limited`(`Retry-After` 포함) | 다시 할 수 있는 시각과 다시 시도 |
| 503 | `github_unavailable` | 다시 시도 |
