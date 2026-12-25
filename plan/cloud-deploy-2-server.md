# cloud-deploy-2-server

> 이후 바뀜: 서버는 두 대이고, 원본 보호는 Tunnel 대신 로드 밸런서와 클라이언트 인증서로 한다(→ `spec/two-servers-2-load-balancer.md`).

`spec/cloud-deploy-2-server.md`를 구현하며 정한 것과 실측한 것이다. 지금 서버 한 대와 작은 DB는 비용 때문이고, 서버를 여러 대로 늘릴 때 다시 만들지 않고 이어 갈 수 있는 방식을 골랐다.

끝난 작업이라 결정과 실측만 남겼다. 바뀌는 파일·작업 순서·테스트는 커밋 `fb74940`의 이 파일에 있다.

## 결정·메모
- 원본 보호는 Cloudflare Tunnel로 한다. 인바운드 포트와 외부 IP 없이 인터넷 직접 연결과 다른 Cloudflare 계정 경로가 함께 막힌다(AOP는 Tunnel과 함께 못 쓰고 공개 포트가 필요하다). 서버를 늘릴 때의 구성은 정하지 않았다(`docs/design.md`의 미결 사항). 영역의 SSL 모드는 바꾸지 않는다(Tunnel 구간은 따로 암호화된다).
- Always Use HTTPS와 최소 TLS 1.2는 영역 전체 설정이다. HTTPS 전용은 Render·Vercel 같은 서비스의 일반 정책이라 공통 정책으로 둔다.
- VM은 외부 IP 대신 Cloud NAT로 밖에 나가고, Google API는 Private Google Access로 닿는다(직접 연결 불가를 구성으로 보장).
- VM은 Container-Optimized OS+cloud-init+systemd로 한다(Google이 container startup agent 종료 뒤 안내하는 경로, Docker·로그 수집 내장, 서버를 늘려도 같은 VM 구성을 쓴다). 재시작은 Docker 재시작 정책이 아니라 systemd가 맡아, 재부팅 때 Docker가 되살린 컨테이너와 유닛이 이름으로 부딪히지 않는다.
- 첫 apply, VM 켜기, 서버 시작을 한 Terraform 루트에서 `enable_server`·`db_ready`로 나눈다. 이미지·비밀·DB 역할이 생기기 전에 서버가 뜨지 않게 하려는 것이고, 환경·모듈 분리는 환경이 둘이 될 때 한다.
- 비밀값은 저장소·이미지·VM 메타데이터에 없고, 유닛별로 필요한 값만 root 전용 tmpfs의 env 파일로 넘긴다. Docker는 넘겨받은 환경 변수를 VM 디스크의 컨테이너 구성에 보관하므로(일반 컨테이너 운영 수준) 검증·로그에 컨테이너 환경 전체를 찍지 않는다.
- DB URL(비밀번호 포함)·웹훅 시크릿·운영 토큰 3개는 Terraform 밖에서 등록해 state에 남지 않는다. Tunnel 토큰은 data source로 읽어 write-only 인수로 넘기며, data source 값은 state에 남는다(spec 요구 7: state 버킷은 운영팀만 읽는다).
- 서버의 DB 계정은 `cloudsqlsuperuser`가 아니라 DB `liftoff`의 소유자인 일반 역할이다. Cloud SQL에서 gcloud로 만든 사용자는 기본으로 `cloudsqlsuperuser`를 받으므로 역할은 `psql`로 만든다.
- 요청 수 제한은 `/apps`와 `/apps/*`(토큰 API 경로)에만 건다. 웹훅은 GitHub의 공유 송신 IP에서 여러 저장소 요청이 몰리고 429로 실패하면 자동 재전송되지 않으므로 빼고(서명 검사가 막는다), 에이전트 poll(머신마다 10초 20회)도 뺀다. Free는 호스트를 고를 수 없어 같은 영역의 다른 호스트도 경로가 같으면 센다. `eq`·`wildcard`는 Free에서 쓸 수 있다(`matches`만 Business 이상).
- Cloud SQL은 Enterprise edition을 명시한다(PostgreSQL 16 이상의 기본은 Enterprise Plus라 공유 코어 머신이 없다). 예상 비용(서울, 월): e2-small 약 $16, `db-f1-micro`와 저장소 약 $12, Cloud NAT(게이트웨이와 공인 IPv4) 약 $4.7과 처리량, 나머지 무료 사용량 안. 합계 약 $33.
- 요청 읽기 상한(20초)은 서버 전체에 둔다. GitHub가 웹훅 응답을 기다리는 10초보다 여유가 있다. 웹훅은 서명 검사 전에 본문을 최대 25 MiB까지 읽고, Cloudflare는 업로드 본문을 다 받은 뒤가 아니라 흘려 넘기고(https://github.com/cloudflare/cloudflared/issues/1485#issuecomment-3448774715) `cloudflared`도 QUIC 스트림을 그대로 요청 본문으로 넘기므로(`connection/quic_connection.go`) 느린 본문이 원본까지 올 수 있다. 원본까지의 지연은 실측하지 않았고, 상한은 그와 무관하게 인증 전 읽기를 유한하게 하려고 둔다. 다른 경로는 본문이 1 MiB 이하이고 에이전트 poll은 바로 답하는 짧은 요청이라 서버 전체 상한에 걸리지 않는다.
- state 버킷은 만든 뒤 프로젝트 Editor·Viewer 편의 바인딩을 빼 프로젝트 Owner만 읽게 한다. Compute API를 켜면 기본 서비스 계정 등이 Editor를 받기 때문이다.
- `db-f1-micro`는 Google이 개발·테스트용으로 안내하고 Cloud SQL SLA에서 빠지는 공유 코어 등급이다. 비용 때문에 지금 쓰고, 사용자가 늘면 전용 코어 등급으로 `db_tier` 변수만 바꾼다.
- Container-Optimized OS에서 알아낸 것: `/etc`가 재부팅 때 지워져 systemd `enable`이 남지 않으므로 cloud-init이 부팅마다 유닛을 쓰고 시작한다. `jq`가 없다. sudo가 `use_pty`로 실행 중 터미널 입력을 가져가 비밀번호가 잘리므로, 관리자 비밀번호는 `sudo docker run` 전에 읽는다.
- PostgreSQL 17에서 역할을 DB 소유자로 바꾸려면 `GRANT liftoff_server TO postgres WITH SET TRUE`가 필요하다.
- 클라이언트가 `CF-Connecting-IP`를 직접 넣은 요청은 Cloudflare가 원본에 넘기기 전에 403(`error code: 1000`)으로 막는다(넣은 값이 자기 출구 IP여도 같다). 그래서 spec의 기준을 "거절되어 원본에 닿지 않거나, 닿으면 출구 IP"로 두고, 헤더 처리 자체는 단위 시험으로 본다.
- 운영 대시보드(별도 저장소)가 실제 결제 금액을 읽도록 결제 상세 내보내기용 BigQuery 데이터세트를 만든다(내보내기 켜기는 콘솔 절차로 README에 적음). 예산 금액은 그 대시보드에서 바꾸므로 Terraform은 `amount` 변경을 무시한다(처음 만들 때만 변수 값을 쓴다).
- 컨테이너는 GCP API를 쓰지 않으므로 Docker `DOCKER-USER`에서 메타데이터 서버(169.254.169.254)를 막고, 같은 주소가 VM의 DNS라 53번만 연다(전체 차단은 Tunnel의 DNS를 막아 운영이 약 6분 끊겼다). 규칙은 두 유닛의 `ExecStartPre` 스크립트가 잠금(`flock`) 아래 전용 체인에 매번 순서대로 다시 쓰고, 실패하면 `Restart=always`가 다시 시도한다(별도 oneshot 유닛의 `Requires=` 실패는 재시도되지 않았다).
