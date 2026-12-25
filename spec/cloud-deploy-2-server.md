상위: intent/cloud-deploy.md

# cloud-deploy-2-server

> 이후 바뀜: 서버는 두 대이고, 서버로 가는 요청은 Tunnel 대신 GCP 로드 밸런서로 받는다(→ `intent/two-servers.md`).

## 요구
1. Liftoff 서버 한 대가 GCP 서울 리전의 e2-small VM에서 이 저장소 Dockerfile의 `server` 타깃 이미지로 상시 실행된다. 서버 프로세스가 비정상 종료되거나 VM이 재시작되면 사람 손 없이 다시 실행된다.
2. DB는 Cloud SQL for PostgreSQL 17 Enterprise edition이다. 서버는 연결 풀러 없이 Cloud SQL 인스턴스에 직접 연결한다. 인스턴스는 공개 IP 없이 VPC 안에서만 닿고, 자동 백업을 켠다. 빈 DB의 스키마는 지금처럼 서버가 시작할 때 마이그레이션으로 만든다.
3. 서비스 주소는 `https://api.mainship.cloud`다. DNS는 Cloudflare 무료 플랜이 맡고, 요청은 Cloudflare 프록시를 거친다. HTTP 요청은 HTTPS로 넘기고, Cloudflare와 원본 사이도 암호화한다.
4. 원본(VM)은 운영 계정의 Cloudflare 영역을 거친 요청만 처리하고, 인터넷에서 직접 오거나 다른 Cloudflare 계정을 거친 요청은 처리하지 않는다. 인터넷에서 VM에 직접 웹·SSH로 연결할 수 없고, 운영팀은 IAP를 거쳐 VM에 접속한다.
5. Cloudflare에 같은 IP의 요청 수를 제한하는 규칙을 하나 둔다. GitHub 웹훅, 토큰 API 호출, 에이전트 요청(머신마다 0.5초에 한 번 poll)이 걸리지 않게 대상 경로와 임계값을 정한다.
6. 서버는 실제 클라이언트 IP를 읽을 헤더 이름을 설정(`LIFTOFF_CLIENT_IP_HEADER`)으로 받는다. 설정했고 그 헤더 값이 IP 하나면 요청 로그의 `client_ip`에 그 값을 쓴다. 헤더가 없거나, 비었거나, IP가 아니거나, 여러 값이면 연결한 쪽의 IP를 쓴다. 설정하지 않으면 지금처럼 연결한 쪽의 IP를 쓴다. 운영에서는 원본이 운영 계정의 Cloudflare 경로로 온 요청만 받으므로 `CF-Connecting-IP`로 설정한다.
7. 운영 비밀값(DB 비밀번호가 든 연결 주소, 웹훅 시크릿, 운영 토큰, Tunnel 토큰 또는 원본 인증서 개인 키)은 Secret Manager에 두고, VM의 실행 환경이 서버에 필요한 값을 서버의 기존 환경 변수로 넘긴다. 실제 값은 두 저장소(`liftoff`, `liftoff-infra`)의 파일과 git 이력에 없다. Terraform state 버킷은 공개 접근을 막고 운영팀만 읽는다.
8. GCP와 Cloudflare 자원은 비공개 저장소 `sena-1212/liftoff-infra`의 Terraform으로 만들고, state는 GCS 버킷에 둔다. state 버킷 생성, 비밀값 등록, 서버 이미지 올리기처럼 Terraform 밖에서 하는 일은 그 저장소의 README에 순서대로 적는다(값은 적지 않는다).
9. 운영팀은 VM에 접속하지 않고 Cloud Logging에서 서버 로그를 본다.
10. GCP 결제 계정에 이 프로젝트를 대상으로 운영팀이 정한 금액의 예산을 두고, 50·90·100%에 이르면 운영팀에게 메일로 알린다. 무료 크레딧으로 비용이 0으로 보이지 않도록 크레딧을 빼기 전 금액으로 계산한다.
11. 서버는 요청 하나의 헤더와 본문을 읽는 시간에 상한을 둔다. 본문을 느리게 보내는 클라이언트가 인증 전에 연결을 오래 붙잡지 못하게 한다.

## 범위 밖
- 서버 두 대 이상 운영(이중화)과 로드 밸런서. 코드가 여러 대를 지원하는 것은 지금처럼 유지한다.
- 이미지 저장소 자동 게시와 서버 자동 갱신(cloud-deploy-6). 이 단위에서는 이미지를 운영팀이 직접 올린다.
- 에이전트와 에이전트 토큰 발급, 사용자 앱 VM, 앱 주소와 인증서(cloud-deploy-3).
- 서버 코드 안의 요청 수 제한. 요청 폭주는 Cloudflare가 막는다.
- GCP L7 로드 밸런서와 Cloud Armor(유료).
- 크레딧 사용 계획과 예산 금액 결정(운영팀이 직접 한다), 예산 초과 시 자원 자동 중지.
- 가용성 알림(업타임 체크·페이징). 출시 준비 작업에서 정한다.

## 완료 기준
- 서울 리전에 e2-small 서버 VM이 한 대이고, 그 VM에서 `server` 타깃 이미지의 컨테이너가 실행 중이다.
- Cloud SQL 인스턴스는 PostgreSQL 17 Enterprise edition이고, 공개 IP가 없고, 자동 백업이 켜져 있다. 실행 중인 서버의 DB 연결 주소는 풀러가 아니라 그 인스턴스를 가리킨다(비밀번호는 출력하지 않고 확인한다).
- 빈 Cloud SQL에서 서버를 처음 시작하면 서버가 스키마를 만들고 `https://api.mainship.cloud/healthz`에 200으로 답한다. `http://api.mainship.cloud/healthz`는 HTTPS로 넘어간다.
- Cloudflare에서 원본까지의 구간이 암호화되어 있고(Tunnel 또는 Full (strict)), 운영 계정의 Cloudflare 경로가 아닌 요청은 원본이 처리하지 않는다. VM의 공인 IPv4·IPv6 주소가 있으면 외부에서 그 주소의 80·443·8080·22로 직접 연결되지 않는다.
- 운영팀은 IAP를 거쳐 VM에 SSH로 접속할 수 있다.
- 운영 토큰 없이 `GET https://api.mainship.cloud/apps/<이름>`을 부르면 401이고, 토큰을 붙이면 등록한 앱 정보가 나온다.
- 검증용 GitHub 저장소에 `https://api.mainship.cloud/webhooks/github`, content type `application/json`, 운영 웹훅 시크릿으로 push 웹훅을 설정하고 토큰 API로 그 저장소를 등록한다. 등록 브랜치에 새 커밋을 push하면 그 전달의 GitHub 기록이 202이고, 토큰 API의 배포 이력에 같은 전체 SHA의 기록이 있다.
- VM 재시작과 서버 프로세스 비정상 종료를 각각 시험해, 사람 손 없이 5분 안에 공개 `/healthz`가 다시 200이다.
- 웹훅·토큰 API 호출의 요청 로그가 Cloud Logging에 있다. 공인 출구 IP를 아는 단말에서 IPv4로 호출한 요청 로그의 `client_ip`는 단말의 출구 IP다. 임의의 `CF-Connecting-IP` 값을 넣어 호출하면 Cloudflare가 그 요청을 거절해 원본에 닿지 않거나, 닿으면 그 요청 로그의 `client_ip`는 넣은 값이 아니라 단말의 출구 IP다. 로그에 운영 토큰·웹훅 시크릿·DB 비밀번호 값이 없다.
- `LIFTOFF_CLIENT_IP_HEADER`를 설정하지 않으면 그 헤더를 보내도 `client_ip`는 연결한 쪽의 IP다. 설정했고 헤더 값이 IP 하나면 `client_ip`는 그 값이다. 설정했는데 헤더가 없거나, 비었거나, IP가 아니거나, 여러 값이면 연결한 쪽의 IP다.
- 본문을 읽기 상한보다 느리게 보내는 웹훅 요청은 상한의 두 배 안에 끊기고 배포 기록이 남지 않는다. 같은 상한에서 정상 속도로 보낸 웹훅은 202다. 운영에서 읽기 상한보다 오래 쉰 뒤의 토큰 API 조회와 웹훅도 그대로 처리된다.
- Cloudflare에 요청 수 제한 규칙이 켜져 있다. 한 IP로 규칙 대상 경로에 10초 안에 임계값만큼 보내면 429가 없고, 3배를 보내면 429가 하나 이상이다. 10초 뒤 같은 IP에서 토큰을 붙인 앱 조회는 200이다.
- 두 저장소의 파일과 git 이력에 비밀값이 없고, state 버킷은 운영팀 말고는 읽을 수 없다.
- `liftoff-infra`에서 `terraform apply` 뒤 `terraform plan`이 바뀔 것이 없다고 답한다. README에 Terraform 밖에서 하는 일(최소한 state 버킷 생성, Secret Manager 비밀값 등록, 서버 이미지 올리기)이 실행 순서대로 있고 실제 값은 없다.
- 결제 계정에 이 프로젝트를 대상으로 한 예산이 있고, 크레딧을 빼기 전 금액에 50·90·100% 기준이 걸려 있으며, 알림을 받는 곳에 운영팀이 들어 있다.

## 검증 방법
- 서버·DB 구성: `gcloud compute instances list`로 VM 수·종류·리전을, VM에서 실행 중인 컨테이너 이미지를 확인한다. `gcloud sql instances describe`로 버전·edition·공개 IP·백업을 확인한다. 실행 중인 서버 컨테이너의 DB 연결 주소에서 호스트·포트만 뽑아 그 인스턴스의 접속 주소와 비교한다(값 전체는 출력하지 않는다).
- 첫 시작: 빈 DB에 서버를 띄운 직후 `/healthz` 200과 스키마 생성(마이그레이션 기록 테이블)을 확인한다.
- HTTPS·인증·웹훅: `curl`로 healthz·HTTP 리다이렉트·토큰 유무를 확인하고, 검증용 저장소에 push한 뒤 GitHub 웹훅 Recent Deliveries의 응답 코드와 토큰 API 배포 이력의 SHA를 비교한다.
- 원본 보호: Cloudflare SSL/TLS 모드나 Tunnel 설정을 확인하고, `gcloud compute firewall-rules list`로 VM에 걸리는 인바운드 규칙을 본다. 공인 주소가 있으면 외부에서 `curl`·`nc`로 각 포트에 연결해 본다. 공개 원본에 원본 인증을 쓰면 방화벽을 통과해 원본 인증 지점에 닿는 경로에서 계정 전용 인증 없이 요청해 거부되는지 본다. IAP 접속은 `gcloud compute ssh --tunnel-through-iap`로 확인한다.
- 자동 복구: VM 재시작과, VM에서 서버 프로세스에 SIGKILL을 보내는 비정상 종료 뒤 공개 `/healthz`를 반복 호출해 5분 안에 200으로 돌아오는지 확인한다.
- 클라이언트 IP: 헤더 미설정·설정 후 헤더 없음·빈 값·잘못된 값·여러 값·정상 값의 `client_ip`를 확인하는 단위 시험(`make test PKG=./internal/api/`). 운영에서는 출구 IP를 아는 단말에서 IPv4로 호출하고 응답의 `X-Request-Id`로 Cloud Logging에서 그 요청을 찾아 `client_ip`와 비밀값 부재를 확인한다. 임의의 `CF-Connecting-IP`를 넣은 호출은 Cloudflare 응답 코드를 보고, 원본까지 왔으면 같은 방법으로 `client_ip`를 확인한다.
- 읽기 상한: 짧은 상한을 준 서버에 서명된 웹훅 본문을 상한보다 느리게 보내 연결이 끊기고 배포 기록이 없는지, 같은 상한에서 정상 속도의 웹훅은 202인지, 서버 설정에 상한이 들어 있는지 확인하는 시험(`make test PKG=./cmd/liftoff-server/`). 운영에서는 상한보다 오래 쉰 뒤 토큰을 붙인 앱 조회 200과 웹훅 202를 확인한다.
- 요청 수 제한: 한 IP로 규칙 대상 경로에 10초 안에 임계값만큼, 그리고 3배를 보내 429 유무를 보고, 10초 뒤 토큰을 붙인 앱 조회 200을 확인한다.
- 비밀값: 두 저장소를 `gitleaks`로 git 이력까지 검사하고, state 버킷의 IAM과 공개 접근 방지 설정을 확인한다.
- Terraform: `terraform plan`의 "No changes"와 README 내용을 확인한다.
- 예산: `gcloud billing budgets describe`로 대상 프로젝트·예산액·크레딧 처리·기준 비율을 확인하고, 연결된 메일 알림 채널의 주소나 기본 수신 역할(결제 관리자 등)의 구성원에 운영팀이 들어 있는지 확인한다.
