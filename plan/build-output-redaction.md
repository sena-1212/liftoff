# build-output-redaction

## 바뀌는 파일
- `internal/deploy/redact.go`, `internal/deploy/redact_test.go`, `internal/deploy/reason.go`, `internal/deploy/reason_test.go`
- `internal/dockerrt/builder.go`, `internal/dockerrt/builder_test.go`
- `cmd/liftoff-agent/main.go`, `internal/agent/agent.go`, `internal/agent/agent_test.go`
- `internal/awsbuild/build.sh`, `internal/awsbuild/script_test.go`, `internal/awsbuild/builder.go`, `internal/awsbuild/builder_test.go`
- `internal/remote/reason_db_test.go`, `internal/remote/reason_codebuild_db_test.go`
- `plan/build-output-redaction.md`

## 작업 순서
- [x] 1. **값 기준 가림 부품.** `deploy`에 아는 비밀값 목록으로 만드는 가림 부품을 둔다. 값마다 원문, base64(표준·URL, 패딩 유무), URL 인코딩을 가리고, 사용자명·암호 쌍은 Basic 값도 가린다. 빈 값과 6바이트 미만 값은 넣지 않는다. 가릴 때는 값을 먼저, 그다음 기존 형식 규칙(`Redact`)을 적용한다.
  - 파일: `internal/deploy/redact.go`, `internal/deploy/redact_test.go`
  - 확인: `make test PKG=./internal/deploy/`
- [x] 2. **형식 규칙 보강.** `Authorization`은 인증 방식(Basic·Bearer·그 밖)과 값 한 토큰까지 헤더째 가린다. 키 뒤 공백은 줄을 넘지 않는다.
  - 파일: `internal/deploy/redact.go`, `internal/deploy/redact_test.go`
  - 확인: `make test PKG=./internal/deploy/`
- [x] 3. **분류를 가리기 전으로.** `BuildError`는 가리지 않은 출력으로 지금 규칙(단계 실패 표시가 있으면 사용자 탓, 없고 Liftoff 문구가 있으면 Liftoff 탓)대로 분류하고, 사유와 상세에는 1의 부품으로 가린 글을 담는다. 로컬 빌더의 `branch_missing` 판정도 가리기 전 출력으로 한다. AWS 빌더는 받은 `LIFTOFF_FAILURE`를 가리기 전에 분류하고, 레지스트리 호스트·계정 ID는 1의 부품으로 가린다(호스트는 `[registry]`).
  - 파일: `internal/deploy/reason.go`, `internal/deploy/reason_test.go`, `internal/dockerrt/builder.go`, `internal/dockerrt/builder_test.go`, `internal/awsbuild/builder.go`, `internal/awsbuild/builder_test.go`
  - 확인: `make test PKG='./internal/deploy/ ./internal/dockerrt/ ./internal/awsbuild/'`
- [x] 4. **에이전트 비밀값.** 에이전트는 `LIFTOFF_AGENT_TOKEN`을 로컬 빌더의 비밀값 목록에 넣는다. 로컬 빌더는 빌드 실패 출력을 그 목록으로 가리고, git·docker 자식 환경에서 목록에 넣은 설정 변수를 뺀다. 그 밖의 환경 변수와 다른 명령의 사유는 그대로다.
  - 파일: `cmd/liftoff-agent/main.go`, `internal/agent/agent.go`, `internal/agent/agent_test.go`, `internal/dockerrt/builder.go`, `internal/dockerrt/builder_test.go`
  - 확인: `make test PKG='./internal/agent/ ./internal/dockerrt/'`, `make e2e RUN='TestAppStatus|TestUserApp|TestRemoval|TestRegistry'`
- [x] 5. **CodeBuild 안의 인증값.** build.sh는 로그인에 쓴 Docker Hub 토큰과 ECR 암호를 그 빌드 동안 쥐고, 실패 출력을 내보내기 전에 각 값의 원문·base64와 로그인 쌍의 Basic 값을 가린다. 분류는 하지 않는다.
  - 파일: `internal/awsbuild/build.sh`, `internal/awsbuild/script_test.go`
  - 확인: `make test PKG=./internal/awsbuild/`
- [x] 6. **저장값 확인과 전체 확인.** 두 빌드 방식에서 시험용 비밀값이 든 빌드 실패를 만들고 DB 저장값과 사용자 API 응답을 본다.
  - 파일: `internal/remote/reason_db_test.go`, `internal/remote/reason_codebuild_db_test.go`, `plan/build-output-redaction.md`
  - 확인: `make test`, `make lint`, `make e2e RUN='TestAppStatus|TestUserApp|TestRemoval|TestRegistry'`

## 테스트
완료 기준
1. 등록한 값의 원문·base64(표준·URL, 패딩 유무)·URL 인코딩·Basic 값은 출력의 앞·중간·끝, 반복, 다른 값과 겹친 경우에도 조각 없이 가려진다. 빈 값과 6바이트 미만 값은 가리지 않는다.
2. `Authorization: Basic abc`·`Authorization: Negotiate abc`는 `[redacted]`가 되고, 같은 줄 다음 글과 다음 줄, `"token-types":"^6.0.0"`은 남는다. 두 번 가려도 결과가 같다.
3. 출력의 비밀값이나 형식 규칙 때문에 판정 문구가 가려져도 분류 결과(`build_failed`·Liftoff 탓·`branch_missing`)는 가리지 않았을 때와 같고, 두 빌더 결과가 같다.
4. 로컬 빌더의 git·docker 자식 환경에 `LIFTOFF_AGENT_TOKEN`이 없고 다른 변수는 남는다. 에이전트가 보내는 빌드 실패 보고에 그 값이 없다.
5. CodeBuild build 실패와 push 실패 각각에서 디코딩한 `LIFTOFF_FAILURE`에 Docker Hub 토큰·ECR 암호의 원문·base64·Basic 값이 없다.
6. 두 빌드 방식 모두 `deployments.failure_reason`·`reason_detail`과 사용자 API 응답에 시험용 비밀값이 없고, 마지막 오류 줄은 남는다.
7. main의 단위·DB·e2e 시험이 입력·기대값을 바꾸지 않고 통과한다.

시험은 위 입력·출력으로 쓰고, 새 시험은 고치기 전에 실패하는지 본다.

## 결정·메모
- build.sh는 URL 인코딩을 가리지 않는다. Docker Hub 토큰은 URL 인코딩해도 같고, ECR 암호가 인코딩되어 출력될 경로가 없다.
- 3번에서도 `internal/deploy/redact.go`를 수정했다. 계정 ID와 겹치는 다른 리전 ECR 호스트도 전체가 `[registry]`로 남도록 기존 호스트 형식을 겹침 처리에 포함한다.
- 근거(2026-12-22 조사): 공통 관례는 아는 비밀값을 값 그대로 가리는 것과, 실패 분류를 표시용 출력과 나누는 것이다. 형식 규칙은 정밀도가 높은 것(접두어 토큰, `Authorization` 헤더)만 더하고 키 이름 규칙은 넓히지 않는다. 최소 길이는 Buildkite(6바이트)를 따른다.
- 분류 규칙은 바꾸지 않고 가림 앞으로만 옮긴다. build.sh는 자르기와 아는 값 바꾸기만 하고 값에는 판정 문구가 없어, 서버가 받은 출력으로 분류해도 원문 분류와 같다. 새 export 변수는 없다.
- 새 비밀값 출처(나중의 사용자 비밀 변수 포함)는 그 값을 아는 쪽이 실행별 목록에 넣으면 된다. 서버 자신의 비밀은 빌드 환경에 들어가지 않아 넣지 않는다.
- 자식 환경은 비밀로 넣은 변수만 뺀다. 허용 목록이나 `LIFTOFF_*` 전체 제외는 Docker·git 설정이나 시험이 자식에 넘기는 값까지 끊는다.
- 운영 DB 읽기 전용 점검(2026-12-22, 사용자 승인): 실패 기록 3건, 명령 reason 0건이고 `[redacted]`가 든 기록이 없어 옛 기록 정리나 스키마 변경은 없다.
- 남는 한계: 끝 2000B 경계에 걸려 잘린 값, 등록하지 않은 값, 목록에 없는 형식(따옴표 안 JSON 비밀번호 등), 단계 출력에 단계 실패 문구를 찍은 뒤 데몬이 끊긴 경우의 분류는 다루지 않는다. 토큰 API 이력(없앨 예정)과 서버의 AWS SDK 오류 로그는 바꾸지 않는다.
