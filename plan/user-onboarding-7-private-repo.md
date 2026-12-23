상위: `spec/user-onboarding-7-private-repo.md`

# user-onboarding-7-private-repo

## Context
두 빌더가 인증 없이 `git clone`을 해서, 지금은 비공개 저장소를 앱 생성과 배포 전 확인에서 막는다. 빌더가 소스를 받기 직전에 서버에서 저장소 하나로 제한한 설치 토큰을 받게 하고, 막던 곳을 없앤다.

## 바뀌는 파일
각 패키지의 `*_test.go`를 함께 고친다.

서버
- `internal/store/migrations/0026_private_repo.sql`(새 파일), `internal/store/sourcebuilds.go`(새 파일), `internal/store/apps.go`
- `internal/github/app.go`, `internal/github/repositories.go`, `internal/appaccess/access.go`
- `internal/deploy/deploy.go`, `internal/deploy/reason.go`, `internal/deploy/redact.go`, `internal/deploy/buildlog.go`
- `internal/queue/queue.go`, `internal/remote/remote.go`, `internal/remote/offline.go`, `internal/remote/queue.go`
- `internal/api/sourcecredential.go`(새 파일), `internal/api/api.go`, `internal/api/userapps.go`, `internal/api/userdeploy.go`, `internal/api/buildlogs.go`
- `cmd/liftoff-server/main.go`

빌더
- `internal/protocol/protocol.go`, `internal/agent/agent.go`, `internal/agent/buildlog.go`, `internal/agent/client.go`, `internal/dockerrt/builder.go`
- `internal/awsbuild/awsbuild.go`, `internal/awsbuild/builder.go`, `internal/awsbuild/identity.go`(새 파일), `internal/awsbuild/build_adapter.sh`, `internal/buildscript/build.sh`, `internal/buildscript/buildscript.go`

화면
- `web/src/screens/NewApp.tsx`, `web/src/screens/Home.tsx`, `web/src/deploymentText.ts`, `web/src/test/server.ts`, `web/src/App.test.tsx`

e2e·문서
- `test/e2e/userapps_test.go`, `test/e2e/privaterepo_test.go`(새 파일), `test/e2e/testdata/sampleapp/main.go`, `docs/design.md`, `docs/operations.md`, `REVIEW.md`, `plan/user-onboarding-7-private-repo.md`

## 작업 순서
- [x] 1. **GitHub 호출과 공통 규칙**
  - `Login.request`가 JSON 본문을 보낼 수 있게 한다.
  - `App.SourceToken(설치, 저장소 ID)`: `repository_ids`에 하나, `permissions`에 `contents: read`와 `metadata: read`만 넣는다. 403·404는 `RepositoryByID`와 같게 나누고, 422는 `ErrNotFound`로 본다.
  - `App.UserCanRead(토큰, 저장소, GitHub 사용자 ID)`: `GET /user/{id}`로 지금 이름을 얻어 `GET /repos/{저장소}/collaborators/{이름}/permission`을 읽는다.
    - 응답의 `user.id`가 같을 때만 `permission`으로 판단한다. `none`이면 읽을 수 없다.
    - `GET /user/{id}`가 404면 읽을 수 없다. `user.id`가 다르거나 권한 조회가 404면 오류로 돌려 다시 확인하게 한다.
  - `redact.go`의 GitHub 토큰 규칙에 `.`과 `-`를 더한다. 시험용 토큰은 실행할 때 만들어 비밀 검사 예외를 늘리지 않는다.
  - 새 사유 `owner_access_lost`를 더한다. 빌드 시간 면제 조건(코드 없음, `liftoff`)을 `ReasonCode` 메서드로 모으고 `github_unavailable`을 더해 `awsbuild`, `agent`, `remote/offline.go`, `queue.FinishCommand`가 함께 쓴다.
- [x] 2. **DB와 자격 증명 API** (계약은 맨 아래)
  - `0026`: `access_lost_reason = 'private_repository'`를 NULL로 바꾼다. 스키마는 바꾸지 않는다.
  - 외부 빌드는 `deploy.BuildVerifier`(`VerifyBuild(증명)` → 빌드 ID)로 확인하고, `store.ExternalSourceBuild`가 `deployments.external_build_id`로 배포를 찾는다. 확인은 DB 트랜잭션 밖에서 한다.
  - 실행 중인지는 두 경로 모두 배포가 `running`이고, 배포·앱의 세대가 명령의 세대와 같은지로 판단한다(외부 빌드는 배포와 앱의 세대만). 에이전트 경로는 그 머신·인스턴스의 `started`인 빌드 명령인지도 본다.
  - 이 조회에서 `AccessCheck`를 함께 읽고 `Started`는 DB 시각으로 채운다. GitHub는 트랜잭션 밖에서 부르고, 토큰을 받은 뒤 같은 조건을 다시 확인하고 답한다.
  - `appaccess.Worker.SourceToken`: 저장된 설치로 발급한다. `ErrNotFound`면 `check`로 다시 확인한다.
    - 접근이 끊겼으면 상태를 저장하고 `access_lost`다.
    - 접근이 정상이면 확인된 설치로 한 번 더 발급하고, 그래도 안 되면 `github_unavailable`이다.
- [x] 3. **배포 전 확인과 배포 흐름**
  - `check`와 `BeforeBuild`에서 비공개를 막는 분기를 없앤다. 비공개면 `UserCanRead`를 부르고, 읽을 수 없으면 `owner_access_lost`로 실패시킨다. 앱의 접근 상태에는 적지 않는다. 오류는 지금의 재시도를 탄다.
  - `BuildRequest`에 `NeedsSourceCredential bool`과 `SourceCredential func(context.Context) (string, error)`(`json:"-"`)를 더한다. 앞의 것은 주인이 있는 앱에만 켠다.
- [x] 4. **에이전트 빌더**
  - `Agent.build`가 `SourceCredential`을 채운다. 콜백은 받은 토큰을 돌려주기 전에 로그의 가릴 값에 더한다(`LogStream`에 값을 더하는 메서드를 만든다).
  - `fetchSource`는 `clone` 전에 토큰을 받는다. `runTo`의 실패 요약에도 토큰과 `x-access-token:토큰`을 `Secrets.AddBasic`으로 넣는다.
  - `clone`과 `fetch`에만 `-c credential.helper=`(호스트의 helper를 비움)와 `-c credential.<저장소 주소의 scheme://host>.helper=…`를 준다. helper 본문은 환경 변수 이름만 쓰는 상수이고, 토큰은 그 두 프로세스의 환경에만 넣는다.
- [x] 5. **CodeBuild 빌더**
  - `LIFTOFF_PUBLIC_URL`이 있으면 `LIFTOFF_SOURCE_URL`만 넘긴다. 로그 처리기가 없어도 넘긴다. 없으면 서버가 시작할 때 경고하고 넘기지 않는다.
  - 신원 증명: 어댑터의 `prove_build <서버 호스트>`가 `aws eks get-token`으로 미리 서명한 STS `GetCallerIdentity` 주소를 만든다. 자격 증명 주소를 막는 첫 `credential_access -I` 앞에서 한 번 만든다(사용자 저장소를 받기 전이다).
  - `VerifyBuild`(`identity.go`): 증명의 쿼리만 꺼내 정해진 리전 STS 주소에 서버 호스트 헤더와 함께 보낸다. 세션 이름 `AWSCodeBuild-<UUID>`로 빌드 ID를 만들고, `BatchGetBuilds`로 그 빌드가 도는 중이고 역할이 같은지 본다.
  - `build.sh`: 주소를 셸 변수로 옮기고 바로 `unset`한다. `main`의 `secrets` 선언을 `fetch_source` 앞으로 옮긴다. 자격 증명 요청은 `credential_access -I` 뒤, `fetch_source`의 300초를 재기 전에 한다.
  - `curl`에는 증명을 표준 입력의 설정(`--config -`)으로 주고, 응답은 `jq`로 읽는다. 받은 토큰은 `remember_login x-access-token`으로 등록하고 `$work`의 0600 파일에 둔다. `clone`과 `fetch`에 4번과 같은 helper 설정을 주되 파일에서 읽게 한다. 파일은 `fetch_source`가 끝나면 성공·실패와 상관없이 지운다.
  - 증명을 스크립트의 가릴 값에 더한다. `readResultFor`가 `access_lost`와 `github_unavailable`을 받아들인다.
- [x] 6. **사용자 API와 화면**
  - `createUserApp`의 `private_repository` 400을 없앤다. `userApp`은 DB에 남은 `private_repository`를 접근 끊김으로 내지 않는다.
  - `publicReason`에 `owner_access_lost`를 더한다. `deploymentStages`는 빌드를 시작한 뒤의 `access_lost`와 `github_unavailable`을 소스 단계의 실패로 보인다.
  - `NewApp.tsx`: 비공개 배너와 오류를 없애고, 브랜치 조회 조건의 `!repository.private`도 뺀다. `Home.tsx`: 비공개 분기를 없앤다.
  - `deploymentText.ts`: `repo_private` 문구를 바꾸고 `owner_access_lost`를 더한다.
- [x] 7. **e2e와 문서**
  - `TestUserApp`에 비공개 경우를 더한다. `https://github.com` 주소를 그대로 쓰고, `GIT_CONFIG_*`의 `http.proxy`와 `http.sslCAInfo`로 인증을 요구하는 로컬 Git 서버에 잇는다. Dockerfile은 `.git`을 복사하고 `RUN`에서 토큰을 찾아 본다.
  - `docs/design.md`: 자격 증명 결정을 더하고 미결 사항에서 비공개 저장소를 뺀다.
  - `docs/operations.md`: `LIFTOFF_PUBLIC_URL`이 비공개 배포에도 필요하다는 것, 출시 순서(서버 전부 → 에이전트 → 화면)와 되돌리는 순서(그 반대, Down 없음), 서버가 섞인 동안 옛 서버가 맡은 비공개 배포는 `repo_private`로 실패하므로 끝난 뒤 최신 커밋 배포로 다시 하면 된다는 것.

## 테스트
| 완료 기준 | 확인 |
|---|---|
| 1, 6 만들기, 읽을 수 없는 저장소 | `internal/api/userapps_test.go`, `web/src/App.test.tsx` |
| 2, 3, 22 배포 종류, 공개 전환, 토큰 API 앱 | `internal/appaccess/access_test.go`, `internal/remote/*_db_test.go`, 인증을 요구하는 HTTP Git 서버를 둔 `internal/dockerrt/builder_test.go`와 `internal/awsbuild/script_test.go` |
| 4, 5 막혔던 앱, 옛 기록 | `internal/store` 마이그레이션 시험, `internal/api/userapps_test.go`, `web/src/App.test.tsx` |
| 7, 8 접근 끊김 | `internal/appaccess/access_test.go`, 두 빌더 시험(확인 뒤 끊김) |
| 9 일시 오류 | 두 빌더 시험(재시도, 실패 사유), `internal/remote`·`internal/queue`(두 빌더 모두 빌드 시간 0) |
| 10, 16 긴 대기, 실행 중인 빌드만 | `internal/api/sourcecredential_test.go`(1시간 넘김, 다른 앱, 끝남, 취소, 서버 두 대가 넘겨받음, 발급 도중 취소) |
| 11~13 주인 권한 | `internal/appaccess/access_test.go`(권한 없음, 회복, 이름 변경, 옛 이름을 가진 다른 계정, 일시 오류), `web/src/App.test.tsx` |
| 14, 15 발급 범위, 사용자 토큰 없음 | `internal/github/app_test.go`(요청 본문), `internal/appaccess/access_test.go`(저장된 사용자 토큰이 없는 DB) |
| 17 남는 곳 없음 | `test/e2e/userapps_test.go`(DB, 로그, 응답, 이미지, `RUN`), `internal/awsbuild/builder_test.go`(StartBuild 요청) |
| 18 가리기 | `internal/deploy/redact_test.go`(약 520자, 쓰기 경계) |
| 19, 21 옛 에이전트, 이전 서버 | `internal/agent`·`internal/remote`(표시를 모르는 에이전트, 경로가 없는 서버), 이전 커밋의 서버를 새 스키마에서 실행 |
| 20 `LIFTOFF_PUBLIC_URL` 없음 | `cmd/liftoff-server`(시작 경고), `internal/awsbuild`(공개 성공, 비공개 `liftoff`) |
| 회귀 | `make test`, `make web-check`, `make e2e` |
| 운영 확인 | 출시 뒤 spec의 운영 항목. 확인한 뒤 `intent/user-onboarding.md`의 7단위를 완료로 바꾼다. |

## 결정·메모
- **CodeBuild 빌드는 토큰 없이 자기 역할로 신원을 증명한다(2026-12-23 사용자 결정: 가장 일반적인 방식이면서 관리자에게도 토큰이 보이지 않게).** 처음에는 빌드 토큰을 환경 변수로 넘겼으나 콘솔과 `BatchGetBuilds`에 보였다 — 틀렸을 때 비용: 자격 증명을 받을 때마다 STS와 CodeBuild를 한 번씩 부르고, 둘 중 하나가 멈춰 끝내 확인하지 못하면 공개 앱의 빌드도 실패한다.
  - 근거: Vault·Consul의 AWS IAM 인증과 aws-iam-authenticator(EKS)가 같은 방식이다. AWS 문서는 민감한 값을 `PLAINTEXT` 환경 변수에 두지 말라고 한다. Secrets Manager는 빌드마다 비밀값을 만들고 지워야 하고, 읽기 권한이 있는 관리자에게 보인다.
  - 역할 이름은 서버 설정으로 받지 않고 `BatchGetBuilds`의 `serviceRole`과 맞춰 본다. infra 변경이 없다. 세션 이름은 역할을 맡는 쪽이 정하므로 역할을 보지 않으면 다른 역할로 흉내 낼 수 있다.
  - 막지 못하는 것: 빌드 역할의 신뢰 정책이나 빌드 프로젝트를 바꿀 수 있는 AWS 관리자, 서버의 GitHub App 키를 볼 수 있는 사람.
- 세션 이름이 `AWSCodeBuild-<빌드 ID의 UUID>`인 것은 AWS 문서에 없고, 운영 프로젝트에서 시험 빌드를 한 번 돌려 확인했다(2026-12-23) — 틀렸을 때 비용: AWS가 바꾸면 비공개 저장소의 앱이 CodeBuild에서 모두 실패한다.
- 신원을 인정받지 못하면(증명을 만들지 못함, `invalid_build_identity`) 인증 없이 소스를 받고, 서버가 거절한 까닭을 로그에 남긴다 — 신원 확인이 어긋나도 공개 저장소의 배포는 막지 않는다 — 틀렸을 때 비용: 공개 앱만 쓰는 동안에는 어긋난 것을 경고 로그로만 안다.
- 서명한 주소의 유효 시간은 AWS가 정한 15분이고, 자격 증명 요청 2분과 소스 받기의 clone·fetch가 그 안에 끝나므로 한 번만 만든다 — 틀렸을 때 비용: 만료되면 접근 끊김 재확인이 원래 실패 사유로 남는다.
- 빌드가 서버의 빌드 ID 기록보다 먼저 요청하면 503 `build_not_recorded`로 답해 다시 묻게 한다 — 틀렸을 때 비용: 기록이 30초 넘게 늦으면 그 빌드가 Liftoff 쪽 문제로 실패한다.
- 로그 토큰(`LIFTOFF_LOG_TOKEN`)은 이미 운영에 있는 기능이라 이 단위에서 바꾸지 않았다. 콘솔에 보이지만 그 시도의 로그에 덧붙이는 데만 쓸 수 있다.
- 자격 증명은 공개 앱도 받는다 — 확인과 소스 받기 사이에 비공개로 바뀌어도 배포된다 — 틀렸을 때 비용: 공개 앱도 토큰 발급 장애의 영향을 받는다. 배포 전 확인이 이미 같은 API를 쓴다.
- 주인 권한은 배포를 시작하기 전에만 본다(요구 5) — 틀렸을 때 비용: 확인 직후 권한을 잃은 주인의 배포 한 번이 끝까지 간다.
- 자격 증명 요청은 5번, 합쳐서 2분까지 하고 소스 받기의 5분 제한에 넣지 않는다 — 틀렸을 때 비용: GitHub 장애 때 빌드가 최대 2분 늦게 실패한다.
- 실행 중인 빌드인지 볼 때 빌드가 이미 끝났는지(`build_finished_at`)도 본다 — 이미지를 만든 뒤 전환 중인 배포에는 자격 증명이 필요 없다 — 틀렸을 때 비용: 없음(빌더는 빌드가 끝난 뒤 요청하지 않는다).
- 저장소 주소가 http(s)가 아니면 에이전트는 자격 증명을 요청하지 않는다(로컬 저장소를 쓰는 개발용) — 틀렸을 때 비용: 없음(사용자 앱의 주소는 언제나 https다).
- 인증을 요구하는 시험용 Git 서버는 `internal/gittest`에 두고 두 빌더와 e2e가 함께 쓴다 — 틀렸을 때 비용: 시험 전용 패키지가 하나 늘어난다.
- 확인 결과(2026-12-23)
  - 전체: `make test` 모든 패키지 `ok`, `make web-check` `444 passed`와 빌드, `make lint` `0 issues`, 전체 e2e는 `make e2e`와 같은 명령을 세 묶음으로 나눠 모두 `ok`(기본으로 건너뛰는 `TestProxyFacts*` 13개 제외).
  - 17·3·7·11: `make e2e RUN='TestUserApp/private'` `ok`. 비공개 → 공개 → 비공개로 바꾼 push, 주인 권한 상실, 접근 끊김, 다시 배포, 롤백을 지나고, DB 모든 표·로그·API 응답·이미지·`RUN`에 자격 증명이 없다.
  - 9: 두 빌더의 실패 표(`TestUserAPIReasons*`)에서 `github_unavailable`은 `build_charge=waived`, `access_lost`는 `charged`.
  - 19·21: 옛 에이전트 바이너리와 새 서버, 옛 서버 바이너리와 새 에이전트(DB는 `0026`까지 적용)로 `TestUserApp/custom=true`, `TestDeployDirectPushAndMerge`, `TestFailureKeepsCurrentVersion`이 모두 통과. 이전 커밋의 `store`·`queue`·`remote`·`api` DB 시험도 `0026`을 더한 스키마에서 `ok`.
  - 신원 증명으로 바꾼 뒤(위의 전체 e2e·`make web-check`·섞인 버전 확인은 바꾸기 전 결과다. 화면과 에이전트 코드는 그 뒤 바뀌지 않았다): `make test`와 같은 명령을 두 묶음으로 나눠 모든 패키지 `ok`, `make lint` `0 issues`, `make e2e RUN='TestUserApp'` `ok`.
  - 리뷰 반영 뒤(`488c4de`): 바뀐 `internal/awsbuild`·`internal/api` 전체 `ok`, `make lint` `0 issues`, `scripts/check.sh` 통과. e2e는 에이전트가 빌드해 바뀐 CodeBuild 경로를 지나지 않으므로 다시 돌리지 않았다.
  - 실제 AWS STS: `prove_build`가 만든 증명을 서버 코드가 읽었고, CodeBuild가 아닌 신원과 다른 서버 호스트로 만든 증명은 거절했다. 실제 CodeBuild 안에서 증명을 만들어 서버까지 가는 전체 경로는 아래 운영 확인에서 봤다.
- 운영 확인(2026-12-23, 서버·에이전트·화면 `2e48429`). 서버 → 에이전트 → 화면 순서로 출시했고 `healthz` 200, 출시 뒤 서버 로그에 경고·오류 0건이다.
  - CodeBuild의 신원 증명: 공개 앱 `liftoff-sample-app`의 다시 배포(57번)부터 모든 빌드에서 `POST /build/v1/source-credential`이 200이었다. 빌드한 57~61번, 63번, 64번의 빌드 기록과 빌드 로그에 저장소 토큰과 신원 증명 값이 없다.
  - 개인 저장소: 공개일 때 만든 앱의 저장소를 비공개로 바꾼 뒤 다시 배포(58번)와 push(59번), App 설치에서 뺐다가 다시 넣은 뒤 push(60번)가 배포됐다. 끊긴 동안에는 배포를 시도하지 않았으므로 막히는 것은 자동 시험으로만 확인했다. 비공개 상태에서 앱을 새로 만드는 것은 아래 조직 저장소로 봤다.
  - 조직 저장소: 조직 소유자가 아닌 시험 계정이 비공개 저장소 `liftoff-test/test-app`으로 앱을 만들어 첫 배포가 됐다(61번). 그 계정의 권한을 빼자 다시 배포(62번)가 빌드 전에 권한 없음으로 끝나고 앱은 계속 200으로 응답했다. 권한을 되돌린 뒤 다시 배포(63번)와 push(64번)가 배포됐다. 권한 조회는 운영 App의 설치 토큰으로 했다.
  - 운영 App의 권한은 Contents와 Metadata 읽기뿐이다.
- GitHub 확인(2026-12-23)
  - GitHub가 공개한 권한 데이터(`github/docs`)에서 두 조회 모두 설치 토큰으로 부를 수 있고, 권한 조회에는 Metadata 읽기만 필요하다.
  - 비공개 저장소에 실제로 물으니 권한 없는 계정은 200 `none`, 없는 계정은 404였다. 이 호출은 개인 로그인으로 했다. 운영 App의 설치 토큰으로 부르는 것은 위의 운영 확인에서 봤다.
  - 설치에서 빠진 저장소로 토큰을 만들면 422다. 공식 문서에는 이 조건이 없고 여러 공개 저장소의 기록에서 확인했다. 그래서 422만으로 단정하지 않고 `check`로 다시 확인한다.

### API 계약
| 요청 | 인증 | 성공 응답 |
|---|---|---|
| `POST /agent/v1/commands/{id}/source-credential` `{instance_id}` | 머신 토큰 | 200 `{token}` |
| `POST /build/v1/source-credential` | `Bearer <빌드의 신원 증명>` | 200 `{token}` |

성공 응답에는 `Cache-Control: no-store`를 붙인다.

| 상태 | `error.code` | 빌더가 할 일 |
|---|---|---|
| 401 | 에이전트의 기존 코드 | 코드 없이 실패 |
| 401 | `invalid_build_identity`(지금 도는 빌드라고 인정하지 못함) | 인증 없이 소스를 받음 |
| 404 | `command_not_found`(그 머신의 빌드 명령이 아님) | 코드 없이 실패 |
| 404 | JSON 오류 코드가 없음(경로를 모르는 옛 서버) | 인증 없이 소스를 받음 |
| 409 | `build_not_running` | 코드 없이 실패. 이미 끝났거나 넘겨받은 빌드라 결과는 반영되지 않음 |
| 409 | `access_lost` | `access_lost`로 실패 |
| 503 | `github_unavailable`, `Retry-After` | 다시 시도, 끝내 안 되면 `github_unavailable`로 실패 |
| 503 | `identity_unavailable`(STS·CodeBuild에 확인하지 못함), `build_not_recorded` | 다시 시도, 끝내 안 되면 코드 없이 실패 |
| 429, 그 밖의 5xx, 연결 실패 | | 다시 시도, 끝내 안 되면 코드 없이 실패 |

`clone`이나 `fetch`가 브랜치 없음·시간 초과가 아닌 이유로 실패하면 자격 증명을 한 번 더 요청한다. 답이 `access_lost`면 그 사유로, 아니면 원래 실패로 끝낸다.
