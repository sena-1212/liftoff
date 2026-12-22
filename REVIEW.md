# REVIEW.md

이 저장소의 PR을 리뷰할 때 지킬 규칙이에요. 리뷰 에이전트는 기본 브랜치의 이 파일을 읽고, 규칙을 쓴 지적에 `[R-01]`처럼 ID를 붙여요. 코드를 봐도 알 수 없는 것만 짧게 적어요.
Review rules for this repository. The review agent reads this file from the default branch and tags findings with rule IDs such as `[R-01]`.

## 심각도 / Severity

아래는 blocking이다.
- 다른 사용자의 앱·배포·로그·저장소가 보이거나 바뀐다. 로그인·승인·관리자 확인을 건너뛴다.
- 비밀값(토큰, 키, 레지스트리 암호)이 로그·DB·API 응답·화면에 남는다.
- 서비스 중인 앱이 배포·롤백·서버 재시작 때문에 끊긴다. 뒤늦은 작업이 이전 버전을 다시 서비스한다.
- 서버 여러 대에서 돌릴 때 앱의 배포 순서·상태가 어긋나거나, 한 앱의 작업이 동시에 실행된다.
- 데이터를 잃는다. 배포한 뒤 이전 이미지로 되돌리면 서버가 동작하지 않는다.
- PR에서 온 코드가 비밀값이나 쓰기 권한을 가진 워크플로에서 실행된다.

아래는 아무리 커도 minor다.
- 화면의 문구·여백·색. 단, 잘못된 상태나 다른 앱의 정보를 보이면 minor가 아니다.
- 주석과 문서의 표현. 단, 운영 절차(`docs/operations.md`)의 순서나 명령이 틀리면 suggestion 이상이다.

## 보고하지 않을 것 / Do not report

- CI가 막는 것: Go 형식·vet·golangci-lint(gosec 포함), 화면의 biome·타입 검사, hadolint, gitleaks, govulncheck, 이미지 취약점.
- `.agents/skills/`와 `.github/pr-review/*.py`에 테스트가 없다는 것. `sena-1212/review-skills`에서 받은 사본이고 테스트는 그쪽에 있다. 동작 버그는 보고한다.
- 원인이 분명한 버그 수정, 문구 수정, 동작이 그대로인 변경에 spec·plan 문서가 없다는 것. `AGENTS.md`가 문서 없이 하도록 정했다.
- 토큰 API(`/apps/...`)가 앱 주인을 확인하지 않는다는 것. 운영 토큰으로만 쓰고 없앨 예정이다. 사용자 API(`/api/...`)에는 해당하지 않는다.

## 규칙 / Rules

- **R-01** · `internal/store/**`, `internal/queue/**`, `internal/remote/**` · 앱의 순서·상태를 서버 메모리에 두지 않는다. 앱 작업의 결과를 적을 때는 차례를 잡은 세대(`generation`)가 그대로인지 같은 트랜잭션에서 확인한다. · 서버 A가 멈춘 사이 B가 차례를 넘겨받고 A가 깨어나는 경우를 따라가 본다. · `docs/design.md` "지킬 것", `internal/queue/turn.go`
- **R-02** · `internal/store/**`, `internal/queue/**` · 여러 서버가 함께 판단하는 시각(임대, 만료, 순서)은 서버의 `time.Now()`가 아니라 DB 시각을 쓴다. SQL에 `Store.Now()`를 넘기고 `coalesce(..., now())`로 받는다. · 새 시각 비교마다 어느 쪽 시계인지 본다. · `internal/store/store.go`의 `Clock`
- **R-03** · `internal/agent/**` · 서버의 허락을 받아 멈춘 컨테이너를 다시 시작하는 호출은 제한 시간을 허락 기한(`asked + grantWindow`)에 묶는다. 새 제한 시간으로 시작하면 다른 서버가 전환한 뒤 옛 컨테이너가 뒤늦게 뜬다. 삭제와 정리는 지우기 직전에 허락 기한과 프록시 대상을 다시 보면 된다. · 허락 뒤의 호출이 쓰는 context를 확인한다. · #10
- **R-04** · `internal/agent/**`, `internal/deploy/**`, `internal/remote/**` · `deploy.Failf`는 "확실히 실패했고 서비스에 영향이 없다"는 뜻이다. 시간 초과, 취소, 연결 끊김처럼 이미 실행됐을 수 있는 오류를 `Failf`로 바꾸지 않는다. · 새 `Failf`마다 상대가 요청을 처리했을 가능성을 본다. · `internal/deploy/deploy.go`의 `Failure`, #8
- **R-05** · `internal/protocol/**`, `internal/agent/**`, `internal/api/agent.go`, `internal/queue/**` · 서버를 먼저 올리고 에이전트를 나중에 올린다. 새 서버와 이전 에이전트가 함께 도는 동안에도 배포가 되어야 한다. 새 필드가 없는 요청과 이전 에이전트가 모르는 명령을 처리한다. · 새 필드가 비었을 때의 경로와 그 시험을 찾는다. · `docs/operations.md` "업그레이드 순서", #5, #31
- **R-06** · `internal/store/migrations/**` · 이전 서버 이미지가 새 스키마에서 그대로 동작해야 한다. 되돌릴 때 이미지만 되돌리고 Down은 돌리지 않는다. 새 열은 NULL이나 기본값을 허용하고, 열을 없애거나 뜻을 바꾸는 일은 다음 출시로 나눈다. · 이전 코드의 INSERT·SELECT가 깨지지 않는지 본다. · `docs/operations.md`의 되돌리기 설명
- **R-07** · `internal/store/migrations/**` · 이미 행이 쌓인 표의 인덱스는 `-- +goose NO TRANSACTION`과 `CREATE INDEX CONCURRENTLY`로 만들고, 앞에 `DROP INDEX CONCURRENTLY IF EXISTS`를 둔다. 많은 행을 지우거나 고치는 일은 나눠서 한다. · `0022`, `0024`와 비교한다. · #28, #29
- **R-08** · `internal/awsbuild/**`, `internal/dockerrt/**`, `internal/agent/**`, `internal/logship/**`, `internal/deploy/**` · 빌드 출력과 외부 도구의 오류는 `deploy.LogStream`이나 `Redact`로 가린 뒤 저장하고 내보낸다. 자르기 전에 가린다. 먼저 자르면 경계에 걸린 비밀값의 조각이 남는다. · 원문이 로그·DB·응답으로 가는 길을 따라가 본다. 새 비밀값은 `Secrets`에 넣었는지 본다. · #51, #76
- **R-09** · `internal/queue/**`, `internal/store/**` · 빌드 출력처럼 밖에서 온 글을 DB에 넣기 전에 NUL과 잘못된 UTF-8을 지운다. PostgreSQL이 거절하면 배포 결과를 기록하지 못한다. · 새로 저장하는 문자열이 어디서 오는지 본다. · #30
- **R-10** · `internal/api/**`, `internal/store/userdeployments.go` · 다른 사용자의 것, 지운 것, 없는 것은 모두 같은 404로 답한다. 주인 조건은 조회 뒤 비교가 아니라 SQL에 둔다. 실패 이유는 코드와 가린 세부값만 내고 내부 오류 문구는 내지 않는다. · 새 경로가 `requireOwner`·`requireApproved`·`requireAdmin` 가운데 맞는 것을 쓰는지 본다. · `docs/design.md`
- **R-11** · `internal/**`, `cmd/**` · 특정 클라우드의 SDK와 이름은 그 클라우드의 빌더 패키지(지금은 `internal/awsbuild`)와 조립하는 `cmd/`에만 둔다. 다른 클라우드나 빌드 방식을 더할 때 배포 흐름(`internal/deploy`)을 고치지 않아도 되어야 한다. · `grep -rl aws-sdk-go --include=*.go .` · `AGENTS.md`, `docs/design.md` "지킬 것"
- **R-12** · `**/*_test.go`, `test/e2e/**`, `web/src/**/*.test.*` · 시험이 보던 성질을 PR이 없애거나 약하게 바꾸면 지적한다(정확한 값에서 "비어 있지 않음"으로, 거절 사례 삭제 등). 고정 sleep과 걸린 시간으로 판정하지 않고 상태를 기다린다. · 지운 단언마다 같은 성질을 보는 다른 시험을 찾는다. · #43, #44, #46, #66, #68
- **R-13** · `.github/workflows/**`, `.github/actions/**`, `.github/scripts/**` · 새로 생긴 경로를 `changed-groups.sh`가 모르면 검사와 게시를 건너뛴다. 빌드나 시험이 읽는 새 파일·폴더를 더하는 PR은 이 스크립트도 고친다. · 새 최상위 파일이 `case` 가운데 하나에 걸리는지 본다. · #55
- **R-14** · `web/**` · 새 API를 쓰는 화면은 서버를 먼저 출시해야 한다. 새 외부 주소를 부르면 `liftoff-infra`의 CSP를 먼저 고쳐야 한다. PR 본문에 그 순서가 없으면 지적한다. · 새 `/api/` 경로와 새 외부 주소를 찾는다. · `docs/operations.md` "화면 공개와 되돌리기"

## 검사 / Checks

- `bash scripts/check.sh`: Go vet, 화면 형식·타입 검사. DB와 Docker가 필요 없다.
- `make test`: Go 시험. 먼저 `make dev-up`으로 PostgreSQL을 띄운다. 일부만: `make test PKG=./internal/queue/ RUN=TestName`
- `make lint`: CI와 같은 golangci-lint. Docker가 필요하다.
- `make web-check`: 화면 형식·타입 검사, 시험, 빌드.
- `make e2e RUN=<시험 이름>`: 배포·롤백·프록시·에이전트를 바꿨을 때. Docker가 필요하다. CI에서는 돌지 않으므로, 이 부분을 바꾼 PR은 본문의 Test plan에 결과가 있어야 한다.
