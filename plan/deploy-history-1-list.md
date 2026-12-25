상위: `spec/deploy-history-1-list.md`

# deploy-history-1-list

## 바뀌는 파일
서버
- `internal/store/apps.go`, `internal/store/userdeployments.go`(새 파일), `internal/store/migrations/0022_deployments_app_status.sql`(새 파일), `internal/store/*_test.go`
- `internal/api/api.go`, `internal/api/userhistory.go`(새 파일), `internal/api/*_test.go`, `internal/remote/reason_db_test.go`

화면
- `web/src/App.tsx`, `web/src/api.ts`, `web/src/deploymentText.ts`
- `web/src/components/AppFrame.tsx`, `web/src/components/AppFrame.module.css`, `web/src/components/BuildUsage.tsx`, `web/src/components/BuildUsage.module.css`, `web/src/components/DeploymentReason.tsx`, `web/src/components/DeploymentReason.module.css`, `web/src/components/DeploymentLog.tsx`(새 파일), `web/src/components/DeploymentLog.module.css`(새 파일)
- `web/src/screens/Deployments.tsx`(새 파일), `web/src/screens/Deployments.module.css`(새 파일), `web/src/screens/DeploymentDetail.tsx`(새 파일), `web/src/screens/DeploymentDetail.module.css`(새 파일), `web/src/screens/deploymentsQueries.ts`(새 파일), `web/src/screens/appDetailQueries.ts`
- `web/src/screens/Home.tsx`, `web/src/screens/Home.module.css`, `web/src/screens/AppDetail.tsx`, `web/src/screens/AppDetail.module.css`
- `web/src/test/server.ts`, `web/src/App.test.tsx`

e2e
- `test/e2e/appstatus_test.go`

문서
- `intent/deploy-history.md`, `plan/deploy-history-1-list.md`

## 작업 순서
- [x] 1. **배포 이력 조회(store).**
  - `ListUserDeployments(owner, filter{AppID, Statuses}, beforeID, limit)`: 주인의 삭제가 끝나지 않은 앱들의 배포를 ID 최신순으로 limit+1건까지 읽어 다음 페이지 여부를 정한다. 항목마다 앱 ID·이름·브랜치·저장소 주소와 서비스 중 여부를 함께 준다.
  - `GetUserDeployment(owner, id)`: 같은 앱 조건의 한 건과, 그 앱의 마지막 배포인지, 앱의 서비스 중인 버전. 남의 것·삭제가 끝난 앱·없는 것은 모두 `ErrNotFound`.
  - 서비스 중은 앱 화면과 같은 판단이다. `userAppSelect`의 조건을 상수로 빼서 함께 쓴다.
  - 한 요청의 값은 한 SQL(한 스냅숏)에서 구한다. 앱 수·이력 수·상태 선택도를 달리한 데이터로 실행 계획을 보고 조회 방식(앱별 `LATERAL` 등)과 인덱스를 정한다. 인덱스를 더하면 마이그레이션을 파일 목록과 결정·메모에 적는다.
  - 파일: `internal/store/apps.go`, `internal/store/userdeployments.go`, `internal/store/migrations/0022_deployments_app_status.sql`, `internal/store/*_test.go`
  - 확인: `make test PKG=./internal/store/` — 전체·상태별·앱별 목록을 커서로 끝까지 읽으면 중복·누락 없음(정확히 20·40건일 때 마지막 커서 없음), 서비스 중 배포가 없는 앱·확인 중·일시 중지에는 서비스 중 없음, 삭제가 끝난 앱은 빠지고 그 빌드 시간은 사용량에 남음
- [x] 2. **사용자 API.** 화면 담당과의 계약이다.
  - `GET /api/deployments?app=<앱 ID>&status=&before=&limit=`(`requireOwner`, 기본 20·최대 100) → `{deployments: [항목], next_before: <마지막 항목 ID> | null}`.
    - 항목: 기존 `userDeploymentResponse` + `app: {id, name, branch, repository_url}` + `serving: boolean`. 목록 항목에는 빌드 출력(`reason.detail`의 출력)이 없다.
    - `status`: `in_progress`(대기·배포 중·확인 중), `succeeded`, `failed`, `skipped`, `canceled`. 그 밖의 값은 400. 내 앱이 아닌 `app`은 빈 목록.
  - `GET /api/deployments/{id}`(`requireOwner`) → 항목(빌드 출력 포함) + `latest: boolean` + `serving_version`(기존 앱 API와 같은 모양, 없으면 `null`). 남의 것과 없는 것은 같은 404 본문.
  - 사용량·앱 목록·다시 배포는 기존 `GET /api/apps`, `GET /api/apps/{name}`, `POST /api/apps/{name}/deployments/{id}/redeploy`를 쓴다.
  - 파일: `internal/api/api.go`, `internal/api/userhistory.go`, `internal/api/*_test.go`, `internal/remote/reason_db_test.go`
  - 확인: `make test PKG=./internal/api/` — 같은 DB의 서버 두 대를 번갈아 거른 목록을 넘겨도 같은 결과, 남의 배포 404와 없는 배포 404의 본문이 같음, 두 빌드 방식(`fakeAgent`, SDK 가짜 CodeBuild)의 시험용 비밀값 실패에서 목록·상세에 원문·`failure_reason`·내부 주소 없음
- [x] 3. **공용 화면 부품.** 기존 화면 동작은 그대로 둔다.
  - `BuildUsage`를 한 줄("빌드 시간 130 / 200분 · 1월 1일 초기화", 가는 막대)로 바꾼다.
  - `DeploymentLog`(새 부품): 줄 번호, `error`(대소문자 무관)와 Dockerfile 단계 실패 표시(서버 `deploy.BuildError`와 같은 문구)가 든 줄 강조, "로그 복사"(보인 내용 그대로, 결과는 토스트).
  - `deploymentText.ts`에 상대 시각(`Intl.RelativeTimeFormat('ko')`)을 둔다.
  - 파일: `web/src/components/BuildUsage.tsx`, `web/src/components/BuildUsage.module.css`, `web/src/components/DeploymentLog.tsx`, `web/src/components/DeploymentLog.module.css`, `web/src/deploymentText.ts`, `web/src/App.test.tsx`
  - 확인: `make web-check` — 강조되는 줄과 아닌 줄, 복사 내용, 사용량 문구, 상대 시각
- [x] 4. **배포 이력과 배포 상세 화면.**
  - 경로 `/deployments`, `/deployments/:id`(로그인·승인 대기 처리는 `AppDetail`과 같다). `AppFrame` 메뉴의 Apps 옆에 `Deployments`.
  - 배포 이력: 시안 B-1 v2(제목 "배포 이력", 사용량 한 줄, 앱·상태 필터, `AdminApps` 표 모양의 4열, "더 보기"). 필터 조건은 주소 쿼리에 두고, 앱 목록은 `appsQuery`를 쓴다.
  - 폴링: 첫 페이지 조회 하나만 `pollInterval`로 다시 읽는다. 화면은 그 결과와 이미 보인 항목, "더 보기"로 읽은 페이지를 배포 ID로 합쳐 최신순으로 보이고, 같은 ID는 새로 읽은 값을 쓴다. 이전 페이지는 읽을 때의 커서로 고정되어 새 배포가 끼어도 중복·누락이 없다.
  - 배포 상세: 시안 B-2 v2에서 단계 접기를 뺀 것(경로, 제목과 상태, 배포 정보 한 줄, `DeploymentReason`, 실패면 서비스 중인 버전 안내, `DeploymentLog`). `latest`이고 `AppDetail`과 같은 조건(`deployBlock`·`redeployable`)이면 "다시 배포". 상세도 `pollInterval`로 다시 읽는다.
  - `useDeploy`는 성공·409·429 뒤 앱 조회와 함께 배포 이력·상세 조회도 다시 읽는다.
  - `test/server.ts`에 2의 두 경로를 더한다.
  - 파일: `web/src/App.tsx`, `web/src/api.ts`, `web/src/components/AppFrame.tsx`, `web/src/components/AppFrame.module.css`, `web/src/screens/Deployments.tsx`, `web/src/screens/Deployments.module.css`, `web/src/screens/DeploymentDetail.tsx`, `web/src/screens/DeploymentDetail.module.css`, `web/src/screens/deploymentsQueries.ts`, `web/src/screens/appDetailQueries.ts`, `web/src/test/server.ts`, `web/src/App.test.tsx`
  - 확인: `make web-check` — 폴링 중 이어 읽기에 중복·누락 없음, 상세 주소 직접 열기, 409·429 뒤 안내와 다시 읽기, 가짜 타이머로 시간이 흐르면 새 배포·상태 변화 반영(호출 횟수·간격은 보지 않음)
- [x] 5. **Apps와 앱 화면.**
  - Apps: 카드의 마지막 배포 요약을 상세 링크로, 머리에 사용량 한 줄.
  - 앱 화면: 마지막 배포는 결과와 이유 요약과 상세 링크만 보인다. 빌드 출력을 `DeploymentReason`에서 떼고, `reasonText`의 "아래 빌드 출력"·"⋯ 메뉴의 다시 배포" 안내를 보이는 자리에 맞게 바꾼다. 큰 빌드 시간 카드 자리에 한 줄 사용량.
  - 앱 화면에서 빌드 출력을 보던 기존 시험은 상세 화면 시험으로 옮긴다.
  - 파일: `web/src/screens/Home.tsx`, `web/src/screens/Home.module.css`, `web/src/screens/AppDetail.tsx`, `web/src/screens/AppDetail.module.css`, `web/src/components/DeploymentReason.tsx`, `web/src/components/DeploymentReason.module.css`, `web/src/deploymentText.ts`, `web/src/App.test.tsx`
  - 확인: `make web-check` — 앱 화면에 빌드 출력 없음, Apps·앱 화면에서 상세로 이동
- [x] 6. **e2e.** 실제 Docker로 빌드 실패를 만든 뒤 목록·상세 응답(상세에만 가린 빌드 출력, `latest`)을, 고친 push 뒤 성공 배포의 `serving`을 확인한다.
  - 파일: `test/e2e/appstatus_test.go`
  - 확인: `make e2e RUN='TestAppStatus'`
- [x] 7. **전체 확인.**
  - 파일: `plan/deploy-history-1-list.md`
  - 확인: `make test`, `make lint`, `make web-check`, 6의 `make e2e`, `check-spec`
- [x] 8. **운영 확인(사용자 승인).** 서버·화면 출시 뒤 운영 주소에서 운영팀 계정으로 spec 검증 방법의 운영 확인을 하고 결과를 결정·메모에 남긴다. 끝나면 1단위를 `완료`로 바꾼다.
  - 파일: `intent/deploy-history.md`, `plan/deploy-history-1-list.md`
  - 확인: 운영 확인 결과와 `check-spec` 통과

## 테스트
먼저 `make dev-up`을 띄운다. 시험은 spec의 입력·출력으로 확인하고 SQL·실행 계획·호출 순서·색 값에 묶지 않는다.

| 완료 기준 | 시험 |
|---|---|
| 1~2, 4~18, 20 | `make web-check` |
| 2~6, 9, 13~16, 19~20 | `make test`(store·API) |
| 11~12, 20 | `make e2e RUN='TestAppStatus'` |
| 21 | `make test`, `make lint`, `make web-check` 전체 |
| 17과 전체 흐름 | 8의 운영 확인 |

## 결정·메모
- 지난 시간은 모든 응답에 있는 `Date` 헤더로 서버와 기기의 시계 차이를 맞춰 센다(`web/src/clock.ts`, 2026-12-25). 초 단위라 1초까지 다를 수 있고, 확실히 어긋난 만큼만 옮겨 숫자가 튀지 않는다. API는 바꾸지 않았다. 배포 이력과 앱 화면의 "8분 전"도 같은 시계를 쓴다(`web/src/components/Ago.tsx`).
- 새 테이블·열 없이 `deployments`와 `apps`를 읽는다. 조회는 앱별 `LATERAL`이고, 상태 필터용으로 `0022`의 `(app_id, status, id DESC)` 인덱스를 더했다(임시 데이터 앱 30개·9만 건에서 실패 필터 7.5ms→0.28ms, 전체 조회는 기존 `(app_id, id DESC)`). 인덱스는 `0016`·`0019`처럼 `CONCURRENTLY`로 만들어 배포 기록 쓰기를 막지 않는다. 인덱스만 더하므로 서버를 이전 이미지로 되돌려도 DB는 호환된다.
- `userdeploy.go`는 고치지 않고 `userDeploymentResponse`·`publicReason`을 그대로 쓴다. 두 빌드 방식의 비밀값 가림 공통 시험이 `internal/remote/reason_db_test.go`에 있어 새 두 경로를 거기에 더했다.
- PR 뒤 서버 재검토에서 `deploy.Redact`가 `Authorization: Basic <값>`, 따옴표 키·값 등을 놓치는 것을 찾았다(기존 앱 화면에도 있던 누락). 키 이름 정규식을 넓히는 수정은 세 번 회귀(덜 가림·과하게 가림·실패 분류)를 냈고, 조사해 보니 업계는 아는 비밀값을 값 그대로 가리고 실패 분류는 가리기 전 구조화된 결과로 한다. 그래서 이 PR에서는 가림 규칙을 `main` 그대로 두고, 값 기준 가림과 분류 이전은 따로 한다(사용자 결정, 2026-12-22 → `plan/build-output-redaction.md`에서 했다).
- 상세의 `serving_version`은 앱 화면과 같은 서비스 중 조건일 때만 준다(확인 중·일시 중지·삭제 중은 `null`).
- 상세에서 "다시 배포"를 누르면 새 배포의 상세로 간다(그대로 두면 버튼만 사라져 결과가 안 보임). 시안의 버튼 아이콘과 "⋯" 메뉴는 담을 항목이 없어 넣지 않았다. 제목 줄 배치 때문에 `AppFrame.module.css`를 고쳤다.
- 커서는 토큰 API 이력(`internal/api/history.go`)과 같은 배포 ID 기준이다. ID 순서가 만든 순서이고 서버 여러 대에서도 같다.
- 응답 항목에 `userDeploymentResponse`를 그대로 써서 시작 방식·이유·다시 배포 규칙이 앱 화면과 갈라지지 않는다.
- 폴링은 첫 페이지만 다시 읽어 열어 둔 페이지 수와 관계없이 요청 하나다. 첫 페이지 밖의 행은 상태를 다시 읽지 않는다. 진행 중 배포는 최근 것이라 첫 페이지에 들고, 아니어도 상세에서는 갱신된다. 삭제가 끝난 앱의 이전 행은 앱 목록에 있다가 빠지면 버린다(목록이 늦거나 실패해도 새 앱의 행을 버리지 않게 하려는 것이라, 앱 목록을 한 번도 읽지 못한 사이 삭제한 앱의 행과, 삭제를 확인한 뒤 늦게 도착한 "더 보기" 응답의 그 앱 행은 새로고침 전까지 남고 상세는 404다). 첫 페이지보다 오래된 배포가 끝나며 거른 상태에 새로 맞는 경우는 새로고침 전까지 보이지 않는다(거의 생기지 않아 받아들임).
- 시안 B-2 v2의 단계별 로그 접기와 단계별 소요 시간은 2단위다.
- 구현 배분(사용자 결정): 서버 1·2·6은 GPT-6.3-Astra, 화면 3~5는 Sonnet 5.5. 화면은 2의 계약으로 `FakeServer`를 먼저 맞춰 병렬로 진행한다. 로컬 리뷰는 쓴 쪽과 다른 회사 모델로 한다.
- 운영 확인(2026-12-22): 서버·에이전트 ac4e68f, 화면 04b94f7 출시 뒤 운영 주소에서 운영팀 계정으로 배포 이력·필터·실패 상세와 로그 복사·Apps와 앱 화면에서 상세로 가기를 확인했다(사용자 확인 통과). check-spec 통과.
