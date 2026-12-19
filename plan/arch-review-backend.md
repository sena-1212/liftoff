## 바뀌는 파일
- `cmd/`, `internal/`, `test/e2e/`, `Makefile`, `plan/arch-review-backend.md`
- `.github/workflows/checks.yml`, `.golangci.yml`, `docs/operations.md`

## 작업 순서
- [x] B11 테스트 DB 격리 `cmd/` `internal/` `test/e2e/` — `make test PKG=./internal/store/...`
- [x] B1·B4·B7 서버 조립과 종료 `cmd/` `internal/` `test/e2e/` — `make test PKG='./cmd/... ./internal/api'`
- [x] B3·B5 접근 확인과 서명 `cmd/` `internal/` `test/e2e/` — `make test PKG='./internal/api ./internal/appaccess ./internal/store ./cmd/liftoff-server'`
- [x] B2 프로토콜 통합 `internal/` `cmd/` `test/e2e/` — `make test`
- [x] B6 시험 전용 빌드 `cmd/` `internal/` `Makefile` — `make build`, `make test PKG="./internal/agent ./internal/deploy/... ./cmd/liftoff-agent ./internal/dockerrt"`
- [x] B8 프록시 동작 시험 `internal/` — `make test PKG=./internal/kamalproxy`
- [x] B12·B13 컨테이너와 풀 오류 `internal/` `cmd/` — `make test PKG=./internal/dockerrt`
- [x] B9 시각과 동기화 `internal/` `test/e2e/` — `make test`, `make e2e RUN='^TestStoppedServingContainerIsRestarted$'`
- [x] B10 출력·JWT·종료 정리 `internal/` `test/e2e/` — `make test`, `make e2e RUN='^TestUserApp$'`
- [x] 로컬 리뷰 1차 `.github/workflows/checks.yml` `.golangci.yml` `cmd/` `internal/` `docs/operations.md` — `make test`, `make lint`, `make e2e RUN='^TestUserApp$'`
- [x] PR 리뷰 지적 3건 `internal/` `cmd/` `docs/operations.md` — `make test`, `make lint`, `make build`, `make e2e RUN='^TestUserApp$'`

## 테스트
- 전체 `make test`, `make lint`, 바뀐 경로의 e2e를 한 번에 하나씩 실행한다.

## 결정·메모
- B1·B2는 큐와 명령 정의를 공유한다. B3는 영어 사유와 주입한 로거, 공통 저장소 키를 쓴다.
- B4는 근거 다수에 따라 쓰기와 요청 시간을 제한한다. B5는 웹훅별 이전 키 하나를 허용한다.
- B6는 빌드 태그, B7은 종료 대기, B8은 가짜 Docker HTTP 서버로 검증한다.
- B9는 고정 시각과 진행 확인, B10은 동작 검증과 외부 정리, B11은 마이그레이션한 DB 복제를 쓴다.
- B12는 권한 상승 차단만 적용하고(init은 아래 로컬 리뷰 결정으로 뺐다) B13은 인증 정보를 가린 오류를 에이전트에만 남긴다.
- B6에서 중단 지점과 관련 시험은 `liftoff_test`로 묶고, 기본 CI에서도 가짜 구현을 쓰도록 `internal/deploy/deploytest/`로 옮겨 시험에서만 가져온다.
- B9 추가 재현. 고정 시계에서 실행 보고와 전달 시각이 같으면 명령이 중복됐다. 운영도 DB 시계 보정으로 같은 값이 가능하다. 두 서버의 폴링이 머신 행에서 직렬화돼도 트랜잭션 시각은 단조 증가하지 않는다.
- B9에서는 테스트가 명령을 받은 직후 고정 시계를 1µs 민다. 운영의 정상 폴링은 앞 응답을 받은 뒤 다음 트랜잭션을 연다. 드문 DB 시계 역행에 대비한 보고 상태 마이그레이션은 소유자 결정까지 별도 보류한다.
- B9에서 e2e의 "점검이 여러 번 돈다" 대기 세 곳은 `waitChecks`로 바꿨다. 나머지 e2e 대기는 일어나지 않음을 보는 구간이라 그대로 둔다.
- B9에서 하지 않은 것. `internal/github`의 `TestListErrors`는 허용 폭이 5초이고 고치려면 운영 코드에 시계를 넣어야 해 두었다. remote 시험의 `t.Parallel`은 속도 문제라 넣지 않았다.
- B10은 e2e를 자식 프로세스 그룹으로 실행하고 Docker 자원에 Testcontainers 세션 라벨을 붙인다. 제한 시간을 넘겨도 Ryuk이 지운다(25초 제한으로 확인). 라벨은 `liftoff_test` 빌드에서만 붙는다.
- B10에서 `queryTimeout` 패키지 변수는 `Builder.QueryTimeout` 필드로 바꾸고 `RepositoryByID`의 성공·설치 중지 경로 시험을 더했다. `drainwait_test.go`의 요청은 시험 context로 끝나 그대로 둔다.
- 로컬 리뷰 1차. CI의 vet·test와 golangci-lint가 `liftoff_test` 태그를 쓴다(`go test -list` 기준 태그 없이 394개, 있으면 398개). 태그 없는 운영 빌드는 compile job과 `go vet ./...`가 본다. lint 제외 규칙의 경로는 옮긴 `cmd/liftoff-agent/hold.go`로 맞췄다.
- 로컬 리뷰 1차. `--init`은 뺐다. 근거(research-R7)에서 기본으로 켜는 곳은 Dokku뿐이고 Dokku도 자체 init 이미지에는 끄는 설정을 둔다. Kamal은 넣지 않고 Compose와 ECS는 선택 사항이다. 앱별 설정 없이 켜면 s6-overlay 같은 이미지가 다음 배포·롤백에서 뜨지 못한다. 앱별 설정은 기능이라 이 PR에 넣지 않는다.
- 로컬 리뷰 1차. 이전 웹훅 비밀값 두 개는 같은 검사(`optionalToken`)를 쓴다. 현재 운영자 웹훅 비밀값의 검사(비어 있지 않음)는 바꾸지 않았다.
- 로컬 리뷰 1차. 시험 DB 이름에 만든 시각을 넣고, 패키지의 첫 `New`가 1시간보다 오래된 `t_<시각>_` DB를 지운다. 이전 이름 형식으로 남은 DB는 지우지 않는다.
- PR 리뷰. 이미지 받기 실패 로그에서 identity·registry token도 가린다. 지금 인증 파일 읽기는 사용자명·비밀번호만 넣어 시험은 `pullFailure`에 토큰이 든 헤더를 직접 준다.
- PR 리뷰. `appaccess.Worker`의 `Log`가 비면 `slog.Default()`를 쓴다(로거를 넣기 전 동작과 같다).
- PR 리뷰. `no-new-privileges`는 기본으로 켜 두고, 에이전트의 `LIFTOFF_APP_ALLOW_PRIVILEGE_ESCALATION=true`로 머신 단위로 끈다. 근거에서 끌 수 없게 강제하는 곳은 없고, 강제할 때는 앱 하나보다 넓은 운영자 범위(Docker 데몬, 쿠버네티스 네임스페이스)에서 정하고 풀 수 있다. 앱별 설정은 기능이라 넣지 않았다. 일본·유럽 출처는 2022년 이후 것을 찾지 못했다.
  - https://kubernetes.io/docs/concepts/security/pod-security-standards/ (Restricted에만 있고 네임스페이스별 적용)
  - https://docs.docker.com/reference/cli/dockerd/ (데몬 전체 `no-new-privileges`, 예시 기본값 false)
  - https://docs.datadoghq.com/security/default_rules/cis-docker-1.2.0-5.25/ (CIS 5.25, 컨테이너별 또는 데몬 전체)
  - https://dokku.com/docs/advanced-usage/docker-options/ (기본 없음, 앱별 추가)
  - https://www.alibabacloud.com/help/en/ack/ack-managed-and-ack-dedicated/security-and-compliance/pod-security (기본 꺼짐, 네임스페이스 지정)
  - https://www-sg.tencentcloud.com/document/product/457/60172 (선택 정책)
  - https://docs.mirantis.com/mke/3.9/install/plan-deployment/mcr-considerations/no-new-privileges.html (daemon.json 설정)
