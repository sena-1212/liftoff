상위: `spec/two-servers-2-load-balancer.md`

# two-servers-2-load-balancer

## 작업 순서
- [x] 1. liftoff PR: 출시 스크립트
- [ ] 2. infra PR: 로드 밸런서와 새 서버를 옛 VM 옆에 띄우고 시험용 주소로 확인
- [ ] 3. infra PR: 운영 주소 옮기기
- [ ] 4. infra PR: 옛 VM과 Tunnel 삭제, liftoff PR: 문서

## 결정·메모
- 로드 밸런서에 든 서버부터 출시하고 옛 VM은 마지막에 한다 — 주소를 옮기기 전에는 요청을 받지 않는 쪽에서 나쁜 버전이 먼저 걸리고, 옮긴 뒤에는 한 대씩 바꾸므로 끊기지 않는다 — 틀렸을 때 비용: 없음(어느 쪽이 실패해도 나머지는 그대로다).
- 로드 밸런서에 든 VM인지는 GCP가 그룹의 VM에 붙이는 `created-by`와 연결된 그룹을 대조해 정한다 — 로드 밸런서의 상태 목록에는 막 만들어진 VM이 빠질 수 있다 — 틀렸을 때 비용: 그룹의 VM을 옛 VM처럼 확인 없이 재시작한다.
- 출시를 시작할 때 로드 밸런서의 상태를 읽지 못하면 아무것도 바꾸기 전에 실패한다 — 모두 비정상으로 보면 첫 서버를 이유 없이 재시작한다 — 틀렸을 때 비용: GCP 조회가 막힌 동안에는 롤백도 못 한다(이때는 SSH도 대개 되지 않는다).
- 재시작한 서버가 로드 밸런서에서 정상이 되기를 2분 기다린다 — 상태 확인 간격이 5초라 보통 10초 안에 끝난다 — 틀렸을 때 비용: 실패한 출시가 2분 늦게 끝난다.

### 확인한 결과
- 1단계: `make test PKG=./test/release/` `ok`(기준 8의 각 경우와 1단위의 시험 5개), `make lint` `0 issues.`
- 1단계에서 일부러 망가뜨린 2건: 로드 밸런서를 기다리지 않는 것은 `TestReleaseStopsWithoutLoadBalancerHealth`가, 서버 수를 켜진 VM으로 세는 것은 `TestLastHealthyServerInLoadBalancerIsNotRestarted`가 잡았다.
- 실제 `gcloud`(읽기만): 지금은 백엔드 서비스가 없고, 지금 서버 VM은 로드 밸런서에 들지 않은 VM으로 읽힌다. `get-health`의 실제 출력과 출시 계정의 권한은 2단계에서 확인한다.
