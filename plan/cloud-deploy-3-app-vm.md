# cloud-deploy-3-app-vm

> 이후 바뀜: 에이전트 이미지 다이제스트는 `ops.auto.tfvars`에서 빠졌고(→ `spec/app-version-out-of-iac.md`), 출시는 SSM Run Command로 에이전트를 재시작한다. 앱 VM은 공인 IP 없이 사설 서브넷과 NAT 인스턴스를 쓴다(→ `docs/design.md` 미결 사항).

`spec/cloud-deploy-3-app-vm.md`를 구현하며 정한 것과 실측한 것이다. 사용자 앱을 AWS 시드니의 Liftoff 관리 VM 한 대에 올린다.

끝난 작업이라 결정과 실측만 남겼다. 바뀌는 파일·작업 순서·테스트는 커밋 `fb74940`의 이 파일에 있다.

## 결정·메모
- 메타데이터 차단은 홉 제한 1에 `DOCKER-USER` 규칙을 더한다. 홉 제한만으로는 연결 자체가 남아 spec 기준에 못 미친다. 2단위에서 같은 주소가 DNS여서 막혔던 문제는 AWS에서는 DNS 주소가 달라 생기지 않는다.
- kamal-proxy는 systemd가 매번 새로 만들지 않고 Docker 재시작 정책으로 같은 컨테이너를 살린다. 앱 네트워크 연결은 컨테이너에 붙어 있어, 새로 만들면 등록이 남아도 앱에 닿지 않는다.
- `liftoff-infra`는 역할(`control-plane/` Liftoff 서비스, `app-runtime/` 사용자 앱이 도는 곳) 아래에 클라우드로 나눈다. Liftoff 서버도 다른 클라우드에 올릴 수 있게 되면 클라우드 이름만으로는 어느 쪽 코드인지 구분되지 않기 때문이다. 나중에 Liftoff가 CSP API로 VM을 직접 만들면 `app-runtime/<클라우드>/`에는 VM이 빠지고 네트워크·역할·권한·레지스트리·도메인 같은 바탕만 남는다.
- AWS 루트를 GCP 루트와 나눠 앱 VM 변경이 GCP 서버 plan·apply와 섞이지 않게 한다. state는 운영팀만 읽는 기존 GCS 버킷을 다른 prefix로 쓴다.
- 재적용이 VM을 멈추지 않게 `user_data`·AMI 변경을 무시하고, 바꿀 때는 VM 교체 절차를 쓴다. 교체하면 로컬 이미지는 사라지고, 레지스트리에 있는 이미지만 다시 받을 수 있다.
- 에이전트 이미지는 AWS 안의 ECR에 두고 인스턴스 역할로 받는다(장기 자격 증명 없음).
- 앱 호스트 규칙은 `internal/deploy`에 하나만 둔다. 여러 VM 라우팅은 그 작업에서 배포 대상 구현으로 추가한다.
- 검증 앱은 다른 저장소 루트에 그대로 복사해 빌드하도록 `test/cloudverify/`에 별도 `go.mod`를 둔다. 그래서 루트 `make lint`·`go vet ./...` 대상에서 빠지므로, 같은 golangci-lint 설정으로 그 폴더에서 따로 돌린다.
- 검증 앱은 경로를 고정하고 운영팀이 넣는 값을 이름·지연·포트·B 주소로 줄였다. 헬스 경로 설정이 리뷰 지적 반복의 원인이었고 Liftoff 기본 `/up`으로 충분하다. 격리 판정은 B 양성 대조와 빌드·실행 중 결과 6개로 한다.
- 서버에 `LIFTOFF_CONTAINER_RESTART_ENABLED=true`도 켠다. 앱 컨테이너는 `unless-stopped`라 Docker 데몬이 비정상 종료되면 멈춘 채 남으므로, 요구 1의 재배포 없는 복구를 위해 Liftoff의 컨테이너 다시 시작 기능을 쓴다(Docker `live-restore`는 쓰지 않는다).
- 앱 VM은 꺼 둔 상태에서도 재적용이 VM을 바꾸지 않게 공인 IP 할당 여부를 `ignore_changes`에 넣고, 실수 삭제를 막는 종료 보호를 켠다. 비밀이 아닌 운영 값(`enable_vm`, 에이전트 이미지 다이제스트, Tunnel 토큰 회전 번호)은 커밋되는 `ops.auto.tfvars`에 두어 실행하는 사람·PC가 달라도 같은 값으로 plan한다.
- 리전은 시드니(`ap-southeast-2`)다. AWS 계정이 Google 로그인 간편 가입(프로젝트 계정)이라 AWS가 관리하는 정책으로 허용 리전이 시드니·`us-east-1`·`us-west-2`뿐이고 IAM Identity Center를 쓸 수 없다. 무료 크레딧은 한 사람에게 한 번이라 새 계정으로 옮기지 않는다. CLI 인증은 `aws login`이다. 서울이 필요해지면(늦어도 무료 플랜이 끝날 때) 유료 전환과 고급 기능 활성화 뒤 리전 변수를 바꿔 VM을 다시 만든다. 한국 사용자는 Cloudflare 서울 엣지를 거쳐 들어오고 엣지와 VM 사이 왕복만 늘어난다.
- 운영팀 접속은 Session Manager 하나다(인바운드 0건). 비상용 EC2 Instance Connect Endpoint를 잠시 두었다가 spec대로 지웠다. Session Manager의 `EOF`는 터미널 없는 실행 때문이었고, Run Command `AccessDenied`는 조직 정책(SCP)으로 추정되며 운영 절차에서 쓰지 않는다.
- 운영 실측(2026-12-15): 헬스체크를 15초 늦춘 배포 동안 1초마다 부른 82회가 모두 200이었고, 다른 앱의 컨테이너는 바뀌지 않았다.
  - 프록시 등록을 지우면 7초 뒤 복구됐다. kamal-proxy·cloudflared·에이전트·dockerd를 `kill -9`하거나 VM을 재부팅하면 각각 26초 안에 두 앱이 사고 전 커밋으로 응답했다.
  - A의 빌드와 실행 중 모두 B의 컨테이너와 메타데이터 서버에 닿지 않았고, VM 재부팅 뒤에도 같았다(VM 호스트에서는 둘 다 닿는 것을 대조로 확인했다).
