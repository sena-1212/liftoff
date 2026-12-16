# cloud-deploy-5-build-service

지금은 앱 VM의 에이전트가 사용자 Dockerfile을 직접 빌드하고 이미지도 그 VM에만 있다. 빌드가 서비스 중인 앱과 CPU·메모리를 나눠 쓰고, VM을 교체하면 롤백할 이미지가 사라진다. `spec/cloud-deploy-5-build-service.md`(승인됨)대로 빌드를 AWS CodeBuild로, 이미지를 ECR로 옮긴다.

흐름: 서버가 CodeBuild 빌드를 시작 → 빌드가 커밋을 받아 이미지를 만들고 앱 전용 ECR 저장소에 올림 → 서버가 ECR에서 다이제스트를 확인해 기록 → 에이전트가 `저장소@다이제스트`를 받아 컨테이너를 띄움 → 기존 헬스체크·전환. `deploy.Flow`는 고치지 않는다. `liftoff` PR 하나, `liftoff-infra` PR 하나다.

## 바뀌는 파일
- `internal/awsbuild/` — 새 패키지. CodeBuild 빌더(`deploy.Builder`), ECR 이미지 정리, 빌드 스크립트와 시험
- `go.mod`, `go.sum` — AWS SDK for Go v2(`config`, `service/codebuild`, `service/ecr`)
- `internal/remote/runner.go`, `internal/remote/` 시험 파일 — `Runner.Builder`, `Runner.Images`
- `internal/queue/turn.go`, `internal/queue/queue.go`, `internal/queue/` 시험 파일 — 에이전트 빌드 자리에서 외부 빌드 제외, 정리 대상 목록
- `internal/store/migrations/0010_external_build.sql`, `internal/store/migrate_upgrade_test.go` — `deployments.agent_build`와 올리기·되돌리기 시험
- `internal/agent/agent.go`, `internal/agent/` 시험 파일 — 실행 허락 전에 이미지 받기
- `internal/dockerrt/runtime.go`, `internal/dockerrt/pull.go`, `internal/dockerrt/` 시험 파일 — 레지스트리 이미지 받기, 다이제스트 기준 정리
- `cmd/liftoff-server/main.go`, `cmd/liftoff-server/main_test.go` — 빌드 방식 설정
- `cmd/liftoff-agent/main.go` — `LIFTOFF_REGISTRY_CONFIG`
- `test/e2e/registry_test.go` — 로컬 레지스트리로 받기·정리 시험
- `test/e2e/late_test.go` — main에서도 실패하던 시험 수정(직전 배포의 이미지 정리 명령이 먼저 붙잡혔다)
- `test/e2e/isolation_test.go` — main에서도 실패하던 시험 수정(WSL2에서 컨테이너가 시험 서버에 닿지 못했다)
- `test/cloudverify/` — 빌드 단계 격리 시험 대상 추가
- `docs/design.md`, `docs/operations.md` — 빌드 방식 결정, 환경 변수, 적용 순서와 되돌리기
- `plan/cloud-deploy-5-build-service.md` — 이 plan
- `units/cloud-deploy.md` — 끝나면 5단위를 `완료`로
- 다른 저장소 `sena-1212/liftoff-infra`:
  - `liftoff-infra/app-runtime/aws/` — 새 `build.tf`(CodeBuild 프로젝트·빌드 역할·로그 그룹), 새 `server_access.tf`(서버 역할), `iam.tf`, `secrets.tf`, `cloud-init.yaml`, `variables.tf`, `outputs.tf`, `terraform.tfvars.example`, `ops.auto.tfvars`
  - `liftoff-infra/control-plane/gcp/` — `cloud-init.yaml`, `server.tf`, `variables.tf`, `outputs.tf`, `terraform.tfvars.example`
  - `liftoff-infra/README.md` — 5단위 절차, 예상 비용, VM 교체 절차

## 작업 순서
- [x] 1. **에이전트: 이미지 받기와 다이제스트 기준 정리** (요구 4, 5, 9)
  - 이미지가 `저장소@sha256:…`이면 `start` 명령이 실행 허락을 받기 **전에** 받는다(새 선택 인터페이스 `agent.ImagePuller`). 받는 동안 롤백이 들어오면 명령이 무효가 되어 허락이 거절되고 컨테이너가 생기지 않는다. 허락 뒤 시작까지의 짧은 시간 제한(`callTimeout`)도 그대로다.
  - 이미 있으면 받지 않는다. 받기는 10분 안에서 세 번까지 시도하고, 실패·시간 초과는 `deploy.Failf`(실행 단계 실패)다. 로컬 이미지 ID(`sha256:…`)는 지금처럼 바로 실행한다.
  - 자격 증명은 `LIFTOFF_REGISTRY_CONFIG`가 가리키는 Docker `config.json`에서 받을 때마다 새로 읽는다. 변수가 없으면 인증 없이 받는다. 이 파일은 에이전트의 `docker build`에는 쓰지 않는다.
  - `PlanImagePrune`은 keep을 이미지 ID와 `RepoDigests` 둘 다와 비교한다. 지울 때는 그 이미지의 다이제스트 참조도 뗀 뒤 ID로 지운다.
  - 파일: `internal/agent/agent.go`, `internal/agent/`, `internal/dockerrt/runtime.go`, `internal/dockerrt/pull.go`, `internal/dockerrt/`, `cmd/liftoff-agent/main.go`, `test/e2e/registry_test.go`
  - 테스트: `make test PKG='./internal/agent/ ./internal/dockerrt/ ./cmd/liftoff-agent/'`, `make e2e RUN='TestRegistry'`(기본 인증을 건 로컬 레지스트리로 올바른 `config.json`이면 성공, 없으면 실패, 폴더 안의 파일을 바꾸면 재시작 없이 성공, 없는 이미지, 지운 뒤 다시 받기, keep 이미지 보존)
- [x] 2. **서버: 빌더와 레지스트리 정리를 끼울 자리** (요구 3, 8, 9)
  - `Runner.Builder`(`deploy.Builder`)가 있으면 `deploy.Flow`에 그것을, 없으면 지금처럼 에이전트 실행기를 넣는다. `Runner.Images`(`Prune(ctx, 앱, keep, retired)`)가 있으면 에이전트 정리 뒤에 부른다. 실패는 로그로 남기고 에이전트 정리와 같은 주기로 다시 한다.
  - 빌드 자리: `Queue.ExternalBuilds`는 러너가 `Builder` 유무로 정한다. 켜지면 머신의 `free_builds`를 보지도 예약하지도 않고, 시작하는 기록에 `agent_build = false`를 적는다. `Poll`은 `agent_build`인 기록만 자리에서 뺀다. 열 기본값은 `true`라 섞인 버전의 서버도 지금처럼 센다.
  - `PrunePlan`은 keep과 함께 정리 대상(`retired_images` 중 keep이 아닌 것)을 돌려준다.
  - 파일: `internal/remote/runner.go`, `internal/remote/`, `internal/queue/turn.go`, `internal/queue/queue.go`, `internal/queue/`, `internal/store/migrations/0010_external_build.sql`, `internal/store/migrate_upgrade_test.go`
  - 테스트: `make test PKG='./internal/queue/ ./internal/remote/ ./internal/store/...'`. 대역 빌더로 빌드 자리 0인 머신에서 배포, 여러 앱 동시 배포, 최신 버전 배포와 실패의 커밋 기록, 다시 배포, 빌드 중 롤백 때 ctx 취소, 늦게 끝난 빌드로 전환하지 않음, 재빌드 없는 롤백을 본다. 대역 `Images`로 에이전트 정리 뒤 keep·정리 대상이 맞게 넘어가는지, 정리 명령이 전달되지 않으면 부르지 않는지, 실패하면 다음 주기에 다시 부르는지도 본다.
- [x] 3. **CodeBuild 빌더와 ECR 정리** (요구 1, 2, 5~9)
  - **시작**: 앱 저장소 `<레지스트리>/<앱 ID>-<앱 이름>`이 없으면 태그 변경 불가로 만든다. `StartBuild`에 코드에 든 buildspec을 `buildspecOverride`로, 저장소 주소·브랜치·커밋·태그·라벨 값을 환경 변수로 넘긴다. 소스는 `NO_SOURCE`라 사용자 저장소의 `buildspec.yml`은 읽히지 않는다. 태그는 `<배포 ID>-<임의 8자>`다.
  - **대기**: 계정 한도(`AccountLimitExceededException`)와 호출 제한은 간격을 늘려 가며 다시 시작한다. CodeBuild 대기열 시간은 최대(8시간)로 두고, 대기열에서 시간 초과로 끝난 빌드는 다시 시작한다. 5초마다 `BatchGetBuilds`로 보고, 잠깐의 조회 실패는 넘긴다. 10분 넘게 조회하지 못하면 중지를 요청하고 빌드 단계 실패로 끝낸다.
  - **취소**: ctx가 끝나면 `StopBuild`를 요청한다. `StartBuild`는 취소와 분리한 ctx로 부르고, 시작 시도마다 태그와 `idempotencyToken`을 고정한다. 응답을 잃으면 5분 안에 같은 요청을 다시 보내 같은 빌드의 ID를 얻고, 그 사이 취소됐으면 바로 중지한다. 새 토큰은 한도 초과로 거절됐거나 대기열 시간 초과가 확정된 뒤에만 쓴다. 빌드 ID는 배포 ID와 함께 로그에 남긴다.
  - **결과**: 스크립트는 사용자 빌드가 실패해도 정상 종료하고 커밋과 실패 이유(로그 끝 2000바이트, base64)를 내보내기 변수로 준다. 변수 없이 끝난 빌드는 CodeBuild가 알린 단계·상태를 이유로 쓴다. 성공하면 서버가 ECR에서 태그의 다이제스트를 조회해 `저장소@다이제스트`를 돌려준다.
  - **스크립트**(`internal/awsbuild/build.sh`): 순서는 네트워크 차단 → git 받기 → Docker Hub 로그인 → `docker build` → ECR 로그인 → push다.
    - git 전송 제한, 같은 이름의 태그 거절, 강제 푸시된 커밋 받기, 오류 문구, 빌드 인자 2개와 라벨 3개는 `internal/dockerrt/builder.go`와 같게 한다. 제한 시간은 스크립트가 `timeout`으로 지킨다(받기 5분, 빌드 20분, push 10분). 빌드 전체 제한(`timeoutInMinutesOverride`)은 이 합에 여유를 더한 값이다.
    - 빌드 컨테이너에서 `169.254.169.254`, `169.254.170.2`, 그리고 바깥 컨테이너(Docker API 포함)로 가는 연결을 iptables로 막는다. 규칙을 걸지 못하면 빌드하지 않는다.
    - `docker build`는 환경 변수를 비우고(`env -i`) Docker Hub 로그인만 든 설정으로 돌린다. ECR 로그인은 빌드가 끝난 뒤 별도 설정 폴더에서 한다. `--provenance=false`로 매니페스트 하나만 올린다.
    - Docker Hub 토큰은 로그인 직전에 SSM에서 읽어 표준 입력으로 넘긴다. 세 번 시도해도 로그인하지 못하면 `docker build`를 시작하지 않고 `Docker Hub 인증 실패`로 끝낸다(익명으로 계속하면 공용 IP 한도에 걸린다). 로그인 설정은 체크아웃 폴더와 빌드 컨텍스트 밖에 둔다.
  - **정리**: 앱 저장소의 이미지 중 keep이 아니면서 정리 대상이거나, 올린 지 1시간이 넘은 것만 다이제스트로 지운다(한 번에 100개). 응답의 이미지별 실패를 확인해 이미 없는 것은 완료로 보고, 나머지는 다이제스트와 사유를 로그에 남겨 다음 주기에 다시 지운다. 1시간은 차례를 잃은 서버가 방금 올라온 이미지를 지우지 않게 하는 여유다.
  - **설정**: `LIFTOFF_BUILDER`가 비면 에이전트 빌드, `aws`면 `AWS_REGION`, `LIFTOFF_AWS_BUILD_PROJECT`, `LIFTOFF_AWS_APP_REGISTRY`가 필수다. 값이 없거나 모르는 방식이면 시작하지 않는다. `LIFTOFF_BUILD_TIMEOUT`은 선택이고 `docker build` 제한 시간(기본 20분)을 바꾼다. 자격 증명은 SDK 표준 변수(`AWS_ROLE_ARN`, `AWS_WEB_IDENTITY_TOKEN_FILE`)로 받고, SDK가 갱신할 때마다 토큰 파일을 다시 읽는다. 시작할 때 AWS를 부르지 않는다.
  - 파일: `internal/awsbuild/`, `go.mod`, `go.sum`, `cmd/liftoff-server/main.go`, `cmd/liftoff-server/main_test.go`, `docs/design.md`, `docs/operations.md`
  - 테스트: `make test PKG='./internal/awsbuild/ ./cmd/liftoff-server/'`, `make lint`, 전체 `make test`와 `make e2e`(빌드 방식 미설정)
- [x] 4. **AWS·GCP 인프라** (요구 2, 4, 6, 7, 10)
  - **CodeBuild**: 리눅스 x86_64 `general1.medium`, privileged, 관리형 이미지, 프로젝트 동시 실행 한도 없음(두면 대기열 없이 거절된다), 로그 보관 14일. 프로젝트 자체 buildspec은 실패만 하는 자리 값이다.
  - **빌드 역할**: `liftoff-apps/*` push, ECR 로그인 토큰 발급, Docker Hub 파라미터 읽기, 자기 로그 쓰기만. 이미지 삭제와 `liftoff-agent` 저장소 권한은 없다.
  - **서버 역할**: `accounts.google.com` 연동. 서비스 계정 숫자 ID(`sub`, `aud`)와 정한 대상(`oaud`)을 모두 고정한다. 권한은 이 프로젝트의 `StartBuild`·`BatchGetBuilds`·`StopBuild`와 `liftoff-apps/*`의 저장소 생성·이미지 조회·삭제만이다.
  - **GCP 서버 VM**: 컨테이너의 메타데이터 차단은 유지한다. 호스트 타이머가 20분마다 ID 토큰을 받아 `/run` 아래 전용 폴더에서 파일을 원자적으로 바꾸고, 서버 컨테이너에 그 폴더를 읽기 전용으로 붙인다. 폴더와 파일은 서버 사용자(UID 65532)만 읽는다. 토큰을 못 받아도 서버는 뜨고 타이머가 다시 시도한다.
  - **앱 VM**: 호스트 타이머가 부팅 때와 6시간마다 인스턴스 역할로 ECR에 로그인해 전용 폴더의 `config.json`을 원자적으로 바꾸고, 그 **폴더**를 에이전트 컨테이너에만 읽기 전용으로 붙인다(파일 하나만 붙이면 교체해도 옛 파일이 보인다). 로그인에 실패하면 30초 간격으로 다시 시도한다. VM 역할에 `liftoff-apps/*` 받기만 더한다. 부팅 구성이 바뀌므로 README 절차로 VM을 교체한다.
  - **Docker Hub**: SSM SecureString 자리만 Terraform이 만들고 값은 운영자가 넣는다(에이전트 토큰과 같은 방식). 사용자 이름은 변수다. **사용자가 Docker Hub에서 공개 저장소 읽기 전용 토큰을 만들어야 한다.**
  - README: 첫 apply 전에 예상 빌드 시간·저장 용량과 기존 자원을 합한 월 비용을 예산 100달러와 남은 크레딧·만료일에 대조해 적는다. VM 교체 절차는 이렇게 고친다: 교체 전에 앱별 서비스 중 커밋과 등록 브랜치의 최신 커밋이 같은지 확인하고(다르면 최신 버전을 먼저 배포해 확인한다), 교체 뒤 앱마다 최신 버전을 배포한다. 다시 배포는 실패한 배포만 받으므로 쓰지 못한다. 이전 버전 롤백은 ECR에 올린 배포부터 된다. 첫 교체 전의 이미지는 ECR에 없어 다시 빌드해야 한다.
  - 파일: `liftoff-infra/app-runtime/aws/`, `liftoff-infra/control-plane/gcp/`, `liftoff-infra/README.md`
  - 테스트: 두 루트의 `terraform fmt -check`·`validate`·`plan` 검토, apply 전 Astra 리뷰
- [x] 5. **시험 빌드로 CodeBuild 동작 확인** (문서로 확인되지 않은 것)
  - 사용자 승인 뒤 빌드 자원만 먼저 apply하고, 3번과 같은 buildspec으로 운영 앱과 무관한 시험 저장소를 빌드한다. 3번의 PR을 머지하기 전에 한다.
  - 확인: 내보내기 변수의 반환과 길이, iptables 차단, 빌드 단계에서 자격 증명 주소·메타데이터·Docker API에 닿지 않음, `RUN --network=host` 거절, 자체 `buildspec.yml` 무시, Docker Hub 로그인. `test/cloudverify/`의 빌드 단계와 실행 중 시험에 이 주소들과 자격 증명 파일·환경 변수가 보이는지를 더한다. 값은 출력하지 않고, 결과가 빠지면 실패다.
  - 빌드 로그와 실패 이유에 Docker Hub 토큰이 없는지 값을 출력하지 않고 대조한다. 실제 역할로 IAM 정책 시뮬레이션을 한다(빌드 역할의 `liftoff-agent` 변경·삭제, 서버 역할의 범위 밖 호출 거부).
  - CodeBuild 동작: 같은 `idempotencyToken`으로 두 번 시작해 빌드가 하나인지, 동시 한도를 채운 상태에서 대기열 제한 5분짜리 빌드가 만료될 때의 상태·단계 값이 3번의 판정과 같은지 본다.
  - 정상 빌드도 본다: 빈 `LIFTOFF_REQUEST_COMMIT`(최신 버전)이 받아들여지는지, `RUN`에서 DNS와 패키지 내려받기가 되는지, 자격 증명 주소를 막은 채 끝난 실패 빌드에서도 결과 변수와 로그가 돌아오는지, 오래 막아도 로그와 상태가 정상인지.
  - `ADD`로 자격 증명 주소와 Docker API(`127.0.0.1:2375`)를 받으려는 시도, `# syntax=`로 지정한 다른 프런트엔드에서의 시도도 막히는지 본다.
  - `test/cloudverify/`에 무시돼야 할 `buildspec.yml`을 두고, README의 통과 조건을 새 대상 기준으로 고친다(빌드가 VM 밖으로 나가 빌드 단계의 B 연결 차단은 격리 근거가 되지 않는다).
  - 하나라도 다르면 스크립트를 고치고 다시 확인한다. 격리가 안 되면 운영에 켜지 않는다.
  - 파일: `test/cloudverify/`, `internal/awsbuild/`
  - 테스트: 시험 빌드 기록과 결과, `test/cloudverify`의 `go test -race ./...`
- [x] 6. **운영 적용과 검증** (spec 완료 기준 전부)
  - VM을 켜기 전에 사용자에게 묻는다. 순서: 새 에이전트 이미지 게시 → 앱 VM 교체와 에이전트 연결 확인 → 모든 서버를 새 이미지로(빌드 방식 미설정) → 서버가 AWS 역할을 받는지, ID 토큰의 남은 시간이 갱신 간격보다 긴지 확인 → 모든 서버에 `LIFTOFF_BUILDER=aws` → 검증 앱 두 개 배포. 방식을 먼저 켜면 옛 에이전트가 레지스트리 이미지를 받지 못한다.
  - spec의 검증 방법대로 확인한다. 끝나면 VM을 끈다.
  - 파일: `units/cloud-deploy.md`
  - 테스트: spec 검증 결과, 두 저장소 `gitleaks`, `terraform plan` 변경 없음, `check-spec`

## 테스트
- 단위(`internal/awsbuild/`): CodeBuild·ECR 대역으로 한도 초과 뒤 시작, 대기열 시간 초과 뒤 재시작, 조회 실패, 취소 때 중지 요청, 시작 요청이 수락된 뒤 응답을 잃고 취소(빌드 1개, 그 ID로 중지), 시간 초과, 변수 없는 실패, 다이제스트 조회, 정리 규칙(keep, 정리 대상, 최근 이미지, 100개 초과, 일부 실패 뒤 재시도).
- 스크립트: 실제 `bash`·`git`과 `docker`·`aws`·`iptables` 대역으로 Dockerfile 없음, 없는 브랜치, 같은 이름의 태그, 강제 푸시된 커밋, 빌드 실패·시간 초과, 로그인 실패 때 `docker build` 호출 0회, 환경 변수 비움, ECR 로그인 시점을 본다.
- 자격 증명 갱신: 토큰 파일과 `config.json`을 바꾼 뒤 만료 시각을 넘겨, 재시작 없이 새 값을 쓰는지 본다.
- DB: 2번의 배포·롤백·자리 계산. `make dev-up`의 PostgreSQL이 필요하다.
- e2e: 로컬 레지스트리 시험과 기존 전체(빌드 방식 미설정).
- 운영: 5번과 6번.

## 결정·메모
- **buildspec은 서버 코드에 둔다.** 스크립트와 결과를 읽는 코드가 함께 바뀌므로 한 저장소에서 시험하고 함께 배포한다. `StartBuild` 권한이 있으면 어차피 덮어쓸 수 있어, 경계는 빌드 역할의 좁은 권한이다.
- **앱마다 ECR 저장소를 둔다.** 게시 대상과 정리 범위가 앱으로 나뉜다. spec의 "그 앱의 저장소에만 게시"를 따른다. 앱은 실행 중에 생기므로 저장소는 첫 배포 때 서버가 만들고, 고정 자원(빌드 프로젝트, 역할, 접두사 권한, 비밀 자리)은 Terraform이 만든다. 앱 저장소는 `terraform plan`에 나타나지 않는다.
- **ECR 수명 주기 정책은 쓰지 않는다.** 서비스 중인 이미지를 모르고 지울 수 있어 삭제는 서버의 보관 판단으로만 한다.
- **자격 증명은 호스트가 받아 파일로 넘긴다.** 컨테이너의 메타데이터 차단을 유지하고, 서버와 에이전트는 표준 파일만 읽어 클라우드별 코드가 늘지 않는다. 서버가 ECR 토큰을 명령에 실어 보내는 방식은 토큰이 DB에 남아 쓰지 않는다.
- **빌드 ID는 DB에 저장하지 않는다.** 중단된 배포는 지금처럼 실패로 확정된다. 서버 재시작 뒤 빌드를 이어받을지는 4단위에서 정한다. 서버가 비정상 종료되면 그 빌드는 제한 시간까지 돌 수 있고, 남은 이미지는 정리가 지운다.
- 레지스트리 정리는 앱의 차례를 쥔 채 하므로 30초로 제한하고, 부르기 직전에 차례를 다시 확인한다. 차례를 잃은 서버의 낡은 보관 목록으로 지우지 않기 위해서다.
- 이미지 받기는 2초, 5초 간격을 두고 세 번, Docker Hub·ECR 로그인도 같은 간격으로 세 번 시도한다. 빌드 뒤의 다이제스트 조회는 1분 동안 다시 시도한다.
- 빌드 컨텍스트에는 에이전트 빌드처럼 `.git`과 태그를 넣는다. `git describe`로 버전을 정하는 Dockerfile이 그대로 빌드된다.
- CodeBuild 빌드는 HTTP(S) 저장소만 받는다. 로컬 경로 저장소는 에이전트 빌드에서만 쓴다.
- `Dockerfile`과 `.dockerignore`의 심볼릭 링크는 저장소 안의 파일을 가리킬 때만 허용한다. 밖을 가리키거나 대상이 없으면 실패시킨다. Docker는 그런 `.dockerignore`를 오류 없이 무시해 제외하려던 파일이 이미지에 들어간다.
- 자격 증명 주소 차단은 git 받기와 `docker build` 동안 빌드 컨테이너의 바깥(`OUTPUT`)에도 건다. BuildKit의 원격 소스 요청은 바깥에서 나가기 때문이다. SSM·ECR을 부를 때만 푼다.
- `StartBuild`의 응답을 잃은 뒤에는 앞 요청이 받아들여졌는지 알 수 없어, 약 5분 동안 같은 토큰으로만 다시 보낸다. 그동안 한도 초과가 이어지면 대기하지 않고 실패한다. 새 토큰으로 시작하면 빌드가 둘이 될 수 있다.
- 서버를 정상 종료할 때 빌드 중지 요청까지 끝나도록 서버 유닛은 강제 종료까지 180초를 기다린다.
- 빌드 실패 이유에서는 레지스트리 호스트, 계정 번호, AWS 키 ID만 가린다.
- 앱 VM의 ECR 로그인은 `docker login` 대신 `aws ecr get-authorization-token`의 값으로 `config.json`을 직접 쓴다. 에이전트 이미지 다이제스트(`ops.auto.tfvars`)는 6번에서 바꾼다.
- 한도를 기다리는 배포도 서버의 `LIFTOFF_MAX_DEPLOYMENTS` 자리를 쓴다. 자리가 모두 차면 다른 앱의 배포·롤백은 대기한다(`docs/operations.md`에 적었다). 한도 거절이 이어지면 10분마다 경고 로그를 남긴다.
- Docker Hub 개인 계정의 로그인 한도는 6시간당 200회이고 모든 빌드가 나눠 쓴다. 사용자가 늘면 유료 요금제나 캐시를 검토한다.
- 서버마다 설정이 잠깐 달라도 배포는 된다. 그동안 설정이 없는 서버가 잡은 배포만 에이전트가 빌드하므로, 모든 서버에 적용한 뒤부터 VM에서 빌드하지 않는다.
- 되돌리기: 모든 서버에서 `LIFTOFF_BUILDER`를 비우면 에이전트 빌드로 돌아가고, 새 에이전트는 이미 올린 이미지로도 롤백할 수 있다. 그동안 ECR 정리는 멈춘다. 옛 에이전트로 되돌리면 레지스트리 이미지로의 롤백은 실행 단계에서 실패한다.
- 시험 빌드 결과(2026-12-16, 실제 CodeBuild·ECR):
  - 정상 빌드·최신 버전·패키지 내려받기·이미지 안의 `git describe --tags` 성공. 없는 브랜치·없는 커밋·빌드 실패·시간 초과는 이유와 커밋이 돌아오고, 취소하면 빌드가 `STOPPED`가 된다.
  - 차단 규칙이 없으면 `RUN`에서 `169.254.170.2`에 닿는다. 규칙을 걸면 빌드 단계의 모든 주소가 차단되고 자격 증명 파일·환경 변수가 없다. `ADD`와 다른 프런트엔드는 시간 초과로, `--network=host`와 `--security=insecure`는 허용되지 않아 실패한다. 저장소의 `buildspec.yml`은 실행되지 않았다.
  - 로그와 실패 이유에 Docker Hub 토큰이 없다. 역할 시뮬레이션도 정한 범위와 같다.
  - 같은 `idempotencyToken`은 빌드 하나가 된다. 동시 한도 15개를 채우면 다음 빌드는 대기한다. 대기열에서 만료되면 전체 상태는 `FAILED`이고 `QUEUED` 단계만 `TIMED_OUT`이라, 단계로 판정하게 고쳤다.
  - ECR 정리는 keep을 남기고 정리 대상만 지운다.
- 운영 검증 결과(2026-12-16, 앱 VM 교체 뒤 `LIFTOFF_BUILDER=aws`, 검증 앱 A·B):
  - 직접 push(배포 18)와 PR merge(배포 22)가 사람 손 없이 배포됐다(배포 이력의 접수부터 완료까지 66초, 65초). 응답 커밋과 등록 브랜치의 커밋이 같고, DB에 기록된 다이제스트·ECR·컨테이너의 이미지가 같다(VM의 `docker inspect`). 에이전트 로그의 빌드 명령은 0건이다.
  - 시험 중 1초마다 부른 두 앱의 응답은 모두 200이다. A가 헬스체크를 15초 기다리는 동안 이전 버전이 응답했고 B는 바뀌지 않았다.
  - Dockerfile 없음·빌드 실패는 빌드 단계, 헬스체크 실패는 전환 단계 실패로 이유와 함께 남고 기존 커밋이 계속 응답했다. 최신 버전 배포는 두 앱에서 모두 성공했다. 시간 초과, 이미지 받기 실패, 자격 증명 갱신, 한도 대기는 `make test`로 봤다.
  - 빌드 중 롤백은 바로 완료되고 그 빌드는 `STOPPED`가 됐다. VM에서 이미지를 지운 버전으로의 롤백은 새 빌드 없이 끝났다.
  - 보관 개수를 넘긴 이미지만 ECR과 VM에서 지워졌고 그 버전의 롤백은 `409 image_not_retained`다.
  - 격리 시험 앱의 `/probe`가 빌드 단계와 실행 중 모두 `통과`이고(대조한 B의 주소·컨테이너가 시험 전후로 같다) 저장소의 `buildspec.yml`은 실행되지 않았다. 빌드 로그와 배포 이력에서 Docker Hub 토큰의 실제 값을 찾아 0건이었다.
  - 서버는 지정한 서비스 계정으로만 임시 자격 증명을 받고 `liftoff-agent` 저장소 조회는 거부된다. 두 루트의 `terraform plan`은 변경이 없다.
  - 머지된 코드로 `make e2e` 전체가 한 번에 통과했다. `make test`와 두 저장소의 `gitleaks`도 통과했다. 머지 전 e2e에서는 `TestInterruptedWorkIsSettledNotRerun`이 실패했고 따로 다시 돌려 통과했었다. 그때 모든 프로세스의 로그가 약 57초 건너뛰었고, 같은 시각에 시스템 로그에도 시계 변경이 남아 있어 개발 PC의 시계가 뛴 것으로 봤다.
- 3단위에서 남은 빌드 캐시 정리 타이머의 실행 확인은 5단위에서 뺐다(사용자 결정). 새 VM에서 실행 시각(매일 00:00 UTC)이 아직 오지 않아 예약만 확인했고, NAT 인스턴스를 적용하려고 VM을 켤 때 본다. spec의 완료 기준은 아니다.
- `TestIsolationAppNetworks`는 main에서도 실패하던 시험이다. 시험 서버가 IPv6 겸용 소켓을 열면 WSL2가 그 포트를 Windows의 `::1`로만 중계해 컨테이너가 닿지 못했다. IPv4로 열고, 중계가 시작될 때까지 기다리게 고쳤다.
- 구현은 1~3번을 나눠 에이전트에게 맡기고, 빌드 격리·IAM·큐 변경은 핵심 변경으로 교차 리뷰한다.
