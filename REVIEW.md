# REVIEW.md

이 저장소의 PR을 리뷰할 때 지킬 규칙이에요. 리뷰 에이전트는 기본 브랜치의 이 파일을 읽고, 규칙을 쓴 지적에 `[R-01]`처럼 ID를 붙여요. 코드를 봐도 알 수 없는 것만 짧게 적어요.
Review rules for this repository. The review agent reads this file from the default branch and tags findings with rule IDs such as `[R-01]`.

## 심각도 / Severity

아래는 blocking이다.
- 다른 사용자의 앱·배포·로그·저장소가 보이거나 바뀐다. 로그인·승인·관리자 확인을 건너뛴다.
- 비밀값(토큰, 키, 레지스트리 암호)이 로그·DB·API 응답·화면에 평문으로 남는다. DB의 암호문과 해시는 괜찮다.
- 서비스 중인 앱이 배포·롤백·서버 재시작 때문에 끊긴다. 뒤늦은 작업이 이전 버전을 다시 서비스한다.
- 서버 여러 대에서 돌릴 때 앱의 배포 순서·상태가 어긋나거나, 한 앱의 작업이 동시에 실행된다.
- 데이터를 잃는다. 배포한 뒤 이전 이미지로 되돌리면 서버가 동작하지 않는다.
- PR에서 온 코드가 비밀값이나 쓰기 권한을 가진 워크플로에서 실행된다.
- 사용자가 넣은 값이나 사용자의 Dockerfile·앱이 서버·앱 VM·빌더에서 우리 권한으로 명령을 실행하거나, 클라우드 자격 증명·Docker API·다른 앱의 네트워크에 닿는다.

blocking에는 문제가 생기는 입력이나 순서, 그 결과, 근거가 되는 `파일:줄`을 적는다. diff에 없는 코드에 달린 문제라 확인하지 못했으면 무엇을 확인해야 하는지 적고 suggestion으로 남긴다. 보안과 데이터 손실은 확인하지 못했어도 등급을 낮추지 않는다.

아래는 아무리 커도 minor다.
- 동작이 같은 코드의 구조·중복 제안. 단, R-11은 예외다.
- 화면의 문구·여백·색. 단, 잘못된 상태나 다른 앱의 정보를 보이면 minor가 아니다.
- 주석과 문서의 표현. 단, 운영 절차(`docs/operations.md`)의 순서나 명령이 틀리면 suggestion 이상이다.

## 보고하지 않을 것 / Do not report

- PR의 CI가 막는 것: Go vet·golangci-lint(gosec 포함), 화면의 biome·타입 검사, hadolint, gitleaks, govulncheck, 새 의존성의 high 이상 취약점. 단, PR이 `#nosec`·`//nolint`나 `.golangci.yml`·`.gitleaksignore`·`.trivyignore.yaml`에 예외를 더하면 이유가 맞는지 본다.
- `.github/pr-review/history.md`의 내용. 스크립트가 만든다.
- `.agents/skills/`와 `.github/pr-review/*.py`에 테스트가 없다는 것. `sena-1212/review-skills`에서 받은 사본이고 테스트는 그쪽에 있다. 동작 버그는 보고한다.
- 원인이 분명한 버그 수정, 문구 수정, 동작이 그대로인 변경에 spec·plan 문서가 없다는 것. `AGENTS.md`가 문서 없이 하도록 정했다.
- 토큰 API(`/apps/...`)가 앱 주인을 확인하지 않는다는 것. 운영 토큰으로만 쓰고 없앨 예정이다. 사용자 API(`/api/...`)에는 해당하지 않는다.

## 규칙 / Rules

- **R-01** · `internal/store/**`, `internal/queue/**`, `internal/remote/**` · 앱의 순서·상태를 서버 메모리에 두지 않는다. 앱 작업의 결과를 적을 때는 차례를 잡은 세대(`generation`)가 그대로인지 같은 트랜잭션에서 확인한다. 외부 빌드의 ID·종료·사용 시간 기록(`RecordBuild`, `CompleteBuild`)과 에이전트 명령의 결과 기록(`FinishCommand`, 명령 상태와 에이전트 인스턴스로 확인)은 차례가 넘어간 뒤에도 적어야 하므로 예외다. · 서버 A가 멈춘 사이 B가 차례를 넘겨받고 A가 깨어나는 경우를 따라가 본다. · `docs/design.md` "지킬 것", `internal/queue/turn.go`
- **R-02** · `internal/store/**`, `internal/queue/**` · 여러 서버가 함께 판단하는 시각(임대, 만료, 순서)은 서버의 `time.Now()`가 아니라 DB 시각을 쓴다. SQL에 `Store.Now()`를 넘기고 `coalesce(..., now())`로 받는다. 행 잠금을 기다린 뒤 만료·기한을 판단하면 `now()`(트랜잭션 시작 시각) 대신 `clock_timestamp()`나 `statement_timestamp()`를 쓴다. 서버 하나 안에서 걸린 시간을 재거나 표시만 정하는 시각은 예외다. · 새 시각 비교마다 어느 쪽 시계인지 본다. · `internal/store/store.go`의 `Clock`
- **R-03** · `internal/agent/**` · 서버의 허락을 받아 멈춘 컨테이너를 다시 시작하는 호출은 제한 시간을 허락 기한(`asked + grantWindow`)에 묶는다. 새 제한 시간으로 시작하면 다른 서버가 전환한 뒤 옛 컨테이너가 뒤늦게 뜬다. 삭제와 정리는 지우기 직전에 허락 기한과 프록시 대상을 다시 보면 된다. 앱 일시 중지·삭제(`retire`)는 기한 안에 시작했으면 기한을 넘겨도 끝까지 지우는 것이 맞다. · 허락 뒤의 호출이 쓰는 context를 확인한다. · #10
- **R-04** · `internal/agent/**`, `internal/deploy/**`, `internal/remote/**` · `deploy.Failf`는 "확실히 실패했고 서비스에 영향이 없다"는 뜻이다. 시간 초과, 취소, 연결 끊김처럼 이미 실행됐을 수 있는 오류를 `Failf`로 바꾸지 않는다. 조회 실패를 "없음"으로 보고 지우거나 다시 만들지도 않는다. 빌드와 이미지 받기처럼 서비스 중인 앱을 건드리지 않는 단계의 시간 초과는 `Failf`가 맞다. · 새 `Failf`마다 상대가 요청을 처리했을 가능성을 본다. · `internal/deploy/deploy.go`의 `Failure`, #8
- **R-05** · `internal/protocol/**`, `internal/agent/**`, `internal/api/agent.go`, `internal/queue/**` · 서버를 먼저 올리고 에이전트를 나중에 올린다. 새 서버와 이전 에이전트가 함께 도는 동안에도 배포가 되어야 한다. 새 필드가 없는 요청과 이전 에이전트가 모르는 명령을 처리한다. · 새 필드가 비었을 때의 경로와 그 시험을 찾는다. · `docs/operations.md` "업그레이드 순서", #5, #31
- **R-06** · `internal/store/migrations/**` · 이전 서버 이미지가 새 스키마에서 그대로 동작해야 한다. 되돌릴 때 이미지만 되돌리고 Down은 돌리지 않는다. 새 열은 NULL이나 기본값을 허용하고, 열을 없애거나 뜻을 바꾸는 일은 다음 출시로 나눈다. 이전 서버가 모르는 상태·종류 값은 스위치로 끈 채 출시하고 모든 서버를 바꾼 뒤 켠다. · 이전 코드의 INSERT·SELECT와, 새 값이 든 행을 이전 서버가 읽을 때를 본다. · `docs/operations.md`의 되돌리기 설명
- **R-07** · `internal/store/migrations/**` · 이미 행이 쌓인 표의 인덱스는 `-- +goose NO TRANSACTION`과 `CREATE INDEX CONCURRENTLY`로 만들고, 앞에 `DROP INDEX CONCURRENTLY IF EXISTS`를 둔다. 많은 행을 지우거나 고치는 일은 나눠서 한다. · `CREATE INDEX`마다 표가 이 마이그레이션에서 새로 만든 것인지 본다. · #28, #29
- **R-08** · `internal/awsbuild/**`, `internal/dockerrt/**`, `internal/agent/**`, `internal/logship/**`, `internal/buildscript/**`, `internal/deploy/**` · 빌드 출력과, 비밀값이 섞일 수 있는 도구(git, docker build, 레지스트리 로그인)의 오류는 `deploy.LogStream`이나 `Redact`로 가린 뒤 저장하고 내보낸다. 자르기 전에 가린다. 먼저 자르면 경계에 걸린 비밀값의 조각이 남는다. 로그를 끈 CodeBuild 빌드의 실패 요약(`build.sh`의 `failure_output`)은 자른 뒤 가리며, 받아들인 한계다. · 원문이 로그·DB·응답으로 가는 길을 따라가 본다. 새 비밀값은 `Secrets`에 넣었는지 본다. · #51, #76
- **R-09** · `internal/queue/**`, `internal/store/**` · 빌드 출력처럼 밖에서 온 글을 DB에 넣기 전에 NUL과 잘못된 UTF-8을 지운다. PostgreSQL이 거절하면 배포 결과를 기록하지 못한다. · 새로 저장하는 문자열이 어디서 오는지 본다. · #30
- **R-10** · `internal/api/**`, `internal/store/**`, `internal/queue/requests.go` · 사용자 API에서 다른 사용자의 것, 삭제를 마친 것, 없는 것은 모두 같은 404로 답한다. 주인은 SQL 조건이나, 같은 트랜잭션에서 잠근 앱 행으로 확인한다. 요청에 든 앱·배포·설치 ID를 주인 확인 없이 쓰지 않는다. 실패 이유는 코드와 가린 세부값만 낸다. 상태를 바꾸는 경로는 GET으로 만들지 않는다(`CrossOriginProtection`은 GET을 막지 않는다. `state`를 확인하는 로그인 콜백은 예외). · 새 `/api/` 경로는 `requireOwner`·`requireApproved`·`requireAdmin`(승인 전에도 필요한 본인 정보는 `requireUser`) 가운데 맞는 것을, 그 밖의 경로는 운영 토큰·웹훅 서명·에이전트 토큰·빌드 토큰 가운데 하나를 확인하는지 본다(로그인·로그아웃과 `/healthz`는 예외). · `internal/api/api.go`, `spec/deploy-history-1-list.md` 요구 14
- **R-11** · `internal/**`, `cmd/**` · 특정 클라우드의 SDK와 이름은 그 클라우드의 빌더 패키지(지금은 `internal/awsbuild`)와 조립하는 `cmd/`에만 둔다. 비밀값을 가리는 형식(`internal/deploy/redact.go`), 주석, 시험 코드는 예외다. 다른 클라우드나 빌드 방식을 더할 때 배포 흐름(`internal/deploy`)을 고치지 않아도 되어야 한다. · 새 import와 `internal/deploy`의 클라우드별 분기를 본다. · `AGENTS.md`, `docs/design.md` "지킬 것"
- **R-12** · `**/*_test.go`, `test/e2e/**`, `web/src/**/*.test.*` · 시험이 보던 성질을 PR이 없애거나 약하게 바꾸면 지적한다(정확한 값에서 "비어 있지 않음"으로, 거절 사례 삭제 등). 고정 sleep과 걸린 시간으로 판정하지 않고 상태를 기다린다. · 지운 단언마다 같은 성질을 보는 다른 시험을 찾는다. · #43, #44, #46, #66, #68
- **R-13** · `**`(새로 더한 파일), `.github/scripts/changed-groups.sh` · CI는 이 스크립트가 아는 경로만 검사하고 게시한다. 모르는 경로를 빌드나 시험이 읽게 되면 그 파일을 바꾼 PR이 검사를 건너뛴다. · 스크립트가 아는 곳은 `cmd/`, `internal/`, `test/`, `web/`, `.github/`의 workflows·actions·scripts와 루트의 Go·Docker·Makefile·Trivy 설정이다. 그 밖의 파일을 빌드나 시험이 읽게 하면서 스크립트를 고치지 않았으면 지적한다. · #55
- **R-14** · `web/**` · 새 API를 쓰는 화면은 서버를 먼저 출시해야 한다. 새 외부 주소를 부르면 `liftoff-infra`의 CSP를 먼저 고쳐야 한다. PR 본문에 그 순서가 없으면 지적한다. · 새 `/api/` 경로와 새 외부 주소를 찾는다. · `docs/operations.md` "화면 공개와 되돌리기"
- **R-15** · `internal/dockerrt/**`, `internal/kamalproxy/**`, `internal/awsbuild/**`, `internal/buildscript/**`, `internal/api/**` · 사용자가 정하는 값(앱 이름, 브랜치, 저장소 주소, 헬스체크 경로, 커밋 메시지)은 셸 문자열에 이어 붙이지 않고 독립 인자나 환경 변수로 넘기며, 옵션으로 읽히지 않게 `--` 뒤에 두거나 앞의 `-`를 거절한다. · 새 값이 입력에서 `exec`·`sh -c`·스크립트까지 가는 길을 따라가 본다. · `internal/dockerrt/builder.go`의 `fetchSource`, `internal/api/apps.go`의 `validBranch`
- **R-16** · `internal/dockerrt/**`, `internal/awsbuild/**`, `internal/buildscript/**` · 앱 컨테이너의 격리(앱별 네트워크, `no-new-privileges`, 메모리·CPU·프로세스 한도)를 풀거나 호스트 마운트·Docker 소켓·privileged를 더하지 않는다. 운영 설정 `LIFTOFF_APP_ALLOW_PRIVILEGE_ESCALATION`은 예외다. 외부 빌더(`internal/buildscript`, `internal/awsbuild`)는 사용자의 Dockerfile이 도는 동안 자격 증명 주소와 Docker API를 막아 둔다. 에이전트 빌드의 차단은 앱 VM 설정(`liftoff-infra`)이 맡는다. · 컨테이너 생성 옵션과 `credential_access`·`iptables` 순서가 바뀌었는지 본다. · `internal/dockerrt/runtime.go`의 `Start`, `internal/buildscript/build.sh`의 `main`
- **R-17** · `internal/store/**`, `internal/queue/**`, `internal/remote/**`, `internal/api/**`, `internal/appaccess/**` · DB 트랜잭션이나 행 잠금을 잡은 채 GitHub·AWS·Docker·에이전트의 응답을 기다리지 않는다. 서버의 DB 연결은 기본 8개라 몇 건만 기다려도 API와 임대 갱신이 멈춘다. · `Begin`과 `Commit` 사이의 외부 호출을 찾는다. · `internal/store/store.go`의 `defaultMaxConns`, `internal/api/githubtoken.go`의 `refreshGitHubToken`
- **R-18** · `internal/agent/**`, `internal/deploy/**`, `internal/dockerrt/**`, `internal/kamalproxy/**`, `internal/remote/**` · e2e는 CI에서 돌지 않는다. 배포·롤백·프록시·에이전트의 동작을 바꾼 PR은 본문의 Test plan에 관련 `make e2e RUN=...` 결과가 있어야 한다. 없으면 suggestion이다. · PR 본문을 본다. · `.github/workflows/checks.yml`의 `typecheck`

## 검사 / Checks

- `bash scripts/check.sh`: Go vet, 화면 형식·타입 검사. DB와 Docker가 필요 없다.
- `make test`: Go 시험. 먼저 `make dev-up`으로 PostgreSQL을 띄운다. 일부만: `make test PKG=./internal/queue/ RUN=TestName`
- `make lint`: CI와 같은 golangci-lint. Docker가 필요하다.
- `make web-check`: 화면 형식·타입 검사, 시험, 빌드.
- `make e2e RUN=<시험 이름>`: 배포·롤백·프록시·에이전트를 바꿨을 때. Docker가 필요하다.
