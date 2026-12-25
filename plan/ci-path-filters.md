# ci-path-filters

## 바뀌는 파일
liftoff(PR 1)
- `.github/scripts/changed-groups.sh`(새 파일)
- `.github/workflows/pr-ci.yml`, `.github/workflows/main-ci.yml`, `.github/workflows/checks.yml`, `.github/workflows/main-ci-after-merge.yml`
- `docs/operations.md`, `plan/ci-path-filters.md`

liftoff-infra(PR 2)
- `.github/scripts/changed-groups.sh`(새 파일)
- `.github/workflows/pr-ci.yml`, `.github/workflows/main-ci.yml`, `.github/workflows/checks.yml`
- `docs/2-before-server-vm.md`

## 작업 순서
- [x] 1. **liftoff 묶음 판별.** `changed-groups.sh`가 `go`·`web`·`docker`·`image`를 true/false로 낸다.
  - 기준: PR은 `HEAD^1`, main의 push와 `selective=true` dispatch는 마지막으로 성공한 main-ci의 커밋. `image`·`publish_web`도 같은 기준 실행의 게시 기록과 base..HEAD 입력으로 정한다. `merge_group`·`schedule`·손으로 실행한 dispatch, 기준 없음·조상 아님·`git diff` 실패는 모두 true.
  - 묶음(`cmd/`·`internal/`·`test/`·`web/` 밖의 `*.md` 제외): `go`=`*.go`, `go.mod`, `go.sum`, `go.work`, `go.work.sum`, `.golangci.yml`, `cmd/`, `internal/`, `test/` / `web`=`web/`, `Makefile`, `GNUmakefile`, `makefile` / `docker`=`Dockerfile`, `.hadolint.yaml` / `image`=`Dockerfile`, `.dockerignore`, `Dockerfile.dockerignore`, `.trivyignore.yaml`, `trivy.yaml`, `trivy.yml`, `go.mod`, `go.sum`, `cmd/`, `internal/`(시험 파일 제외, `.dockerignore`와 같게).
  - `.github/workflows/`·`.github/actions/`·`.github/scripts/`·`.gitattributes`가 바뀌면 모두 true.
  - 파일: `.github/scripts/changed-groups.sh`
  - 확인: 임시 git 저장소에서 문서만·`.agents/`만·Go만·시험만·`web/`만·`Dockerfile`만·워크플로·기준 없음·조상 아님 사례의 출력을 본다.
- [x] 2. **liftoff PR 검사.** `pr-ci.yml`의 `changes` job 결과를 `checks.yml` 입력으로 넘기고, `checks.yml`의 `changes` job은 지운다. lint·typecheck·compile·tests·sca·sast는 `go`, web-check·sast-web은 `web`, hadolint는 `docker`. secret-scan·dependency-review는 항상. `pr-ci-ok`의 `needs`에 `changes`를 더한다.
  - 파일: `.github/workflows/pr-ci.yml`, `.github/workflows/checks.yml`
  - 확인: actionlint(버전 고정 `go run`).
- [x] 3. **liftoff main 검사와 게시.** `main-ci.yml`에도 `changes` job을 둔다. `image`가 true일 때만 이미지 빌드·게시, `web`이 true일 때만 화면 게시. dispatch에 `selective` 입력(기본 false)을 두고 `main-ci-after-merge.yml`은 `-f selective=true`로 실행한다. 주 1회 `schedule`은 전체 검사와 이미지 빌드·Trivy만 하고 게시하지 않는다. `main-ci-ok`는 게시해야 했던 것만 성공을 요구한다.
  - 파일: `.github/workflows/main-ci.yml`, `.github/workflows/main-ci-after-merge.yml`
  - 확인: actionlint, `main-ci-ok` 판정을 1번 사례별로 확인.
- [x] 4. **liftoff 문서와 PR.** 이미지·화면은 배포할 커밋의 성공한 main-ci(push·dispatch) 요약에 적힌 출처 커밋을 쓴다고 적는다.
  - 파일: `docs/operations.md`, `plan/ci-path-filters.md`
  - 확인: `git diff --check`, 새 세션 로컬 리뷰 뒤 PR. 머지 뒤 main-ci가 두 이미지와 화면을 게시하는지 본다(워크플로가 바뀌어 전체 실행).
- [x] 5. **infra.** 같은 구조로 `terraform` 묶음 하나(`control-plane/`, `app-runtime/`, `*.md` 제외)와 전체 조건을 둔다. dispatch는 모두 true. fmt·validate·tflint·iac-scan은 `terraform`, secret-scan은 항상. `changes` job에 `actions: read`. 2부 2의 다이제스트 고르기를 4번과 같게 고친다.
  - 파일: liftoff-infra의 `.github/scripts/changed-groups.sh`, `.github/workflows/pr-ci.yml`, `.github/workflows/main-ci.yml`, `.github/workflows/checks.yml`, `docs/2-before-server-vm.md`
  - 확인: 임시 저장소 사례(문서만·tfvars만·워크플로·기준 없음), actionlint, 새 세션 로컬 리뷰 뒤 PR(사용자가 생성).
- [x] 6. **실제 실행 확인.** liftoff `AGENTS.md` 범위 규칙 한 줄 PR에서 PR은 changes·secret-scan·dependency-review·pr-ci-ok만, 머지 뒤 main-ci는 changes·secret-scan·main-ci-ok만 돌고 게시가 없는지 본다.
  - 파일: `AGENTS.md`, `plan/ci-path-filters.md`
  - 확인: `gh run view`의 job 목록.

## 테스트
| 완료 기준 | 확인 |
|---|---|
| CI가 읽지 않는 파일만 바뀌면 코드 검사·게시가 없다 | 1·5번 사례, 6번 |
| 묶음은 자기 입력이 바뀔 때만 돈다 | 1·5번 사례 |
| 확실하지 않으면 전부 돈다 | 기준 없음·조상 아님·워크플로 사례 |
| main 앞 실행이 실패해도 그 변경을 다시 검사한다 | 실패 커밋 뒤 문서 커밋 사례 |
| 게시해야 할 커밋에서 게시가 빠지면 실패한다 | 3번 판정, 4번 머지 뒤 main-ci |

## 결정·메모
- 문서 PR에도 main-ci·infra CI가 전부 돌았다(infra는 job마다 분 단위 올림, 12월 47회 328분). 묶음별 허용 목록으로 바뀐 것만 돌린다. 목록 밖 파일(`.agents/`, `.claude/`, 작업 문서 등)은 아무것도 켜지 않는다.
- 근거 5곳 이상(미국·유럽·중국·일본): PR·main 경로별 실행(GitLab·Azure·Prow·TeamCity·Nx 등), 입력이 바뀐 것만 게시(Vercel·Render·Railway 등), 의존성·CI 설정 변경 시 전체. main 기준을 마지막 성공 실행으로 두는 것은 Nx 권고다.
- 필수 검사는 `pr-ci-ok` 하나로 두고 워크플로 수준 `paths`는 쓰지 않는다(건너뛰면 Pending). 외부 action 없이 `git diff`로 본다.
- 하지 않는 것: infra job 합치기·Terraform 루트별 거르기(근거 부족), 앱 버전과 IaC 분리(→ `spec/app-version-out-of-iac.md`에서 했다).
- main 기준 조회는 성공한 실행 20개에서 `schedule`이 아닌 첫 실행을 쓴다. schedule은 게시하지 않으므로, 기준에 넣으면 게시가 실패한 변경을 다음 커밋이 건너뛸 수 있다.
- `docker`에 `.hadolint.yaml`을 더했다(hadolint가 루트에서 읽는 설정, 지금은 없음).
- pr-ci의 `changes`는 `HEAD^1`만 보므로 `fetch-depth: 2`, 권한은 `contents: read`만 둔다(gh 조회 없음). `fetch-depth: 0`과 `actions: read`는 main-ci에만.
- schedule은 월요일 03:17 KST. `main-ci-ok`는 묶음 값이 `false`로 확실할 때만 게시를 요구하지 않는다(값이 비면 요구).
- main-ci는 워크플로 `concurrency`(cancel-in-progress: false)로 게시 실행을 직렬화한다. 겹치면 뒤 실행이 앞 실행의 변경을 모른 채 비교해, 되돌린 화면·이미지를 늦게 끝난 앞 실행이 게시할 수 있다. 대기 실행이 밀려 취소돼도 다음 실행이 마지막 성공부터 비교해 포함한다. schedule은 게시하지 않고 기준에서도 빠져 group을 따로 둔다(같이 두면 대기 중인 게시 실행을 취소한다).
- main-ci-after-merge는 같은 커밋의 push·dispatch 실행만 센다(schedule만 있으면 게시가 빠진다).
- `test/`·`web/` 아래 md는 시험이 읽거나 dist로 게시되고, `cmd/`·`internal/` 아래 md는 이미지 빌드 컨텍스트에 들어가므로(`.dockerignore`의 `*.md`는 루트만) 입력으로 센다. 묶음 값은 정확히 `false`일 때만 건너뛴다.
- 게시 판단은 마지막 성공 실행 R의 게시 기록을 이어받는다. 성공한 main-ci가 `publish-record` 아티팩트(`image_source`·`web_source`)를 올리고, 다음 실행은 base..HEAD에서 입력이 안 바뀐 산출물에 R의 기록값을 쓴다. 검사·게시 기준이 R 하나라 두 기준이 어긋나지 않는다(3라운드 리뷰에서 게시 판단 결함이 반복된 근본 원인). 마지막 성공 기준은 Nx 권고, 바뀌지 않은 산출물은 직전 것을 유지하는 것은 Vercel·Render 등 배포 플랫폼 동작과 같다. 기준·기록을 모르면(없음, 만료, 깨짐, 저장소에 없는 커밋) 전부 게시한다. 잃는 것: 실패한 실행의 부분 게시는 재사용하지 않고 다시 게시한다.
- 게시 concurrency에 `queue: max`(group당 최대 100건 대기). 기본 대기열 1건이면 과거 실행을 다시 돌릴 때 최신 대기 실행이 취소된다. actionlint v1.7.12(최신)가 이 키를 몰라 그 경고만 `-ignore`로 거른다. after-merge는 취소된 실행도 세지 않는다.
- 구현은 Paseo Opus 세션(게시 판단 단순화부터 Sonnet), 리뷰는 Astra 3라운드 뒤 설계 검토, 단순화 뒤 Sol 새 세션. 브랜치 `feat/ci-path-filters`.
- 주간 Trivy는 새로 빌드한 이미지를 검사하고, 이어받아 쓰는 게시 이미지 자체는 다시 검사하지 않는다. 게시 이미지 재검사는 후속.
