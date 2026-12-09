# cloud-deploy-2-server

`spec/cloud-deploy-2-server.md`를 구현한다. Liftoff 서버를 GCP VM 한 대와 Cloud SQL로 상시 운영하고, Cloudflare를 거쳐 `https://api.mainship.cloud`로 연다. `liftoff`에는 실제 클라이언트 IP 헤더 설정과 요청 읽기 시간 상한만 더하고(PR 하나), 인프라는 비공개 저장소 `sena-1212/liftoff-infra`의 Terraform으로 만든다(그 저장소의 PR 하나). 지금 서버 한 대·작은 DB는 비용 때문이고, 고른 방식은 사용자 규모가 커져 서버를 여러 대로 늘릴 때 다시 만들지 않고 이어 갈 수 있어야 한다.

## 바뀌는 파일
- `internal/api/api.go` — `Server`에 실제 클라이언트 IP를 읽을 헤더 이름 필드를 둔다
- `internal/api/requestlog.go` — `client_ip`를 설정한 헤더에서 읽고, 쓸 수 없으면 연결한 쪽 IP로 떨어진다
- `internal/api/requestlog_test.go` — 헤더 미설정·없음·빈 값·IP 아님·zone 포함·반복 헤더·쉼표 목록·정상 값 시험
- `cmd/liftoff-server/main.go` — `LIFTOFF_CLIENT_IP_HEADER` 읽기·검사, `Server`에 전달, `http.Server`의 `ReadTimeout`
- `cmd/liftoff-server/main_test.go` — 잘못된 헤더 이름 설정 시험, 느린 웹훅 본문이 끊기고 배포 기록이 없는 시험
- `units/cloud-deploy.md` — 끝나면 2단위 상태를 `완료`로
- 다른 저장소 `sena-1212/liftoff-infra`(경로는 그 저장소 루트 기준, Terraform 루트 하나):
  - `liftoff-infra/versions.tf`, `liftoff-infra/providers.tf`, `liftoff-infra/variables.tf`, `liftoff-infra/outputs.tf` — 버전 고정, provider, 입력(`enable_server`·`db_ready` 기본 끔, 이미지 다이제스트, 예산 금액, Cloudflare 계정·영역 ID 등)
  - `liftoff-infra/project.tf` — API 켜기, 기본 Compute 서비스 계정 권한 정리
  - `liftoff-infra/network.tf` — VPC·서브넷·Cloud NAT·IAP 방화벽·Private Services Access
  - `liftoff-infra/database.tf` — Cloud SQL 인스턴스와 DB
  - `liftoff-infra/secrets.tf`, `liftoff-infra/registry.tf`, `liftoff-infra/iam.tf` — 비밀 4개와 Tunnel 토큰 버전, Artifact Registry, VM 서비스 계정
  - `liftoff-infra/budget.tf` — 예산과 수신자
  - `liftoff-infra/billing_export.tf` — 결제 상세 내보내기를 받을 BigQuery 데이터세트
  - `liftoff-infra/server.tf`, `liftoff-infra/cloud-init.yaml` — VM과 부팅 구성
  - `liftoff-infra/cloudflare.tf` — Tunnel과 ingress, DNS, 영역 설정, 요청 수 제한 규칙
  - `liftoff-infra/README.md`, `liftoff-infra/.gitignore`, `liftoff-infra/.terraform.lock.hcl`, `liftoff-infra/terraform.tfvars.example` — Terraform 밖의 절차, state·로컬 파일 제외, provider 잠금(커밋), 입력 값 예시(자리표시만)

## 작업 순서
- [x] 1. **실제 클라이언트 IP 헤더** (요구 6)
  - `Server`에 `ClientIPHeader string`을 두고(빈 값이면 끔) `api.New`의 인자는 바꾸지 않는다. `clientIP`를 `Server` 메서드로 바꿔, 헤더 이름이 설정됐고 `r.Header.Values(name)`가 정확히 하나이며 그 값이 쉼표 없이 `netip.ParseAddr`로 해석되고 `Zone()`이 빈 IP면 `addr.String()`을, 아니면 지금의 `RemoteAddr` 호스트를 쓴다. 쓸 수 없는 헤더 값은 로그에 남기지 않는다.
  - `cmd/liftoff-server`: `LIFTOFF_CLIENT_IP_HEADER`가 비어 있으면 끔. 값이 HTTP 헤더 이름으로 쓸 수 없는 문자(공백·제어 문자·구분자)를 담으면 그 이름을 담은 오류로 시작하지 않는다. DB 연결 전에 검사한다.
  - 파일: `internal/api/api.go`, `internal/api/requestlog.go`, `internal/api/requestlog_test.go`, `cmd/liftoff-server/main.go`, `cmd/liftoff-server/main_test.go`
  - 테스트: `make test PKG='./internal/api/ ./cmd/liftoff-server/'`, `make lint`
- [x] 1-2. **요청 읽기 시간 상한** (요구 11)
  - `http.Server`에 `ReadTimeout` 20초를 두고 `ReadHeaderTimeout` 10초는 그대로 둔다. 20초는 헤더와 본문을 합친 상한으로, GitHub가 웹훅 응답을 기다리는 10초보다 여유가 있다. `IdleTimeout`을 따로 두지 않으면 keep-alive 대기도 20초가 되므로, 운영 검증에서 20초 넘게 쉰 뒤의 앱 조회 200과 웹훅 202로 `cloudflared`가 끊긴 연결을 다시 잡는지 확인한다.
  - 상한 값과 `http.Server` 구성을 시험할 수 있게 `run()` 밖의 함수로 뺀다. 시험은 같은 구성에 짧은 상한을 주고 서명된 웹훅 본문을 상한보다 느리게 보내 상한의 두 배 안에 연결이 끊기고 배포 기록이 없는지, 같은 구성에서 정상 속도의 웹훅이 202인지, 실제 구성의 `ReadTimeout`이 20초인지 본다.
  - 파일: `cmd/liftoff-server/main.go`, `cmd/liftoff-server/main_test.go`
  - 테스트: `make test PKG=./cmd/liftoff-server/`, `make lint`
- [x] 2. **기반 자원과 Cloudflare** (요구 2, 3, 5, 7, 8, 10과 4의 SSH)
  - 사용자 준비(README 1부): GCP 가입·이 서비스 전용 프로젝트·결제 연결, 예산을 만들 결제 계정 권한(Billing Account Administrator 등), `gcloud`·`terraform`(1.11 이상)·`gitleaks` 설치, `gcloud auth login`과 프로젝트 선택, `gcloud auth application-default login`(Terraform용), 운영자 계정의 IAP 터널·SSH(OS Login)·VM 서비스 계정 사용 권한 확인, state 버킷(서울, 균일 버킷 수준 접근, 공개 접근 방지, 버전 관리) 생성, Cloudflare 계정 ID와 `mainship.cloud` 영역 ID 확인(영역은 이미 Cloudflare 네임서버로 위임됨), Cloudflare API 토큰(영역 권한은 `mainship.cloud`에 한정: DNS·Zone Settings·Zone WAF 편집 / 계정 권한은 그 계정에 한정: Cloudflare Tunnel 편집) 발급.
  - `versions.tf`의 GCS backend를 그 버킷으로 `terraform init`한다. 첫 `apply` 전에 버킷과 상위 IAM을 합산해 state 객체를 읽을 수 있는 주체가 운영자뿐인지 확인한다(Google 관리 서비스 에이전트는 사람·워크로드가 쓰는 주체가 아니라 제외하고 그 목록과 사유를 README에 적는다).
  - Terraform(`required_version >= 1.11`, google provider에 `billing_project`·`user_project_override = true`): API 켜기(의존 자원은 `depends_on`), 기본 Compute 서비스 계정 Editor 빼기(전용 프로젝트라 다른 워크로드 영향 없음), 전용 VPC·서울 서브넷(Private Google Access), Cloud Router·Cloud NAT, 방화벽은 IAP 대역 `35.235.240.0/20`의 22만 허용, Private Services Access, Cloud SQL PostgreSQL 17 Enterprise `db-f1-micro`(공개 IP 없음, 자동 백업, 삭제 보호)와 DB `liftoff`, Artifact Registry, Secret Manager 비밀 4개(DB URL, 웹훅 시크릿, 운영자 토큰, Tunnel 토큰), VM 서비스 계정과 최소 역할(이미지 읽기, 그 비밀 4개 접근, 로그·지표 쓰기), 예산(필터 `projects/<번호>`, 금액 변수, 50·90·100%, `EXCLUDE_ALL_CREDITS`, 수신은 기본 결제 관리자 수신을 켜 두거나 운영자 메일 알림 채널을 연결해 README에 적음).
  - Cloudflare: 원격 관리 Tunnel과 ingress(`api.mainship.cloud` → `http://liftoff-server:8080`, 나머지 404), `api` CNAME(프록시 켬) → Tunnel, Tunnel 토큰은 data source로 읽어 write-only 인수로 Secret Manager 버전에 넣음, 영역 설정 Always Use HTTPS·최소 TLS 1.2, 요청 수 제한 규칙 1개(`/apps`와 `/apps/*`, 식은 `eq`·`wildcard`, IP당 10초 100회 초기값, 넘으면 10초 차단). VM은 아직 만들지 않는다(`enable_server = false`, 이때 이미지 다이제스트는 비워도 되고 `true`면 필수로 검증).
  - 파일: `liftoff-infra/versions.tf`, `liftoff-infra/providers.tf`, `liftoff-infra/variables.tf`, `liftoff-infra/outputs.tf`, `liftoff-infra/project.tf`, `liftoff-infra/network.tf`, `liftoff-infra/database.tf`, `liftoff-infra/secrets.tf`, `liftoff-infra/registry.tf`, `liftoff-infra/iam.tf`, `liftoff-infra/budget.tf`, `liftoff-infra/cloudflare.tf`, `liftoff-infra/README.md`, `liftoff-infra/.gitignore`, `liftoff-infra/.terraform.lock.hcl`
  - 테스트: `terraform init`, `terraform fmt -check`, `terraform validate`, `terraform plan` 검토 후 사용자 확인을 받아 `terraform apply`, 뒤에 state 버킷의 유효 읽기 권한 재확인, `gcloud sql instances describe`로 버전·edition·공개 IP·백업, `gcloud billing budgets describe`로 필터·크레딧 처리·비율·수신, Cloudflare API로 Tunnel 존재·ingress, 영역 설정 두 값, 요청 수 제한 규칙(켜짐·식·값) 조회
- [x] 3. **서버 VM 켜기** (요구 1, 2의 DB 권한, 3의 HTTPS, 4, 9)
  - README 2부(켜기 전): DB 서버 역할의 비밀번호를 `openssl rand -hex 32`로 만들어 Cloud SQL 사설 IP와 함께 DB URL 비밀로 바로 등록(화면·파일에 남기지 않음), 웹훅 시크릿·운영자 토큰도 같은 방식으로 등록, 서버 이미지를 `--target server --platform linux/amd64`로 빌드·게시해 다이제스트를 변수로 적기, 관리자 `postgres` 비밀번호를 `gcloud sql users set-password --prompt-for-password`로 설정.
  - `enable_server = true`로 apply해 VM을 만든다. 서버 유닛은 `db_ready = false`라 시작하지 않고 `cloudflared`만 뜬다. 이때 `gcloud compute ssh --tunnel-through-iap` 접속, Tunnel 연결, 서버 유닛 미기동을 확인한다.
  - README 3부(켠 뒤): IAP로 VM에 들어가 `psql` 컨테이너를 관리자로 띄워(비밀번호는 `psql` 프롬프트에만 입력) `cloudsqlsuperuser`가 아닌 서버 역할을 만든다. 역할 비밀번호는 VM이 DB URL 비밀에서 읽은 값을 쓴다. `GRANT <역할> TO postgres` 뒤 `ALTER DATABASE liftoff OWNER TO <역할>`로 DB 소유자로 만든다(PostgreSQL 16 이상의 역할 규칙, 인스턴스에서 확인). 이때 마이그레이션 기록 테이블이 없음을 확인한다(빈 DB). 이어서 `db_ready = true`로 apply하고 VM을 재부팅해 cloud-init을 반영한다.
  - VM: 서울 e2-small, Container-Optimized OS, 외부 IP 없음, 서비스 계정에 `cloud-platform` 접근 범위, `google-logging-enabled=true`. cloud-init이 부팅마다 systemd 유닛을 쓰고 `daemon-reload`·`start`를 한다(COS의 `/etc`는 재부팅 때 지워져 `enable`이 남지 않는다).
    - 서버·`cloudflared` 유닛: 시작 전에 그 유닛에 필요한 비밀값만 메타데이터 토큰과 `curl`로 Secret Manager REST에서 읽어(응답의 `payload.data`를 `sed`로 뽑아 `base64 -d`, COS에 `jq`가 없다) root 전용 tmpfs의 env 파일로 바꾼 뒤 `docker run --rm`(포그라운드)으로 띄운다. 공유 Docker 네트워크는 두 유닛보다 먼저 도는 네트워크 준비 유닛(oneshot) 한 곳에서 만들고, 이미 있으면 재사용한다. 재시작은 systemd `Restart=always`와 `RestartSec=5s`가 맡아, 부팅 직후 DB가 늦어 서버가 바로 끝나도(`internal/store/store.go:70`) 시작 횟수 제한에 걸리지 않는다.
    - 서버는 `LIFTOFF_LISTEN_ADDR=:8080`, `LIFTOFF_LOG_FORMAT=json`, `LIFTOFF_CLIENT_IP_HEADER=CF-Connecting-IP`이고 컨테이너 이름은 Tunnel ingress 대상(`liftoff-server`)과 같으며 호스트 포트를 공개하지 않는다. 서버 이미지는 다이제스트로, `cloudflared`는 버전 태그로 고정한다. Artifact Registry 인증은 `docker-credential-gcr`로 한다.
  - 이미지 갱신·롤백(README): 다이제스트 변수를 바꿔 apply한 뒤 VM을 재부팅하고, 실행 중인 컨테이너의 이미지 ID를 지정 다이제스트의 이미지 ID와 대조한다. 실패하면 이전 다이제스트로 같은 절차를 밟는다. 자동 갱신은 6단위에서 한다.
  - 파일: `liftoff-infra/server.tf`, `liftoff-infra/cloud-init.yaml`, `liftoff-infra/variables.tf`, `liftoff-infra/outputs.tf`, `liftoff-infra/README.md`
  - 테스트: `terraform plan` 검토 후 사용자 확인을 받아 각 `terraform apply`, 첫 VM 부팅 뒤 IAP 접속·Tunnel 연결·서버 유닛 미기동, DB 역할 설정 뒤 마이그레이션 기록 테이블 없음, `db_ready = true` 적용·재부팅 직후 IAP로 DB 접속 값만 넘긴 `psql` 컨테이너에서 마이그레이션 기록 테이블 생성과 서버 역할(`cloudsqlsuperuser` 아님, DB 소유자), `curl https://api.mainship.cloud/healthz` 200과 `curl -I http://api.mainship.cloud/healthz`의 HTTPS 넘김, 두 컨테이너가 같은 네트워크에 붙어 있는지, 유닛 상태와 실행 중인 이미지 ID 대조, 다시 `terraform plan`이 "No changes"
- [x] 4. **운영 검증과 마무리** (완료 기준 전부)
  - spec의 검증 방법을 차례로 실행한다: `gcloud compute instances list`로 VM 수·종류·리전, 실행 중인 서버 컨테이너의 환경에서 DB 연결 주소의 호스트·포트만 뽑아(전체 출력 금지) Cloud SQL 사설 주소와 대조, Cloudflare API로 Tunnel 연결 상태·ingress·영역 설정 두 값, 원본 직접 연결 불가(외부 IP 없음, 인바운드 규칙), 운영자 토큰으로 `POST /apps`로 검증용 저장소를 등록한 뒤 토큰 유무 401·200, 그 저장소의 JSON push 웹훅 202와 배포 이력 SHA, 그 전달의 웹훅 요청 로그가 Cloud Logging에 있는지, 30초 넘게 요청 없이 둔 뒤 토큰을 붙인 앱 조회 200과 새 push의 웹훅 202(읽기 상한과 keep-alive), VM 재부팅과 서버 프로세스 SIGKILL을 각각 시험해 두 경우 모두 사람 손 없이 5분 안에 공개 `/healthz` 200(재부팅은 유닛 성공과 두 컨테이너의 같은 네트워크 연결도 확인), 출구 IPv4를 아는 단말에서 `curl -4`로 다른 IP를 `CF-Connecting-IP`에 넣어 토큰을 붙인 앱을 조회하고 응답 `X-Request-Id`의 로그 `client_ip`가 출구 IPv4와 같은지와 같은 기간 로그에 비밀값 세 개가 없는지, 요청 수 제한(같은 출구 IP에서 빈 집계 창마다 `/apps`에 100회와 300회를 각각 10초 안에 보내고 경과 시간·429 개수를 기록: 첫째 0개, 둘째 1개 이상, 마지막 요청 10초 뒤 토큰을 붙인 앱 조회 200), 이미지 갱신·롤백 절차 한 번, `gitleaks`(두 저장소 이력), state 버킷과 상위 IAM을 합산해 객체를 읽을 수 있는 주체가 운영자뿐인지(Google 관리 서비스 에이전트 제외), 공개 접근 방지, 예산 수신자. 검증 출력에 컨테이너 환경 전체를 찍지 않는다.
  - 전체 `make test`, `make lint`, check-spec 뒤 `units/cloud-deploy.md`의 2단위를 `완료`로 바꾼다.
  - 파일: `units/cloud-deploy.md`, `liftoff-infra/README.md`
  - 테스트: 위 검증 명령 전부, 마지막 `terraform plan` "No changes", 아래 `## 테스트`의 전체 검증, check-spec

## 테스트
- `liftoff`: `make dev-up` 뒤 `make test`, `make lint`. e2e는 돌리지 않는다(바뀐 코드는 요청 로그의 `client_ip`와 `http.Server` 읽기 상한이다. e2e는 이 헤더를 설정하지 않고 요청이 20초 안에 끝나므로 지금 동작과 같고, 읽기 상한은 `make test PKG=./cmd/liftoff-server/`의 시험이 본다).
- `liftoff-infra`: `terraform fmt -check`, `terraform validate`, `terraform plan`, apply 뒤 "No changes".
- 운영: spec의 검증 방법을 실제 GCP·Cloudflare에서 실행한다.

## 결정·메모
- 원본 보호는 Cloudflare Tunnel로 한다. 인바운드 포트와 외부 IP 없이 인터넷 직접 연결과 다른 Cloudflare 계정 경로가 함께 막힌다(AOP는 Tunnel과 함께 못 쓰고 공개 포트가 필요하다). 서버를 늘리면 서버마다 같은 Tunnel의 커넥터를 띄워 이어 간다. 영역의 SSL 모드는 바꾸지 않는다(Tunnel 구간은 따로 암호화된다).
- Always Use HTTPS와 최소 TLS 1.2는 영역 전체 설정이다. 다음 단위의 사용자 앱 주소가 같은 영역에 생겨도 HTTPS 전용은 Render·Vercel 같은 서비스의 일반 정책이라 공통 정책으로 둔다.
- VM은 외부 IP 대신 Cloud NAT로 밖에 나가고, Google API는 Private Google Access로 닿는다(직접 연결 불가를 구성으로 보장).
- VM은 Container-Optimized OS+cloud-init+systemd로 한다(Google이 container startup agent 종료 뒤 안내하는 경로, Docker·로그 수집 내장, 서버를 늘려도 같은 VM 구성을 쓴다). 재시작은 Docker 재시작 정책이 아니라 systemd가 맡아, 재부팅 때 Docker가 되살린 컨테이너와 유닛이 이름으로 부딪히지 않는다.
- 첫 apply, VM 켜기, 서버 시작을 한 Terraform 루트에서 `enable_server`·`db_ready`로 나눈다. 이미지·비밀·DB 역할이 생기기 전에 서버가 뜨지 않게 하려는 것이고, 환경·모듈 분리는 환경이 둘이 될 때 한다.
- 비밀값은 저장소·이미지·VM 메타데이터에 없고, 유닛별로 필요한 값만 root 전용 tmpfs의 env 파일로 넘긴다. Docker는 넘겨받은 환경 변수를 VM 디스크의 컨테이너 구성에 보관하므로(일반 컨테이너 운영 수준) 검증·로그에 컨테이너 환경 전체를 찍지 않는다.
- DB URL(비밀번호 포함)·웹훅 시크릿·운영자 토큰 3개는 Terraform 밖에서 등록해 state에 남지 않는다. Tunnel 토큰은 data source로 읽어 write-only 인수로 넘기며, data source 값은 state에 남는다(spec 요구 7: state 버킷은 운영자만 읽는다).
- 서버의 DB 계정은 `cloudsqlsuperuser`가 아니라 DB `liftoff`의 소유자인 일반 역할이다. Cloud SQL에서 gcloud로 만든 사용자는 기본으로 `cloudsqlsuperuser`를 받으므로 역할은 `psql`로 만든다.
- 요청 수 제한은 `/apps`와 `/apps/*`(관리 경로)에만 건다. 웹훅은 GitHub의 공유 송신 IP에서 여러 저장소 요청이 몰리고 429로 실패하면 자동 재전송되지 않으므로 빼고(서명 검사가 막는다), 에이전트 poll(머신마다 10초 20회)도 뺀다. Free는 호스트를 고를 수 없어 같은 영역의 다른 호스트도 경로가 같으면 센다. `eq`·`wildcard`는 Free에서 쓸 수 있다(`matches`만 Business 이상).
- Cloud SQL은 Enterprise edition을 명시한다(PostgreSQL 16 이상의 기본은 Enterprise Plus라 공유 코어 머신이 없다). 예상 비용(서울, 월): e2-small 약 $16, `db-f1-micro`와 저장소 약 $12, Cloud NAT(게이트웨이와 공인 IPv4) 약 $4.7과 처리량, 나머지 무료 사용량 안. 합계 약 $33. 사용자 규모가 커지면 인스턴스 등급만 올린다.
- 후속(증설 단위): 서버 수 × 서버별 `pool_max_conns`에 마이그레이션·운영 연결 여유를 더해 DB 연결 한도와 대조하고(`internal/store/store.go:60`), Tunnel 커넥터 복제와 서버 장애 시 트래픽 전환을 검증한다. 이중화·LB·업타임 알림은 그때 한다.
- `terraform apply`는 실제 비용이 드는 외부 작업이라 plan 결과를 보여 주고 사용자 확인을 받은 뒤 실행한다. GCP 가입은 2번 단계 시작 직전에 사용자가 한다.
- 요청 읽기 상한은 서버 전체에 둔다. 웹훅은 서명 검사 전에 본문을 최대 25 MiB까지 읽고(`internal/api/webhook.go:28`), Cloudflare는 업로드 본문을 다 받은 뒤가 아니라 흘려 넘기고(https://github.com/cloudflare/cloudflared/issues/1485#issuecomment-3448774715) `cloudflared`도 QUIC 스트림을 그대로 요청 본문으로 넘기므로(`connection/quic_connection.go`) 느린 본문이 원본까지 올 수 있다. 원본까지의 지연은 실측하지 않았고, 상한은 그와 무관하게 인증 전 읽기를 유한하게 하려고 둔다. 다른 경로는 본문이 1 MiB 이하이고 에이전트 poll은 바로 답하는 짧은 요청이라 서버 전체 상한에 걸리지 않는다.
- 구현에서 더한 것(2단계): Cloud SQL은 VPC 안에서도 TLS 연결만 받고(`ssl_mode = "ENCRYPTED_ONLY"`, 서버 DB URL에 `sslmode=require`), 시점 복구(PITR)를 켠다. 프로젝트 메타데이터로 OS Login을 켠다. Tunnel 토큰 버전은 Tunnel ID와 회전 번호(`tunnel_token_rotation`)가 바뀔 때 새로 만든다. 예산에는 실제 사용액 50·90·100% 알림에 더해 월말 예상 금액 100% 알림(`FORECASTED_SPEND`)을 둔다. state 버킷은 만든 뒤 프로젝트 Editor·Viewer 편의 바인딩을 빼 프로젝트 Owner만 읽게 한다(Compute API를 켜면 기본 서비스 계정 등이 Editor를 받기 때문).
- `db-f1-micro`는 Google이 개발·테스트용으로 안내하고 Cloud SQL SLA에서 빠지는 공유 코어 등급이다. 비용 때문에 지금 쓰고, 사용자가 늘면 전용 코어 등급으로 `db_tier` 변수만 바꾼다.
- 구현에서 더한 것(3단계): `cloudflared` 태그를 변수(`cloudflared_image_tag`)로 두고, VM 이름·존·IAP SSH 명령을 출력으로 둔다. DB 역할 생성 스크립트는 관리자 비밀번호를 `sudo docker run` 전에 읽는다(COS의 sudo가 `use_pty`로 실행 중 터미널 입력을 가져가 비밀번호가 잘렸다). 역할을 DB 소유자로 바꾸려면 PostgreSQL 17에서 `GRANT liftoff_server TO postgres WITH SET TRUE`가 필요하다.
- 운영 검증(4단계)에서 확인한 것: 클라이언트가 `CF-Connecting-IP`를 직접 넣은 요청은 Cloudflare가 원본에 넘기기 전에 403(`error code: 1000`)으로 막는다(넣은 값이 자기 출구 IP여도 같다). 그래서 spec 완료 기준과 검증 방법을 "거절되어 원본에 닿지 않거나, 닿으면 출구 IP"로 고쳤고, 헤더 처리 자체는 단위 시험으로 본다. 토큰 유무는 `GET /apps`가 없어(405) 등록한 검증 앱의 `GET /apps/{name}`으로 401·200을 봤다. 검증용 저장소는 비공개 `sena-1212/liftoff-webhook-check`다.
- 운영 대시보드(별도 저장소)가 실제 결제 금액을 읽도록 결제 상세 내보내기용 BigQuery 데이터세트를 만든다(내보내기 켜기는 콘솔 절차로 README에 적음). 예산 금액은 그 대시보드에서 바꾸므로 Terraform은 `amount` 변경을 무시한다(처음 만들 때만 변수 값을 쓴다).
- 리뷰 반영(PR 전): 컨테이너는 GCP API를 쓰지 않으므로 Docker `DOCKER-USER`에서 메타데이터 서버(169.254.169.254)를 막고, 같은 주소가 VM의 DNS라 53번만 연다(전체 차단은 Tunnel의 DNS를 막아 운영이 약 6분 끊겼다). 규칙은 두 유닛의 `ExecStartPre` 스크립트가 잠금(`flock`) 아래 전용 체인에 매번 순서대로 다시 쓰고, 실패하면 `Restart=always`가 다시 시도한다(별도 oneshot 유닛의 `Requires=` 실패는 재시도되지 않았다). 근거: https://docs.docker.com/engine/network/packet-filtering-firewalls/, https://docs.cloud.google.com/compute/docs/metadata/overview, https://www.freedesktop.org/software/systemd/man/latest/systemd.service.html. 비밀 등록은 버전 조회가 실패하면 아무것도 더하지 않고, 이미지 갱신은 새 이미지를 VM에 받은 뒤에만 재부팅한다.
- 서버를 여러 대로 늘릴 때(증설 단위) 한 서버의 로컬 서버만 죽으면 그 서버의 Tunnel 커넥터로 간 요청은 실패할 수 있다(복제 커넥터는 origin 상태로 트래픽을 옮기지 않는다). Cloudflare의 권장은 서버별 Tunnel과 헬스 모니터를 붙인 Load Balancer다(https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/configure-tunnels/tunnel-availability/, https://developers.cloudflare.com/load-balancing/pools/). 지금은 서버 한 대라 차이가 없고, 비용·플랜 확인과 함께 증설 단위에서 정한다.
- `liftoff-infra`는 다른 저장소라 이 저장소의 check-spec 파일 대조에서는 빠진다. 그 저장소의 PR에서 따로 본다.
