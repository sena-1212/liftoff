상위: spec/user-onboarding-1-signup-approval.md

# user-onboarding-1-signup-approval

## 바뀌는 파일
서버
- `internal/store/migrations/0012_users_and_sessions.sql` — `users`, `sessions`, `user_status_changes`
- `internal/store/users.go`, `internal/store/sessions.go`와 시험 `internal/store/users_test.go`, `internal/store/sessions_test.go`
- `internal/github/login.go`, `internal/github/login_test.go` — GitHub 로그인 주소 만들기, 코드 교환, 사용자 조회
- `internal/api/login.go`, `internal/api/users.go`, `internal/api/session.go`와 시험 `internal/api/login_test.go`, `internal/api/users_test.go`
- `internal/api/api.go` — `/api/` 경로 등록
- `internal/store/machines.go` — 토큰 만들기를 세션과 함께 쓰게 함수로 뺀다
- `cmd/liftoff-server/login.go`, `cmd/liftoff-server/login_test.go` — 필수 설정 읽기
- `cmd/liftoff-server/main.go`
- `cmd/liftoff-server/deliveries.go`, `cmd/liftoff-server/deliveries_test.go` → `cmd/liftoff-server/prune.go`, `cmd/liftoff-server/prune_test.go` — 하루 한 번 정리를 전달 기록과 세션이 함께 쓰게 한다
- `test/e2e/system_test.go` — 서버 환경 변수 네 개
- `go.mod`, `go.sum` — `golang.org/x/oauth2`

화면
- `web/` — 새 폴더. Vite + React + TypeScript
- `.gitignore`, `.dockerignore` — `web/node_modules`, `web/dist`, `web`

CI와 문서
- `.github/workflows/checks.yml` — 화면 검사 job, CodeQL에 `javascript-typescript`
- `.github/dependabot.yml` — `npm`(`/web`)
- `Makefile` — `web-dev`, `web-check`
- `docs/operations.md` — GitHub App 만들기, 로그인 설정, 로컬에서 화면 띄우기
- `docs/design.md` — 화면과 API를 한 주소에 둔다는 결정
- `plan/user-onboarding-1-signup-approval.md`, `units/user-onboarding.md`

## 작업 순서
- [x] 1. **사용자와 세션 저장.**
  - `users`: `github_id`(유일), `github_login`, `avatar_url`, `status`, 시각. 로그인은 `INSERT ... ON CONFLICT (github_id) DO UPDATE`로 이름과 사진만 갱신한다.
  - 상태 바꾸기는 사용자 행을 잠근 트랜잭션에서 하고, 실제로 바뀌었을 때만 `user_status_changes`에 대상·처리한 관리자·시각을 남긴다.
  - `sessions`: 세션 값의 SHA-256 해시가 키다. 세션 값은 `IssueMachineToken`처럼 32바이트 난수다. 조회는 세션과 사용자를 한 번에 읽고, 7일·30일 조건을 DB 시각으로 검사한다. 마지막 사용 시각은 1시간이 지났을 때만 갱신한다(요청마다 쓰지 않는다).
  - 파일: `internal/store/migrations/0012_users_and_sessions.sql`, `internal/store/users.go`, `internal/store/sessions.go`
  - 확인: `make test PKG=./internal/store/`(동시 가입, 이름 변경, 옛 이름을 가져간 다른 계정은 다른 사용자, 만료 두 가지, 상태 이력)
- [x] 2. **GitHub 로그인과 세션 API.**
  - `golang.org/x/oauth2`로 state와 PKCE(S256)를 쓴다. GitHub 호출은 10초로 제한하고, 토큰은 `GET /user`에만 쓰고 버린다. GitHub의 응답 본문은 오류 로그에 남기지 않는다.
  - state와 PKCE 값은 10분짜리 쿠키 `__Host-liftoff_login`에 두고 완료 요청에서 한 번 쓰고 지운다. 그래서 어느 서버가 완료 요청을 받아도 된다.
  - 세션 쿠키는 `__Host-liftoff_session`이다. 둘 다 `HttpOnly`·`Secure`·`SameSite=Lax`·`Path=/`다. 세션 쿠키의 `Max-Age`는 30일이라 브라우저를 닫아도 로그인이 이어진다.
  - 화면의 주소가 `http://localhost`면 두 쿠키 이름에서 `__Host-`만 뺀다. 이 접두어를 HTTP에서 거절하는 브라우저가 있다.
  - `/api/`는 `http.CrossOriginProtection`으로 감싸고 설정한 화면의 주소를 믿을 출처로 더한다. 거절은 기존 오류 형식의 403으로 답한다.
  - GitHub에 주는 완료 주소와 로그인 뒤 이동할 주소는 요청의 Host가 아니라 `LIFTOFF_WEB_URL`로만 만든다.
  - `api.New`의 인자는 그대로 두고, 화면의 주소·GitHub 설정·관리자 목록은 `ClientIPHeader`처럼 `Server`의 필드로 받는다. 비어 있으면 로그인과 관리자 권한이 모두 거절된다.
  - 파일: `internal/github/login.go`, `internal/api/login.go`, `internal/api/session.go`, `internal/api/api.go`, `go.mod`, `go.sum`
  - 확인: `make test PKG=./internal/github/`, `make test PKG=./internal/api/`(가짜 GitHub로 성공·취소·오류·지연·state 불일치·재사용, 로그인 쿠키가 없는 다른 브라우저의 완료 요청은 세션을 만들지 않음, 취소·오류·지연 때 사용자가 생기거나 바뀌지 않음, 다른 출처(`cross-site`, `same-site`, `Origin`만 다른 요청), 앞단이 Host를 바꿔도 설정한 화면의 `Origin`이면 통과, 주소에 따른 쿠키 이름과 속성, 서버 두 개에서 로그인 → 한쪽에서 로그아웃 → 같은 쿠키로 양쪽 401, 로그에 비밀값 없음)
- [x] 3. **사용자 관리 API.** 관리자 여부는 요청마다 설정의 ID 목록으로 판단하고 DB에 저장하지 않는다.
  - 파일: `internal/api/users.go`, `internal/api/api.go`
  - 확인: `make test PKG=./internal/api/`(401·403·409이고 401·403에 사용자 정보가 없음, 승인과 취소가 다른 서버의 다음 요청에 적용, 관리자 목록이 다른 서버 두 개로 설정에서 뺀 관리자가 403이고 저장된 상태로 돌아감, 먼저 가입해도 관리자가 아님, 운영자 토큰과 세션의 교차 사용)
- [x] 4. **서버 설정과 세션 정리.**
  - 필수: `LIFTOFF_WEB_URL`(`https://`, 또는 `http://localhost[:포트]`. 경로 없음), `LIFTOFF_GITHUB_CLIENT_ID`, `LIFTOFF_GITHUB_CLIENT_SECRET`, `LIFTOFF_ADMIN_GITHUB_IDS`(쉼표로 나눈 숫자 ID, 하나 이상). DB에 연결하기 전에 검사하고 오류에 값을 넣지 않는다.
  - 끝난 세션은 시작 때와 하루 한 번 지운다.
  - 파일: `cmd/liftoff-server/login.go`, `cmd/liftoff-server/main.go`, `cmd/liftoff-server/prune.go`, `cmd/liftoff-server/deliveries.go`, `test/e2e/system_test.go`
  - 확인: `make test`, `make lint`, `go vet -tags e2e ./test/e2e/`, `make e2e`는 배포 시험 하나로 서버가 뜨는지만
- [x] 5. **화면.**
  - React Router로 `/`와 `/admin/users`, TanStack Query로 서버 상태를 다룬다. 컴포넌트는 astryx이고 모든 의존성은 정확한 버전으로 고정한다.
  - `/`는 `/api/me`에 따라 로그인, 승인 대기, 승인 취소, 첫 화면을 보여 준다. 승인 대기 화면에는 로그인한 계정과 새로고침 버튼을 두고, 창으로 돌아와도 자동으로 다시 확인한다.
  - 로그인한 모든 화면의 위쪽에 계정과 로그아웃을 두고, 관리자에게만 사용자 관리 링크를 보인다. 승인 취소는 한 번 더 확인한다.
  - 사용자 관리는 상태별 탭으로 나누고 대기 탭을 먼저 연다. 관리자가 아닌 사용자가 `/admin/users`를 직접 열면 `/`로 보낸다.
  - 첫 화면에는 아직 없는 기능의 버튼을 두지 않는다.
  - 개발 서버는 `/api`를 로컬 서버로 넘겨 화면과 API를 한 주소로 만든다.
  - 사용자 목록은 상태마다 10명씩 보이고 현재 페이지를 주소의 `page`에 둔다.
  - 테마(라이트·다크·시스템 설정)는 위 막대에서 고르고 브라우저에만 저장한다. 첫 화면을 그리기 전에 적용하는 코드는 CSP 때문에 인라인이 아니라 `web/public/theme.js`로 둔다.
  - 파일: `web/`, `.gitignore`, `.dockerignore`, `Makefile`
  - 확인: `make web-check`(Biome, `tsc`, Vitest, 빌드). 상태별 화면, 새로고침, 로그인 오류 문구, 대기 탭 먼저와 상태별 조회, 관리자가 아닌 사용자의 `/admin/users`, 승인·취소, 페이지 이동(주소, 마지막 페이지를 넘을 때, 비었을 때, 실패), 서버 오류
- [ ] 6. **CI와 문서.**
  - CodeQL의 `javascript-typescript`는 Go와 빌드 방식이 달라 job을 나눈다.
  - 화면 검사는 기존 `changes` 조건을 따르고 `npm ci --ignore-scripts`로 설치한다. 액션은 커밋 SHA로 고정한다.
  - 파일: `.github/workflows/checks.yml`, `.github/dependabot.yml`, `docs/operations.md`, `docs/design.md`
  - 확인: `actionlint`, PR에서 새 job과 CodeQL 통과
- [ ] 7. **실제 확인과 리뷰.**
  - 사용자가 개발용 GitHub App을 만든다(권한 없음, 웹훅 끔, 완료 주소 `http://localhost:5173/api/auth/github/callback`). 비밀값은 사용자가 직접 환경 변수로 넣고 저장소에 쓰지 않는다.
  - Chrome이나 Firefox에서 `http://localhost:5173`으로 연다. `127.0.0.1`로 열거나 Safari를 쓰면 쿠키가 맞지 않아 로그인이 안 될 수 있다.
  - GitHub 계정은 관리자용과 일반 사용자용 두 개가 필요하다. 브라우저 프로필을 나눠 동시에 로그인한다.
  - 브라우저에서 가입 → 대기 → 승인 → 첫 화면 → 승인 취소 → 로그아웃을 확인한다.
  - 새 컨텍스트에서 코드 리뷰를 받고, PR은 초안으로 올려 머지는 사용자가 정한다.
  - 파일: `plan/user-onboarding-1-signup-approval.md`, `units/user-onboarding.md`
  - 확인: `check-spec`, PR CI

## 테스트
| 완료 기준 | 시험 |
|---|---|
| 가입 한 번, 이름 변경, 상태 이력 | `internal/store/users_test.go` |
| 세션 만료, 해시 저장 | `internal/store/sessions_test.go` |
| 로그인 성공·실패, 완료 주소 재사용, 되돌아갈 주소, 쿠키 속성, 로그 | `internal/api/login_test.go` |
| 권한, 다른 출처, 여러 서버, 교차 사용 | `internal/api/users_test.go` |
| 필수 설정, 설정 없이 `machine add` 동작 | `cmd/liftoff-server/login_test.go` |
| 네 화면 | `web/` 안의 Vitest |
| 실제 GitHub 로그인 | 7번의 브라우저 확인 |

전체 확인: `make dev-up` 뒤 `make test`, `make lint`, `make web-check`.

## 결정·메모
- GitHub App의 사용자 로그인을 쓴다. 3단위의 저장소 연결이 같은 앱을 쓴다.
- 세션 값과 로그인 상태를 DB와 쿠키에만 두므로 서버를 여러 대로 늘려도 바꿀 것이 없다.
- 마지막 사용 시각을 1시간 간격으로 갱신하므로 세션은 마지막 사용 뒤 6일 23시간에서 7일 사이에 끝난다. 7일을 넘기지 않으므로 완료 기준을 지키고, 요청마다 DB에 쓰지 않는다.
- 다른 출처 거절은 Go 표준 검사만 쓴다. 출처 헤더가 없는 요청은 통과하지만, 다른 사이트에서 보낸 POST에는 `SameSite=Lax` 때문에 세션 쿠키가 붙지 않는다.
- 로그인 쿠키가 하나라, 탭 두 개에서 동시에 로그인을 시작하면 먼저 연 탭은 다시 시도해야 한다.
- 로그인 완료 요청은 우리 쪽 오류여도 JSON이 아니라 `login_error=server`로 화면에 돌려보낸다. 브라우저 주소창으로 여는 요청이라 사용자가 오류 본문을 그대로 보게 된다.
- 관리자 여부를 DB에 복사하지 않는다. 설정에서 빼면 재시작 뒤 바로 관리자가 아니다.
- 화면 형식 검사는 Biome를 쓴다. 형식과 린트를 도구 하나로 하고 TypeScript 버전에 묶이지 않는다.
- 로그인 설정이 필수라서, 이 PR이 들어간 이미지로 운영 서버를 갱신하려면 2단위의 인프라 작업(운영용 GitHub App, 설정 네 개)이 먼저 필요하다. 그 전에는 운영 서버를 이전 이미지로 둔다.
- 새 테이블만 더하므로 이전 이미지로 되돌려도 DB는 호환된다.
- 1~4는 Fable 5.2, 5~6은 Opus 5.5 별도 세션에 맡기고, 리뷰는 작성자와 다른 새 세션이 한다.
- 사용자 목록은 번호로 바로 갈 수 있게 전체 인원을 세고 OFFSET으로 나눈다. 관리자만 보는 작은 목록이라 충분하다. 배포 기록은 지금처럼 `before`로 이어 읽는다.
- `/api/` 요청은 15초로 제한한다. DB가 응답 없이 멈춰도 로그인은 `login_error=server`로, 다른 요청은 500으로 끝난다. GitHub의 10초보다 길고, 화면이 기다리는 시간과 종료 대기(각 15초)를 넘지 않는다.
- 관리자만 쓰는 사용자 관리 화면은 파일을 따로 받는다. 받지 못하면(새 버전 배포로 옛 파일이 없어졌을 때 포함) 오류 화면에서 새로고침하게 한다.

### API 계약
서버(1~4)와 화면(5)이 함께 따르는 기준이다.

| 요청 | 응답 |
|---|---|
| `GET /api/auth/github/login` | GitHub로 이동 |
| `GET /api/auth/github/callback` | 성공하면 `/`, 실패하면 `/?login_error=cancelled\|expired\|github\|server`로 이동 |
| `POST /api/auth/logout` | 204 |
| `GET /api/me` | 200 `{login, avatar_url, status, admin}`. `status`는 `pending`·`approved`·`revoked`. 로그인 전이면 401 |
| `GET /api/admin/users?status=&page=&limit=` | 200 `{users: [{id, login, avatar_url, status, admin, created_at}], total}`. 최신순, `page`는 1부터, `limit`은 기본 10·최대 200. `total`은 같은 조건의 전체 인원이고, 마지막보다 큰 `page`는 빈 목록이다. 범위를 벗어난 값은 400 |
| `POST /api/admin/users/{id}/approve`, `/revoke` | 200 바뀐 사용자. 이미 그 상태면 그대로 200. 관리자이거나 승인된 적 없는 사용자의 취소는 409, 없는 사용자는 404 |

오류 본문은 기존 형식(`error.code`, `error.message`)이다. 관리자의 `status`는 저장된 값과 상관없이 `approved`로 내려 주고, 목록의 상태별 조회도 같은 기준을 쓴다. `/api/` 응답에는 `Cache-Control: no-store`를 붙인다.
