# REVIEW.md

이 저장소의 PR을 리뷰할 때 지킬 규칙이에요. 리뷰 에이전트는 기본 브랜치의 이 파일을 읽고, 규칙을 쓴 지적에 `[R-01]`처럼 ID를 붙여요. 코드를 봐도 알 수 없는 것만 짧게 적어요.
Review rules for this repository. The review agent reads this file from the default branch and tags findings with rule IDs such as `[R-01]`.

## 심각도 / Severity

결과가 아래에 들면 blocking이다.
- 기능이 동작하지 않거나 틀린 결과를 보인다(오류, 멈춘 화면, 잘못된 값).
- 다른 사용자의 앱·배포·로그·저장소가 보이거나 바뀐다. 로그인·승인·관리자 확인을 건너뛴다.
- 비밀값(토큰, 키, 레지스트리 암호)이 로그·DB·API 응답·화면에 평문으로 남는다. DB의 암호문과 해시는 괜찮다.
- 서비스 중인 앱이 배포·롤백·서버 재시작 때문에 끊긴다. 뒤늦은 작업이 이전 버전을 다시 서비스한다.
- 서버 여러 대에서 앱의 배포 순서·상태가 어긋나거나, 한 앱의 작업이 동시에 실행된다.
- 데이터를 잃는다. 배포한 뒤 이전 이미지로 되돌리면 서버가 동작하지 않는다.
- PR에서 온 코드가 비밀값이나 쓰기 권한을 가진 워크플로에서 실행된다.
- 사용자가 넣은 값, Dockerfile, 앱이 우리 권한으로 명령을 실행하거나 클라우드 자격 증명·Docker API·다른 앱의 네트워크에 닿는다.

그 밖의 문제와 규칙 위반은 suggestion이다. 규칙을 어긴 결과가 위 목록에 들면 blocking이다.

아래는 minor다.
- 동작이 같은 코드의 구조·중복 제안. R-11 위반은 suggestion이다.
- 화면의 문구·여백·색. 틀린 상태나 값을 보이면 minor가 아니다.
- 주석과 문서의 표현. `docs/operations.md`의 순서나 명령이 틀리면 suggestion 이상이다.

blocking에는 문제가 생기는 입력이나 순서, 그 결과, 근거가 되는 `파일:줄`을 적는다. diff 밖의 코드에 달려 있어 확정할 수 없으면 확인할 것을 적고 suggestion으로 둔다. 단, 보안과 데이터 손실은 위험한 코드가 diff에 보이면, 막아 주는 코드가 diff 밖에 있는지 몰라도 blocking으로 둔다.

## 보고하지 않을 것 / Do not report

- PR의 CI가 막는 것: Go vet·golangci-lint(gosec 포함), 화면의 biome·타입 검사, hadolint, gitleaks, govulncheck, 새 의존성의 high 이상 취약점. 단, 검사 예외(`#nosec`, `//nolint`, `.golangci.yml`, `.gitleaksignore`, `.trivyignore.yaml`)를 더하면 이유가 맞는지 본다.
- `.agents/skills/`와 `.github/pr-review/*.py`에 시험이 없다는 것. 다른 저장소에서 받은 사본이고 시험은 그쪽에 있다. 동작 버그는 보고한다.
- 원인이 분명한 버그 수정, 문구 수정, 동작이 그대로인 변경에 spec·plan 문서가 없다는 것.
- 토큰 API(`/apps/...`)가 앱 주인을 확인하지 않는다는 것. 운영 토큰으로만 부르고 없앨 예정이다. 사용자 API(`/api/...`)에는 해당하지 않는다.

## 규칙 / Rules

- **R-01** · `internal/store/**`, `internal/queue/**`, `internal/remote/**` · 앱의 순서·상태를 서버 메모리에 두지 않는다. 앱 작업의 결과는 세대(`generation`, 앱의 작업 차례가 바뀌거나 진행 중인 배포를 취소할 때 오르는 번호)가 그대로인지 같은 트랜잭션에서 확인하고 적는다. 차례가 넘어간 뒤에도 적어야 하는 `RecordBuild`, `CompleteBuild`, `FinishCommand`는 예외다. · 서버 A가 멈춘 사이 B가 차례를 넘겨받고 A가 깨어나는 경우를 따라가 본다. · `internal/queue/turn.go`
- **R-02** · `internal/store/**`, `internal/queue/**` · 여러 서버가 함께 판단하는 시각(임대, 만료, 순서)은 `time.Now()`가 아니라 DB 시각을 쓴다. `Store.Now()`는 운영에서 NULL이라 `coalesce($n, now())`에 넘기면 DB 시각이 된다. 행 잠금을 기다린 뒤 임대가 아직 유효한지 볼 때는 트랜잭션 시작 시각인 `now()` 대신 `clock_timestamp()`나 `statement_timestamp()`를 쓴다. 한 서버 안에서 걸린 시간을 재거나 표시만 정하는 시각은 예외다. · 새 시각 비교마다 어느 시계인지 본다. · `internal/store/store.go`의 `Clock`
- **R-03** · `internal/agent/**` · 에이전트가 서버의 허락(`grant`)을 받아 멈춘 컨테이너를 다시 시작할 때, 그 호출의 제한 시간은 허락 기한(`asked + grantWindow`)까지다. 새 제한 시간을 주면 다른 서버가 전환한 뒤 옛 컨테이너가 뜬다. 삭제와 정리는 지우기 직전에 기한과 프록시 대상을 다시 확인하면 되고, `retire`(앱 일시 중지·삭제)는 기한 안에 시작했으면 넘겨도 된다. · 허락 뒤의 호출이 쓰는 context를 본다. · #10
- **R-04** · `internal/agent/**`, `internal/deploy/**`, `internal/remote/**` · 결과를 모르는 일을 성공이나 실패로 단정하지 않는다. `deploy.Failf`는 "확실히 실패했고 서비스에 영향이 없다"는 뜻이므로, 시간 초과·취소·연결 끊김처럼 이미 실행됐을 수 있는 오류에는 쓰지 않는다. 조회 실패를 "없음"으로 보고 지우거나 다시 만들지 않는다. 빌드와 이미지 받기는 서비스 중인 앱을 건드리지 않으므로 시간 초과도 `Failf`가 맞다. · 새 `Failf`마다 상대가 요청을 처리했을 수 있는지 본다. · `internal/deploy/deploy.go`의 `Failure`
- **R-05** · `internal/protocol/**`, `internal/agent/**`, `internal/api/agent.go`, `internal/queue/**` · 서버를 먼저 올리고 에이전트를 나중에 올리므로, 새 서버와 이전 에이전트가 함께 도는 동안에도 배포가 되어야 한다. 새 필드가 없는 요청과, 이전 에이전트가 새 명령을 모른다고 답하는 경우를 처리한다. · 새 필드가 비었을 때의 경로와 그 시험을 찾는다. · `docs/operations.md` "업그레이드 순서"
- **R-06** · `internal/store/migrations/**` · 되돌릴 때 Down 없이 이미지만 되돌리므로, 이전 서버 이미지가 새 스키마에서 그대로 동작해야 한다. 새 열은 NULL이나 기본값을 허용하고, 열을 없애거나 뜻을 바꾸는 일은 다음 출시로 나눈다. 이전 서버가 모르는 상태·종류 값은 스위치로 끈 채 출시하고 모든 서버를 바꾼 뒤 켠다. · 이전 코드의 INSERT·SELECT와, 새 값이 든 행을 이전 서버가 읽을 때를 본다. · `docs/operations.md` "이미지 출시와 롤백"
- **R-07** · `internal/store/migrations/**` · 이미 행이 쌓인 표의 인덱스는 `-- +goose NO TRANSACTION`과 `CREATE INDEX CONCURRENTLY`로 만들고, 앞에 `DROP INDEX CONCURRENTLY IF EXISTS`를 둔다. 많은 행을 지우거나 고치는 일은 나눠서 한다. · `CREATE INDEX`마다 표를 본다. 이 마이그레이션에서 새로 만든 표면 해당하지 않는다. · #29
- **R-08** · `internal/awsbuild/**`, `internal/dockerrt/**`, `internal/agent/**`, `internal/logship/**`, `internal/buildscript/**`, `internal/deploy/**` · 빌드 출력과 git·docker build·레지스트리 로그인의 오류는 `deploy.LogStream`이나 `Redact`로 비밀값을 가린 뒤 저장하고 내보낸다. 먼저 자르면 경계에 비밀값 조각이 남으므로 가린 다음 자른다. `build.sh`의 `failure_output`이 자른 뒤 가리는 것은 받아들인 한계다. · 원문이 로그·DB·응답으로 가는 길을 따라가고, 새 비밀값을 `Secrets`에 넣었는지 본다. · #76
- **R-09** · `internal/queue/**`, `internal/store/**` · 빌드 출력처럼 밖에서 온 글은 NUL과 잘못된 UTF-8을 지우고 DB에 넣는다. PostgreSQL이 거절하면 배포 결과를 기록하지 못한다. · 새로 저장하는 문자열이 어디서 오는지 본다. · #30
- **R-10** · `internal/api/**`, `internal/store/**`, `internal/queue/requests.go` · 사용자 API는 요청에 든 앱·배포·설치 ID의 주인을 SQL 조건이나 같은 트랜잭션에서 잠근 앱 행으로 확인한다. 다른 사용자의 것, 삭제를 마친 것, 없는 것은 모두 같은 404로 답한다. 실패 이유는 내부 오류 문구 없이 코드와 가린 세부값만 낸다. · 새 조회·변경마다 주인 조건을 찾는다. · `spec/deploy-history-1-list.md` 요구 14
- **R-11** · `internal/**`, `cmd/**` · 특정 클라우드의 SDK와 이름은 그 클라우드의 빌더 패키지(지금은 `internal/awsbuild`)와 조립하는 `cmd/`에만 둔다. `internal/deploy/redact.go`의 비밀값 형식, 주석, 시험 코드는 예외다. · 새 import와 `internal/deploy`의 클라우드별 분기를 본다. · `docs/design.md` "지킬 것"
- **R-12** · `**/*_test.go`, `web/src/**/*.test.*` · 동작은 그대로인데 시험이 보던 성질을 없애거나 약하게 바꾸지 않는다(정확한 값을 "비어 있지 않음"으로 바꾸기, 거절 사례 삭제). PR이 밝힌 대로 동작이 바뀌었으면 새 동작을 보는 시험이 있으면 된다. · 지운 단언마다 같은 성질을 보는 다른 시험을 찾는다. · #46
- **R-13** · `**`(새로 더한 파일), `.github/scripts/changed-groups.sh` · CI는 이 스크립트가 아는 경로가 바뀔 때만 검사하고 게시한다. 아는 경로는 `cmd/`, `internal/`, `test/`, `web/`, `.github/`의 workflows·actions·scripts, 루트의 Go·Docker·Makefile·Trivy 설정이다. 빌드나 시험이 그 밖의 파일을 읽게 하면 스크립트도 고친다. · 새 파일을 읽는 빌드·시험이 있는지 본다. · #55
- **R-14** · `web/**` · 새 API를 쓰는 화면은 서버를 먼저 출시하고, 새 외부 주소를 부르는 화면은 `liftoff-infra`의 CSP를 먼저 고쳐야 한다. 머지하면 자동으로 서버, 에이전트, 화면 순서로 출시되므로, infra를 먼저 적용해야 하는 PR은 끝날 때까지 draft로 두고 본문에 적는다. · 새 `/api/` 경로와 외부 주소를 찾아 본문과 맞춰 본다. · `docs/operations.md` "화면 공개와 되돌리기"
- **R-15** · `internal/dockerrt/**`, `internal/kamalproxy/**`, `internal/awsbuild/**`, `internal/buildscript/**`, `internal/api/**` · 사용자가 정하는 값(앱 이름, 브랜치, 저장소 주소, 헬스체크 경로, 커밋 메시지)은 셸 문자열에 이어 붙이지 않고 독립 인자나 환경 변수로 넘긴다. 옵션으로 읽히지 않게 `--` 뒤에 두거나 앞의 `-`를 거절한다. · 새 값이 입력에서 `exec`·`sh -c`·스크립트까지 가는 길을 따라가 본다. · `internal/api/apps.go`의 `validBranch`
- **R-16** · `internal/dockerrt/**`, `internal/awsbuild/**`, `internal/buildscript/**` · 앱 컨테이너의 격리(앱별 네트워크, `no-new-privileges`, 메모리·CPU·프로세스 한도)를 풀거나 호스트 마운트·Docker 소켓·privileged를 더하지 않는다. `LIFTOFF_APP_ALLOW_PRIVILEGE_ESCALATION`은 예외다. 외부 빌더(CodeBuild)는 사용자의 Dockerfile이 도는 동안 자격 증명 주소와 Docker API를 막는다. 에이전트 빌드의 차단은 `liftoff-infra`가 맡는다. · 컨테이너 생성 옵션과, `build.sh`의 `credential_access`·`iptables` 순서가 바뀌었는지 본다. · `internal/dockerrt/runtime.go`의 `Start`
- **R-17** · `internal/store/**`, `internal/queue/**`, `internal/remote/**`, `internal/api/**`, `internal/appaccess/**` · DB 트랜잭션이나 행 잠금을 잡은 채 GitHub·AWS·Docker·에이전트의 응답을 기다리지 않는다. DB 연결 풀이 서버마다 기본 5개라 몇 건만 기다려도 API와 임대 갱신이 멈춘다. · `Begin`과 `Commit` 사이의 외부 호출을 찾는다. · `internal/store/store.go`의 `defaultMaxConns`
- **R-18** · `internal/agent/**`, `internal/deploy/**`, `internal/dockerrt/**`, `internal/kamalproxy/**`, `internal/remote/**` · e2e는 CI에서 돌지 않으므로, 배포·롤백·프록시·에이전트의 동작을 바꾼 PR은 본문의 Test plan에 관련 `make e2e RUN=...` 결과를 적는다. · PR 본문을 본다. · `.github/workflows/checks.yml`의 `typecheck`
- **R-19** · `internal/api/**` · 새 경로는 맞는 인증을 거친다. `/api/`는 `requireOwner`·`requireApproved`·`requireAdmin`(승인 전에도 필요한 본인 정보는 `requireUser`), 그 밖은 운영 토큰·웹훅 서명·에이전트 토큰·빌드 토큰·빌드의 신원 증명 가운데 하나다. 로그인·로그아웃과 `/healthz`, `/readyz`는 예외다. 상태를 바꾸는 경로는 `CrossOriginProtection`이 막지 않는 GET으로 만들지 않는다(`state`를 확인하는 로그인 콜백은 예외). · 새 `HandleFunc`마다 감싼 함수나 핸들러 안의 확인을 본다. · `internal/api/api.go`
- **R-20** · `**/*_test.go`, `web/src/**/*.test.*` · 고정된 시간만큼 기다린 뒤 일이 끝났다고 보지 않고, 끝난 상태가 될 때까지 확인한다. 아무 일도 일어나지 않음을 보는 대기, 넉넉한 시간 상한, `synctest`의 가짜 시간은 괜찮다. · 새 `time.Sleep`과 경과 시간 비교를 찾는다. · #43

## 검사 / Checks

- `bash scripts/check.sh`: 빠른 검사.
- `make test PKG=./internal/queue/ RUN=TestName`: Go 시험. 전체는 `make test`. 먼저 `make dev-up`.
- `make lint`: CI와 같은 golangci-lint. Docker가 필요하다.
- `make web-check`: 화면의 형식·타입 검사, 시험, 빌드.
- `make e2e RUN=<시험 이름>`: R-18에 해당할 때. Docker가 필요하다.
