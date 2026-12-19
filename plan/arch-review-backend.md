## 바뀌는 파일
- `cmd/`, `internal/`, `test/e2e/`, `Makefile`, `plan/arch-review-backend.md`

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

## 테스트
- 전체 `make test`, `make lint`, 바뀐 경로의 e2e를 한 번에 하나씩 실행한다.

## 결정·메모
- B1·B2는 큐와 명령 정의를 공유한다. B3는 영어 사유와 주입한 로거, 공통 저장소 키를 쓴다.
- B4는 근거 다수에 따라 쓰기와 요청 시간을 제한한다. B5는 웹훅별 이전 키 하나를 허용한다.
- B6는 빌드 태그, B7은 종료 대기, B8은 가짜 Docker HTTP 서버로 검증한다.
- B9는 고정 시각과 진행 확인, B10은 동작 검증과 외부 정리, B11은 마이그레이션한 DB 복제를 쓴다.
- B12는 권한 상승 차단과 init만 적용하고 B13은 인증 정보를 가린 오류를 에이전트에만 남긴다.
- B6에서 중단 지점과 관련 시험은 `liftoff_test`로 묶고, 기본 CI에서도 가짜 구현을 쓰도록 `internal/deploy/deploytest/`로 옮겨 시험에서만 가져온다.
- B9 추가 재현. 고정 시계에서 실행 보고와 전달 시각이 같으면 명령이 중복됐다. 운영도 DB 시계 보정으로 같은 값이 가능하다. 두 서버의 폴링이 머신 행에서 직렬화돼도 트랜잭션 시각은 단조 증가하지 않는다.
- B9에서는 테스트가 명령을 받은 직후 고정 시계를 1µs 민다. 운영의 정상 폴링은 앞 응답을 받은 뒤 다음 트랜잭션을 연다. 드문 DB 시계 역행에 대비한 보고 상태 마이그레이션은 소유자 결정까지 별도 보류한다.
- B9에서 e2e의 "점검이 여러 번 돈다" 대기 세 곳은 `waitChecks`로 바꿨다. 나머지 e2e 대기는 일어나지 않음을 보는 구간이라 그대로 둔다.
- B9에서 하지 않은 것. `internal/github`의 `TestListErrors`는 허용 폭이 5초이고 고치려면 운영 코드에 시계를 넣어야 해 두었다. remote 시험의 `t.Parallel`은 속도 문제라 넣지 않았다.
- B10은 e2e를 자식 프로세스 그룹으로 실행하고 Docker 자원에 Testcontainers 세션 라벨을 붙인다. 제한 시간을 넘겨도 Ryuk이 지운다(25초 제한으로 확인). 라벨은 `liftoff_test` 빌드에서만 붙는다.
- B10에서 `queryTimeout` 패키지 변수는 `Builder.QueryTimeout` 필드로 바꾸고 `RepositoryByID`의 성공·설치 중지 경로 시험을 더했다. `drainwait_test.go`의 요청은 시험 context로 끝나 그대로 둔다.
