# Liftoff

이 AGENTS.md에는 코드에서 알 수 없는 것만 적고, 파일은 50줄 미만으로 유지한다.

## 주의할 점
- 제품 목표는 README.md, 프로젝트 공통 설계 결정과 제약은 docs/design.md에서 확인한다.
- 기능을 추가하거나 바꾸는 작업에는 intent/<이름>.md, spec/<이름>.md, plan/<이름>.md를 쓴다. 승인된 intent와 같은 범위로 spec을 쓰고, 승인된 spec으로 plan을 작성한 뒤 구현한다. 기능과 무관한 작업(로깅 등)은 이 문서 없이 바로 구현한다.
- 같은 Liftoff 서버 코드를 여러 인스턴스로 실행해도 앱별 배포 순서·상태·배치 정보가 일치해야 한다.
- 빌드 구현과 배포 대상 구현은 배포 흐름을 수정하지 않고 각각 교체할 수 있게 한다.
- `make test`의 DB 테스트에는 `make dev-up`으로 띄운 PostgreSQL이, `make e2e`에는 그 PostgreSQL과 kamal-proxy, Docker 소켓 접근이 필요하다. 두 명령 모두 Go 캐시에 쓸 수 있어야 한다. 이 조건이 안 되는 환경(샌드박스 등)에서는 실패한다. `make e2e`는 공용 PostgreSQL과 kamal-proxy(`liftoff-dev-proxy`)를 함께 쓰므로 한 번에 하나만 돌린다.
