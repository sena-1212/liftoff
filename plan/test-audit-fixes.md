# test-audit-fixes

시험 코드가 일반적인 시험 작성 원칙(공개 인터페이스의 입력·출력과 spec 완료 기준만 확인, 구현 세부 단언 금지, 한 시험 한 동작, 시간·순서에 흔들리지 않음, 실패 메시지로 원인을 앎)을 따르게 고친다. 제품 동작은 바꾸지 않는다. 2026-12-21 Sol 검토 113건(높음 60, 중간 39, 낮음 14)이 출발점이다.

## 바뀌는 파일
- `test/e2e/`, `test/cloudverify/`
- `internal/queue/`, `internal/store/` 의 `_test.go`, `internal/store/storetest/`
- `internal/api/` 의 `_test.go`
- `web/src/App.test.tsx`, `web/src/test/`
- `internal/remote/`, `internal/agent/`, `cmd/` 의 `_test.go`
- `internal/dockerrt/`, `internal/deploy/`, `internal/awsbuild/`, `internal/kamalproxy/`, `internal/github/`, `internal/webhook/`, `internal/appaccess/`, `internal/secretbox/`, `internal/logging/` 의 `_test.go`
- `plan/test-audit-fixes.md`

## 작업 순서
범위마다 별도 브랜치·worktree·PR로 나눠 동시에 진행한다. 각 항목은 지적을 하나씩 판정(맞음/틀림/일반 관례보다 엄격함)하고 맞는 것만 고친다.
- [ ] 1. e2e·cloudverify (Opus 5.5 high). 파일: `test/e2e/`, `test/cloudverify/`. 확인: 바꾼 시험만 `make e2e RUN=...`, 반복은 `-count=5`, `go test ./test/cloudverify/`
- [ ] 2. queue·store (Opus 5.5 high). 파일: `internal/queue/`, `internal/store/`, `internal/store/storetest/`. 확인: `make test PKG='./internal/queue/ ./internal/store/...'`
- [ ] 3. api (Opus 5.5 high). 파일: `internal/api/`. 확인: `make test PKG=./internal/api/`
- [ ] 4. 웹 화면 (Sonnet 5.5 high). 파일: `web/src/App.test.tsx`, `web/src/test/`. 확인: `make web-check`
- [ ] 5. remote·agent·cmd (Opus 5.5 high). 파일: `internal/remote/`, `internal/agent/`, `cmd/`. 확인: `make test PKG='./internal/remote/ ./internal/agent/ ./cmd/...'`
- [ ] 6. 나머지 internal (Sonnet 5.5 high). 파일: `internal/dockerrt/`, `internal/deploy/`, `internal/awsbuild/`, `internal/kamalproxy/`, `internal/github/`, `internal/webhook/`, `internal/appaccess/`, `internal/secretbox/`, `internal/logging/`. 확인: `make test PKG=<바꾼 패키지>`

## 테스트
- 바꾼 시험은 고친 단언이 실제로 잡는지 확인한다: 그 시험이 지키는 동작을 잠깐 깨뜨려 실패하는 것을 본 뒤 되돌린다(시험 코드만 커밋).
- 시간에 기대던 시험은 `-count=5` 반복으로 통과를 확인한다(go 단위 시험은 `-race` 포함).
- 범위별로 `make lint`, 웹은 `make web-check`.

## 결정·메모
- 검토 보고서: `~/.cache/liftoff/review/test-audit/` (1-test, 2-queue-store, 3-api-web, 4-remote-agent-cmd, 5-rest). 저장소에는 넣지 않는다.
- 에이전트 프로토콜 메시지, HTTP 응답, 화면 동작은 공개 계약이라 단언해도 된다. spec이 정한 값(예: 7일, 재시도 간격)은 구현 상수가 아니라 spec 값으로 단언한다.
- 제품 코드가 시험을 막는 구조(시계·신호를 넣을 곳이 없음)면 고치지 않고 해당 지적을 남겨 보고한다. 제품 코드를 바꿀 필요가 있으면 별도 작업으로 나눈다.
- 격리 기준 13의 "취소 뒤 늦게 끝난 빌드의 이미지"는 에이전트가 빌드를 멈춘 뒤로는 e2e에서 자연히 생기지 않는다. 만들 방법이 없으면 정리 동작을 단위 시험(`internal/remote`·`internal/queue`)에서 확인한다.
