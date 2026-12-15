# cloud-deploy-3-app-vm

`spec/cloud-deploy-3-app-vm.md`를 구현한다. 사용자 앱을 AWS 시드니의 Liftoff 관리 VM 한 대에 올리고, 서로 다른 GitHub 계정의 검증 앱 두 개가 각자 `https://<앱>.mainship.site`로 응답하게 한다. `liftoff`에는 앱 주소 도메인 설정과 검증 앱 소스만 더하고(PR 하나), 인프라는 `sena-1212/liftoff-infra`를 역할별로 나눠 기존 GCP 서버 루트를 `control-plane/gcp/`로 옮겨 서버 환경 변수만 고치고, 사용자 앱이 도는 곳의 AWS 루트를 `app-runtime/aws/`에 새로 둔다(그 저장소의 PR 하나). 3단위 다음은 5단위(빌드 서비스)다.

## 바뀌는 파일
- `internal/deploy/host.go`, `internal/deploy/host_test.go` — 앱 이름과 앱 도메인으로 공개 호스트를 만드는 규칙 하나(`AppHost`)
- `internal/api/api.go`, `internal/api/apps.go`, `internal/api/api_test.go` — `Server.AppDomain`, 앱 조회 응답의 `host`
- `internal/queue/queue.go`, `internal/queue/timeouts_test.go`, `internal/queue/requests_test.go` — `Job.DeployJob(appDomain)`
- `internal/remote/runner.go`, `internal/remote/` 시험 파일 — `Runner.AppDomain`, 첫 전환과 주기 점검 재등록의 호스트
- `cmd/liftoff-server/main.go`, `cmd/liftoff-server/main_test.go` — `LIFTOFF_APP_DOMAIN` 읽기·검사·전달
- `test/e2e/system_test.go`, `test/e2e/proxycheck_test.go` — 앱 도메인 옵션, 도메인을 설정한 재등록 e2e
- `test/cloudverify/` — 검증 앱 소스(Go 앱, Dockerfile, 사용법 README)
- `.github/workflows/checks.yml` — 별도 모듈인 검증 앱의 시험을 CI에서 돌림
- `docs/design.md` — 앱 주소 도메인 결정(요구 5)
- `docs/operations.md` — 서버 환경 변수 표에 `LIFTOFF_APP_DOMAIN`과 적용 순서, 머신 설정 전제가 어디서 설정되는지
- `units/cloud-deploy.md` — 끝나면 3단위 상태를 `완료`로
- 다른 저장소 `sena-1212/liftoff-infra`:
  - `liftoff-infra/control-plane/gcp/` — 저장소 루트의 기존 GCP 서버 루트를 옮긴 곳. 그중 `cloud-init.yaml`, `server.tf`, `variables.tf`, `terraform.tfvars.example`을 고쳐 `LIFTOFF_APP_DOMAIN`, `LIFTOFF_DEPLOY_LATEST_ENABLED=true`, `LIFTOFF_CONTAINER_RESTART_ENABLED=true` 전달
  - `liftoff-infra/app-runtime/aws/` — AWS·`mainship.site`용 새 Terraform 루트(`versions.tf`, `providers.tf`, `variables.tf`, `outputs.tf`, `network.tf`, `iam.tf`, `registry.tf`, `secrets.tf`, `vm.tf`, `cloud-init.yaml`, `cloudflare.tf`, `budget.tf`, `terraform.tfvars.example`, `.terraform.lock.hcl`)
  - `liftoff-infra/README.md` — 저장소 구성(역할 → 클라우드), 바뀐 경로, 3단위 절차(AWS 가입·플랜 확인부터 VM 교체 시 앱 다시 올리기까지)
  - `liftoff-infra/.github/` — CI의 validate·tflint와 Dependabot이 두 루트를 모두 보게

## 작업 순서
- [x] 1. **앱 주소 도메인 설정** (요구 4)
  - `internal/deploy`에 `AppHost(app, domain string) string`을 두고 도메인이 비면 `localhost`를 쓴다. 지금 `.localhost`를 붙이는 세 곳(`internal/api/apps.go:105`, `internal/queue/queue.go:106`, `internal/remote/runner.go:530`)을 모두 이 함수로 바꾼다. 도메인 값은 `api.Server.AppDomain`, `remote.Runner.AppDomain`이 들고, `queue.Job.DeployJob`은 도메인을 인자로 받는다(러너가 넘김).
  - `cmd/liftoff-server`: `LIFTOFF_APP_DOMAIN`이 비면 지금처럼 `<앱>.localhost`를 쓴다. 값은 소문자 DNS 이름(라벨 1~63자, `a-z0-9-`, 하이픈으로 시작·끝 안 됨, 끝 점 없음)이고, 가장 긴 앱 이름(32자)을 붙여도 253자 안이어야 한다. 아니면 DB 연결 전에 값을 담은 오류로 시작하지 않는다. 같은 값을 api와 러너에 넘긴다.
  - `docs/operations.md`: 서버 표에 `LIFTOFF_APP_DOMAIN`을 넣고, 에이전트가 처음 붙기 전에 모든 서버에 같은 값을 넣으며 운영 중에 바꾸면 앱마다 다시 배포해야 새 주소로 등록된다고 적는다. "머신 설정 전제" 절에 설정 위치(`liftoff-infra/app-runtime/aws/cloud-init.yaml`)를 적는다.
  - e2e: `systemOptions`에 앱 도메인을 두고 `loseApp`·응답 확인이 도메인을 따른다. 새 시험은 도메인을 설정해 앱을 배포하고, 조회 응답의 `host`가 `<앱>.<도메인>`이며 그 호스트로 응답하고, 프록시에서 앱을 지운 뒤 재배포 없이 같은 호스트가 같은 커밋으로 돌아오는지 본다.
  - 파일: `internal/deploy/host.go`, `internal/deploy/host_test.go`, `internal/api/api.go`, `internal/api/apps.go`, `internal/api/api_test.go`, `internal/queue/queue.go`, `internal/queue/timeouts_test.go`, `internal/queue/requests_test.go`, `internal/remote/runner.go`, `internal/remote/`, `cmd/liftoff-server/main.go`, `cmd/liftoff-server/main_test.go`, `test/e2e/system_test.go`, `test/e2e/proxycheck_test.go`, `docs/operations.md`
  - 테스트: `make test PKG='./internal/deploy/ ./internal/api/ ./internal/queue/ ./internal/remote/ ./cmd/liftoff-server/'`, `make lint`, `make e2e RUN='TestProxyRepair'`(새 시험 이름도 `TestProxyRepair`로 시작)
- [x] 2. **검증 앱** (완료 기준 2~5의 관측 수단)
  - 기존 `test/e2e/testdata/sampleapp/`의 동작(커밋 SHA 응답, 헬스체크 지연, 연결 시도 `probe`)을 바탕으로, 저장소에 그대로 넣어 쓸 수 있는 다단계 Dockerfile 앱을 만든다. 경로는 고정이다: `GET /`(앱 이름·SHA·배포 ID), `GET /up`(헬스체크, 지연 전 503·뒤 200), `GET /headers`(`Host`, `X-Forwarded-Proto`, `X-Forwarded-For`만), `GET /probe`. 운영자가 쓴 경로를 라우트로 등록하지 않는다. `app.json`은 `name`·`health_delay_ms`·`port`(기본 8080)만 받고 모르는 필드는 설정 오류로 시작하지 않는다. `probe.json`은 B의 내부 `IP:포트` 하나(`{"b": "..."}`, IP 리터럴만)다.
  - probe 대상은 항상 셋이다: B로 TCP 연결, 코드에 고정한 IMDS 토큰 요청(`PUT /latest/api/token`)과 토큰 없는 요청(`GET /latest/meta-data/`). 연결이 되거나 HTTP 응답을 받으면 "연결됨", 실제 연결 시도가 거부·시간 초과되면 "차단", B 미설정·설정 오류·요청 생성 실패처럼 시도 전에 끝나면 "확인 불가"(검증 실패)다. 빌드 단계 `RUN`은 배포 ID를 입력으로 넣어 배포마다 다시 돌고(같은 VM의 다른 앱이 남긴 빌드 캐시를 쓰지 않게) 결과에 배포 ID·실행 시각을 남긴다. 실행 중 시도는 동시에 한 번만 돌고 10초 동안 결과를 재사용한다.
  - README에 두 계정 저장소에 넣는 법(두 앱 모두 `port: 8080`, 헬스 경로 기본 `/up`), 헬스체크를 늦게 통과하는 커밋 만드는 법, B 양성 대조·IMDS 대조·배포 ID 대조와 통과 조건(빌드·실행 중 결과 6개가 모두 "차단")을 적는다. 두 계정 저장소 생성·push는 사용자가 한다.
  - 파일: `test/cloudverify/`
  - 테스트: 로컬에서 `docker build`·`docker run`으로 SHA·헤더·지연·probe 응답 확인, `test/cloudverify`에서 `go test -race ./...`(CI에서도 돈다)·`go vet ./...`·루트 golangci 설정 린트
- [x] 3. **GCP 서버에 앱 도메인 전달** (요구 4)
  - 저장소 루트의 GCP 루트를 `control-plane/gcp/`로 옮긴다(state는 백엔드 prefix로 정해져 그대로다). 옮긴 루트 변수 `app_domain`(기본 빈 값)을 서버 유닛 환경 `LIFTOFF_APP_DOMAIN`으로 넘긴다. 운영 값은 `mainship.site`. 지금 서버는 이미지 다이제스트를 고정하므로, 1번이 들어간 서버 이미지를 2단위 절차로 올리고 새 다이제스트와 `app_domain`을 모든 서버에 함께 적용한 뒤에 앱 VM 에이전트를 연결한다(README 순서).
  - 파일: `liftoff-infra/control-plane/gcp/`, `liftoff-infra/README.md`
  - 테스트: 옮긴 직후(변수 변경 전) `terraform init` 뒤 `terraform plan`이 No changes, 변경 뒤 `terraform fmt -check`, `terraform validate`, `terraform plan`이 VM 메타데이터(다이제스트·환경 변수) 변경만 보이는지
- [x] 4. **AWS 루트와 `mainship.site`** (요구 1, 2, 3, 5~11)
  - 새 루트 `liftoff-infra/app-runtime/aws/`(state는 기존 GCS 버킷의 다른 prefix). 전용 VPC·퍼블릭 서브넷·IGW(NAT 없음), 인바운드 없는 보안 그룹. EC2 `m7i-flex.large`, Amazon Linux 2023, 공인 IPv4 자동 할당, IMDSv2 필수·응답 홉 제한 1·IPv6 엔드포인트 끔, 인스턴스 역할(Session Manager는 AWS 관리 정책 `AmazonSSMManagedInstanceCore`, 세 SSM 파라미터(토큰 둘, 에이전트 이미지 다이제스트) 읽기(기본 `aws/ssm` 키라 KMS 권한은 따로 주지 않음), ECR 인증 토큰 발급과 `liftoff-agent` 저장소 pull). `user_data`와 AMI는 `ignore_changes`로 두어 재적용이 VM을 멈추거나 바꾸지 않게 하고, 부팅 구성을 바꿀 때는 README의 교체 절차를 쓴다.
  - cloud-init: Docker Engine 설치, `daemon.json`(`default-address-pools`, 로그 `max-size`·`max-file`), `liftoff` 네트워크, `cloudflared`·에이전트 systemd 유닛(`Restart=always`; 에이전트는 부팅마다 SSM에서 토큰과 이미지 다이제스트를 읽고 ECR에 로그인해 받음, `LIFTOFF_SERVER_URL=https://api.mainship.cloud`, `LIFTOFF_MAX_BUILDS=1`), Docker 빌드 캐시 정리 타이머(하루 한 번, `Persistent=true`로 꺼져 있던 동안 놓친 실행을 켤 때 보충).
  - kamal-proxy는 한 번 만든 컨테이너를 Docker 재시작 정책(`always`)으로 다시 시작해, 에이전트가 붙여 둔 앱 네트워크 연결을 장애·재부팅 뒤에도 유지한다(상태 볼륨 유지, 포트 공개 없음). 프록시 컨테이너를 새로 만들 때는 README 절차로 앱 네트워크를 다시 연결한다.
  - 메타데이터: 홉 제한 1은 IMDSv2 토큰 응답만 막으므로, 호스트 방화벽(Docker 문서의 `DOCKER-USER` 체인)에서 Docker 네트워크발 `169.254.169.254` 패킷도 막는다. AWS의 DNS는 다른 주소(`169.254.169.253`, VPC+2)라 2단위의 DNS 예외가 필요 없다. 호스트의 SSM·ECR 자격 증명 요청은 이 체인을 지나지 않는다. Docker 재시작 뒤에도 규칙이 다시 걸리게 유닛으로 둔다.
  - ECR `liftoff-agent`: 지금 쓰는 다이제스트에 운영 태그를 두고, 수명 주기 규칙은 태그 없는 이미지와 후보 태그만 정리한다. 에이전트 이미지 다이제스트는 변수로 Terraform이 관리하는 SSM 파라미터(String)로 두어, 바꿀 때 VM을 재시작하지 않고 apply로 파라미터만 갱신한 뒤 에이전트 유닛만 다시 시작한다. 프록시 컨테이너는 에이전트 유닛 시작 전에 없을 때만 만든다. 새 이미지로 poll을 확인한 뒤 이전 운영 태그를 옮긴다.
  - SSM SecureString 두 개: 둘 다 write-only 인수로 써서 SSM 파라미터 쪽 state에 값이 남지 않게 한다. Tunnel 토큰은 Terraform이 넣고(읽어 오는 Cloudflare data source 값은 2단위처럼 state에 남아 버킷 권한으로 보호), 에이전트 토큰은 Terraform이 자리 값만 한 번 쓰고 실제 값은 운영자가 `put-parameter`로 넣는다.
  - Cloudflare(`mainship.site` 영역): 앱용 원격 관리 Tunnel과 ingress(`*.mainship.site` → `http://kamal-proxy:80`, 나머지 404), `*` CNAME(프록시 켬) → Tunnel, Always Use HTTPS·최소 TLS 1.2.
  - 예산: 크레딧 제외 실제 비용 기준, 50·90·100% 메일 알림, 금액·메일은 변수.
  - README 3단위 절: AWS 가입과 무료 플랜에서 `m7i-flex.large`·쓰는 서비스 확인(`describe-instance-types` free-tier 필터), 크레딧·만료일·예상 비용과 재검토일, AWS CLI 인증, `mainship.site` 네임서버 위임(DNSSEC 확인)과 영역 ID, Cloudflare API 토큰에 `mainship.site` 권한 추가, GCP 서버 다시 띄우기와 새 서버 이미지·`app_domain` 적용, `default`에 배치된 앱 정리(운영 DB에서 한 번), ECR 생성 → `agent` 타깃 이미지 빌드·push와 다이제스트 등록 → `liftoff-server machine add default`로 토큰 최초 발급과 SSM 등록(교체할 때만 다시) → VM 생성과 에이전트 첫 연결, 에이전트 이미지 갱신, 프록시 컨테이너를 새로 만들 때 앱 네트워크 재연결, VM 교체 뒤 앱 다시 올리기(최신 배포 API).
  - 파일: `liftoff-infra/app-runtime/aws/`, `liftoff-infra/README.md`
  - 테스트: `terraform fmt -check`, `terraform validate`, `terraform plan` 검토, apply 전 Astra 리뷰(정적 검증까지. 부팅·복구 동작은 5번에서 확인)
- [x] 5. **운영 적용과 검증** (spec 완료 기준 전부)
  - GCP 서버를 다시 띄우기 전에 사용자에게 묻는다. README 순서대로 적용한다. 두 계정 저장소의 생성·push는 사용자가 하고, 등록·관측은 운영자 API와 스크립트로 한다.
  - spec 검증 방법대로 확인한다: 실행 중인 서버 이미지 다이제스트와 앱 조회 `host`, 배치·주소·헤더, A 빌드~전환 중 1초 간격 관측과 B 컨테이너 ID, 빌드 단계·컨테이너의 probe 결과(캐시 무효화 확인, VM·Docker 재시작 뒤 다시), 프록시 등록 삭제 뒤 2분 안 복구, VM 재부팅·Docker·각 프로세스(kamal-proxy 포함) 비정상 종료 뒤 5분 안에 재배포 없이 두 앱의 사고 전 커밋 복구와 토큰 버전·`agent_seen_at`, 재적용 동안 두 주소 연속 관측과 인스턴스 ID·시작 시각·토큰 버전 불변, 새 앱 네트워크 서브넷·새 컨테이너 로그 옵션·캐시 정리 최근 성공, 외부 연결 시도·SSM 접속, 비밀값 대조와 `gitleaks`·state 버킷 권한, `terraform plan` No changes, 예산 알림·수신자.
  - 파일: `units/cloud-deploy.md`
  - 테스트: 위 검증 결과, `check-spec`

## 테스트
- 단위: `AppHost`(빈 도메인, 도메인), 앱 조회 응답 `host`(설정·미설정), `DeployJob`의 호스트, 러너의 첫 전환·재등록 요청 호스트, `LIFTOFF_APP_DOMAIN` 검사(빈 값, 정상, 대문자, 끝 점, 라벨 64자, 너무 긴 값).
- e2e: 도메인을 설정한 프록시 재등록 시험과 기존 `TestProxyRepair` 계열(`.localhost` 그대로).
- 인프라: 두 루트의 `fmt`·`validate`·`plan`, 핵심 변경(부팅 구성, 보안 그룹, IAM, 메타데이터 옵션, 비밀 주입)은 apply 전 Astra 리뷰.
- 운영: 5번의 spec 검증 방법.

## 결정·메모
- 인스턴스: `m7i-flex.large`(2 vCPU, 8 GiB). 무료 플랜 대상 목록에 있다. 시드니 단가($0.1197/시간)로 하루 10시간이면 월 약 $41(디스크 약 $2.9는 꺼져 있어도 나감, 공인 IPv4 $0.005/시간), 계속 켜면 월 약 $94. 크레딧 $200·플랜 만료일 2027-06-14 기준으로, 계속 켜 두는 경우의 소진일 한 달 전인 2027-01-15를 재검토일로 잡았다(liftoff-infra README 4부 2).
- 메타데이터 차단은 홉 제한 1에 `DOCKER-USER` 규칙을 더한다. 홉 제한만으로는 연결 자체가 남아 spec 기준에 못 미친다. 2단위에서 같은 주소가 DNS여서 막혔던 문제는 AWS에서는 DNS 주소가 달라 생기지 않는다.
- kamal-proxy는 systemd가 매번 새로 만들지 않고 Docker 재시작 정책으로 같은 컨테이너를 살린다. 앱 네트워크 연결은 컨테이너에 붙어 있어, 새로 만들면 등록이 남아도 앱에 닿지 않는다.
- `liftoff-infra`는 역할(`control-plane/` Liftoff 서비스, `app-runtime/` 사용자 앱이 도는 곳) 아래에 클라우드로 나눈다. Liftoff 서버도 다른 클라우드에 올릴 수 있게 되면 클라우드 이름만으로는 어느 쪽 코드인지 구분되지 않기 때문이다. 나중에 Liftoff가 CSP API로 VM을 직접 만들면 `app-runtime/<클라우드>/`에는 VM이 빠지고 네트워크·역할·권한·레지스트리·도메인 같은 바탕만 남는다.
- AWS 루트를 GCP 루트와 나눠 앱 VM 변경이 GCP 서버 plan·apply와 섞이지 않게 한다. state는 운영자만 읽는 기존 GCS 버킷을 다른 prefix로 쓴다.
- 재적용이 VM을 멈추지 않게 `user_data`·AMI 변경을 무시하고, 바꿀 때는 VM 교체 절차를 쓴다. 교체하면 로컬 이미지가 사라지므로 README에 앱 다시 올리기를 둔다(5단위에서 레지스트리로 해소).
- 에이전트 이미지는 AWS 안의 ECR에 두고 인스턴스 역할로 받는다(장기 자격 증명 없음). 6단위의 자동 게시가 같은 저장소를 쓴다.
- 앱 호스트 규칙은 `internal/deploy`에 하나만 둔다. 여러 VM 라우팅은 그 작업에서 배포 대상 구현으로 추가한다.
- 검증 앱 두 계정 저장소는 사용자가 만든다. 소스는 `test/cloudverify/`에서 복사한다.
- 검증 앱은 다른 저장소 루트에 그대로 복사해 빌드하도록 `test/cloudverify/`에 별도 `go.mod`를 둔다. 그래서 루트 `make lint`·`go vet ./...` 대상에서 빠지므로, 같은 golangci-lint 설정으로 그 폴더에서 따로 돌린다.
- 검증 앱은 경로를 고정하고 운영자 입력을 이름·지연·포트·B 주소로 줄였다. 헬스 경로 설정이 리뷰 지적 반복의 원인이었고 Liftoff 기본 `/up`으로 충분하다. 격리 판정은 B 양성 대조와 빌드·실행 중 결과 6개로 한다.
- 서버에 `LIFTOFF_DEPLOY_LATEST_ENABLED=true`를 켠다. VM 교체 뒤 앱을 다시 올리는 절차가 최신 배포 API를 쓰고, 새 서버 이미지와 새 에이전트 이미지를 함께 올려 운영 문서의 켜는 조건을 만족한다.
- 서버에 `LIFTOFF_CONTAINER_RESTART_ENABLED=true`도 켠다. 앱 컨테이너는 `unless-stopped`라 Docker 데몬이 비정상 종료되면 멈춘 채 남으므로, 요구 1의 재배포 없는 복구를 위해 Liftoff의 컨테이너 다시 시작 기능을 쓴다(Docker `live-restore`는 쓰지 않는다).
- 앱 VM은 꺼 둔 상태에서도 재적용이 VM을 바꾸지 않게 공인 IP 할당 여부를 `ignore_changes`에 넣고, 실수 삭제를 막는 종료 보호를 켠다. 비밀이 아닌 운영 값(`enable_vm`, 에이전트 이미지 다이제스트, Tunnel 토큰 회전 번호)은 커밋되는 `ops.auto.tfvars`에 두어 운영자·PC가 달라도 같은 값으로 plan한다.
- 리전은 시드니(`ap-southeast-2`)다. AWS 계정이 Google 로그인 간편 가입(프로젝트 계정)이라 AWS가 관리하는 정책으로 허용 리전이 시드니·`us-east-1`·`us-west-2`뿐이고 IAM Identity Center를 쓸 수 없다. 무료 크레딧은 한 사람에게 한 번이라 새 계정으로 옮기지 않는다. CLI 인증은 `aws login`이다. 서울이 필요해지면(늦어도 무료 플랜이 끝날 때) 유료 전환과 고급 기능 활성화 뒤 리전 변수를 바꿔 VM을 다시 만든다. 한국 사용자는 Cloudflare 서울 엣지를 거쳐 들어오고 엣지와 VM 사이 왕복만 늘어난다.
- 운영자 접속은 Session Manager 하나다(인바운드 0건). 비상용 EC2 Instance Connect Endpoint를 잠시 두었다가 spec대로 지웠다. Session Manager의 `EOF`는 터미널 없는 실행 때문이었고, Run Command `AccessDenied`는 조직 정책(SCP)으로 추정되며 운영 절차에서 쓰지 않는다.
- 커밋된 `enable_vm = true`가 운영 값이다. VM이 state에 없을 때(처음 구축)만 8~10의 plan·apply에 `-var enable_vm=false`를 붙인다(liftoff-infra README 4부 8).
- 운영 검증(2026-12-15, 근거는 실행 명령 출력):
  - 배치·주소: VM 1대(시드니, IMDS 토큰 필수·홉 1·IPv6 끔), 서비스 5개 active. 에이전트 연결 전 `default`의 앱 0개·열린 명령 0개(기존 검증 앱은 `parked`로 옮김), 그 뒤 배치 지정 없이 등록한 두 앱과 에이전트 머신 모두 `default`. 웹훅 전달 202, 배포 SHA가 두 저장소 HEAD와 같다. 앱 조회 `host`, kamal-proxy 등록 호스트, 실제 응답 주소가 같고 인증서 검증 통과, `http://`는 301로 같은 경로의 https, `X-Forwarded-Proto: https`.
  - 무중단: A에 헬스체크 15초 지연 커밋을 push하고 1초 관측 82회 모두 200. A는 배포 3(기존 커밋)에서 배포 5(새 커밋)로 넘어갔고 B는 배포 4·같은 커밋, 컨테이너 ID(`be08ce3d…`)가 앞뒤로 같다.
  - 격리: B `172.16.3.2:8080` 양성 대조(호스트에서 `app-b` 응답), IMDS 대조(토큰 200·토큰 없음 401) 뒤 A의 빌드·실행 결과 6개 모두 차단, 대상과 배포 ID 5 일치. VM 재부팅 뒤 다시 측정해도 차단.
  - 복구: 프록시 등록 삭제 뒤 7초 복구(B 계속 200). kamal-proxy·cloudflared·에이전트·dockerd `kill -9`와 VM 재부팅 뒤 각각 26초 안에 두 앱이 사고 전 커밋으로 200, 토큰 v2 유지, 에이전트 poll 계속.
  - 재적용: liftoff-infra README 4부 15대로 plan·apply No changes, 그동안 28회 모두 200, 인스턴스 ID·시작 시각·토큰 버전 불변.
  - 원본 보호: 보안 그룹 인바운드 `[]`, 공인 IP의 22·80·443·8080 연결 시도 모두 차단, Session Manager 셸·sudo 접속.
  - Docker: 주소 대역 `172.16.0.0/12`(/24), `liftoff` 네트워크 `172.16.1.0/24`, 새 앱 네트워크도 이 풀에서 받음(B 컨테이너 `172.16.3.2`), 앱 컨테이너 포함 로그 `json-file` 10m×3.
  - 비밀값: 토큰 둘 다 SecureString, 실제 값이 두 저장소 파일·git 이력·user data에 0건, gitleaks 두 저장소 통과, state 버킷은 프로젝트 소유자만(균일 접근·공개 차단).
  - 예산: `liftoff` 100 USD, 크레딧 제외(`IncludeCredit=false`), 50·90·100% 메일 수신자.
  - 빌드 캐시 정리: `systemctl start liftoff-builder-prune.service` 직접 실행이 성공했다(`Result=success`, 종료 코드 0). 사용자 결정으로 이를 근거로 5번을 체크하고 3단위를 완료로 둔다. VM을 계속 켜 두지 않으므로 타이머(`daily`, `Persistent=true`) 실행 기록은 VM을 다음에 켤 때 `systemctl list-timers`의 LAST와 `journalctl -u liftoff-builder-prune.service`의 성공 기록으로 확인한다.
