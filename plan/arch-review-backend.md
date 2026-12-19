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
- [ ] B9 시각과 동기화 `internal/` — `make test`
- [ ] B10 출력·JWT·종료 정리 `internal/` `test/e2e/` `Makefile` — `make test`, `make e2e RUN='^TestUserApp$'`

## 테스트
- 전체 `make test`, `make lint`, 바뀐 경로의 e2e를 한 번에 하나씩 실행한다.

## 결정·메모
- B1·B2는 큐와 명령 정의를 공유한다. B3는 영어 사유와 주입한 로거, 공통 저장소 키를 쓴다.
- B4는 근거 다수에 따라 쓰기와 요청 시간을 제한한다. B5는 웹훅별 이전 키 하나를 허용한다.
- B6는 빌드 태그, B7은 종료 대기, B8은 가짜 Docker HTTP 서버로 검증한다.
- B9는 고정 시각과 진행 확인, B10은 동작 검증과 외부 정리, B11은 마이그레이션한 DB 복제를 쓴다.
- B12는 권한 상승 차단과 init만 적용하고 B13은 인증 정보를 가린 오류를 에이전트에만 남긴다.
- B6에서 중단 지점과 관련 시험은 `liftoff_test`로 묶고, 기본 CI에서도 가짜 구현을 쓰도록 `internal/deploy/deploytest/`로 옮겨 시험에서만 가져온다.
