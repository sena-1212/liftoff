상위: spec/user-onboarding-2-web-release.md

# user-onboarding-2-web-release

## 바뀌는 파일
PR은 `liftoff-infra`와 `liftoff`에 하나씩이다. `liftoff-infra` 브랜치는 `origin/main`에서 만든다. 경로 앞에 `liftoff-infra/`가 없으면 `liftoff`의 파일이다.

`liftoff-infra`
- `liftoff-infra/control-plane/gcp/web.tf`(새 파일) — 버킷, 공개 읽기, 게시용 서비스 계정, `app.mainship.cloud`의 DNS와 Cloudflare 규칙
- `liftoff-infra/control-plane/gcp/cloudflare.tf` — Tunnel에 `app.mainship.cloud`의 `/api/`, 요청 수 제한 식, 브라우저 캐시 설정
- `liftoff-infra/control-plane/gcp/secrets.tf`, `liftoff-infra/control-plane/gcp/cloud-init.yaml`, `liftoff-infra/control-plane/gcp/server.tf`, `liftoff-infra/control-plane/gcp/iam.tf` — client secret과 로그인 설정 네 개
- `liftoff-infra/control-plane/gcp/variables.tf`, `liftoff-infra/control-plane/gcp/outputs.tf`, `liftoff-infra/control-plane/gcp/terraform.tfvars.example`, `liftoff-infra/control-plane/gcp/ops.auto.tfvars`
- `liftoff-infra/README.md`, `liftoff-infra/docs/` — 토큰 권한, 비밀 등록, 화면 공개와 확인 절차

`liftoff`
- `.github/scripts/upload-web.sh`(새 파일) — 빌드한 화면을 버킷에 올린다
- `.github/workflows/checks.yml` — main에서 `web-check`가 빌드 결과를 아티팩트로 남긴다
- `.github/workflows/main-ci.yml` — `publish-web` job
- `.github/workflows/web-release.yml`(새 파일) — 공개와 되돌리기
- `docs/operations.md`, `docs/design.md`
- `plan/user-onboarding-2-web-release.md`, `units/user-onboarding.md`

## 작업 순서
- [x] 1. **화면 주소 만들기.** Cloud Connector가 Tunnel 주소에서 함께 되는지 여기서 먼저 확인한다.
  - 버킷: 서울, uniform bucket-level access. `allUsers`에는 `roles/storage.legacyObjectReader`(파일 읽기만, 목록 불가)를 준다.
  - 게시용 서비스 계정: 이미지용과 따로 두고 이 버킷의 `roles/storage.objectUser`만 준다. 기존 Workload Identity 공급자를 함께 써서 main에서 돈 워크플로만 쓸 수 있다.
  - DNS: `app.mainship.cloud`를 기존 Tunnel로 보내는 프록시 CNAME. Tunnel ingress는 이 호스트의 `^/api/`만 서버로 보내고 나머지는 기존 404가 받는다.
  - Cloudflare 규칙(이 호스트이고 `/api/`로 시작하지 않는 요청):
    - URL Rewrite: 확장자가 없는 경로를 `/index.html`로 바꾼다.
    - Cloud Connector(`gcp_storage`): 버킷으로 보낸다.
  - 응답 헤더(이 호스트 전체): `Strict-Transport-Security: max-age=31536000`, `X-Content-Type-Options: nosniff`, CSP.
    - CSP: `default-src 'self'; script-src 'self' https://static.cloudflareinsights.com; style-src 'self' 'unsafe-inline'; img-src 'self' data: https://avatars.githubusercontent.com; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'`
    - 스타일만 `'unsafe-inline'`을 허용한다. astryx가 실행 중에 `<style>`을 만든다.
  - 영역의 Browser Cache TTL을 원본 헤더를 따르게(0) 한다. 기본값 4시간이면 `theme.js`와 아이콘의 `no-cache`가 덮어써진다.
  - 기존 요청 수 제한 식에 `/api/*`를 더한다.
  - 사용자가 Cloudflare API 토큰에 Transform Rules와 Cloud Connector 편집 권한을 더한다. plan을 보이고 승인받아 apply한 뒤, main `40abfcd`의 화면을 빌드해 3번 스크립트로 올리고 맨 위로 복사한다.
  - 되는지 판단: 화면 파일 응답에는 `x-goog-*` 헤더가 있고, `/api/me`는 그 헤더 없이 Cloudflare의 Tunnel 오류(530, 1033)여야 한다.
  - **안 되면** 같은 주소에 Cloudflare Worker를 두어 경로 변경, 버킷 읽기, 헤더를 맡긴다. `/api/*`는 Worker가 없는 route로 뺀다. 이 경우 이 plan을 먼저 고치고 알린 뒤 진행한다.
  - 파일: `liftoff-infra/control-plane/gcp/web.tf`, `liftoff-infra/control-plane/gcp/cloudflare.tf`, `liftoff-infra/control-plane/gcp/variables.tf`, `liftoff-infra/control-plane/gcp/outputs.tf`
  - 확인: `terraform validate`, `tflint`. 서버 VM이 꺼진 채로 `curl`: `/`와 `/admin/users`는 200과 화면, 없는 JS는 4xx, `/api/me`는 위의 Tunnel 오류, 헤더·캐시·압축·Content-Type, 버킷 목록 거절
- [x] 2. **운영 서버의 로그인 설정.**
  - 사용자가 운영용 GitHub App을 만든다(완료 주소 `https://app.mainship.cloud/api/auth/github/callback` 하나, 나머지는 `docs/operations.md`와 같다).
  - Secret Manager에 `liftoff-github-client-secret`을 더한다. Terraform은 이름만 만들고 값은 사용자가 기존 `add_once` 절차로 넣어 state에 남지 않게 한다.
  - 서버 유닛은 client secret을 기존 `secrets.sh`로 읽고, `LIFTOFF_WEB_URL`·`LIFTOFF_GITHUB_CLIENT_ID`·`LIFTOFF_ADMIN_GITHUB_IDS`는 환경 변수로 받는다. Client ID와 관리자 ID는 `terraform.tfvars`에 두고 `server_image_digest`처럼 `enable_server = true`인데 비어 있으면 plan에서 멈춘다.
  - 이 변경은 1번을 apply하고 GitHub App을 만든 뒤에 적용한다.
  - 파일: `liftoff-infra/control-plane/gcp/secrets.tf`, `liftoff-infra/control-plane/gcp/cloud-init.yaml`, `liftoff-infra/control-plane/gcp/server.tf`, `liftoff-infra/control-plane/gcp/iam.tf`, `liftoff-infra/control-plane/gcp/variables.tf`, `liftoff-infra/control-plane/gcp/terraform.tfvars.example`
  - 확인: `terraform validate`, plan에 의도한 변경만 있고 비밀값이 없음
- [x] 3. **main-ci가 화면을 올린다.**
  - `web-check`가 main에서 만든 `web/dist`를 아티팩트로 남기고, `publish-web`이 그것을 올린다. 검사한 결과물을 그대로 쓰고 다시 빌드하지 않는다.
  - `publish-web`은 기존 `publish`와 같은 조건(`checks` 성공, main)과 인증 방식을 쓴다. `main-ci-ok`는 화면까지 올라가야 성공이다.
  - `upload-web.sh <dist> <버킷> <커밋>`: `assets/`는 `public, max-age=31536000, immutable`로 없는 파일만 올린다. 나머지는 `version.txt`(커밋 SHA)와 함께 `releases/<커밋>/`에 `no-cache`로 올리고 `index.html`을 마지막에 올린다.
  - 파일: `.github/scripts/upload-web.sh`, `.github/workflows/checks.yml`, `.github/workflows/main-ci.yml`
  - 확인: `actionlint`, `shellcheck`, 1번에서 이 스크립트로 올린 화면이 열림
- [x] 4. **공개와 되돌리기.**
  - `web-release`는 `workflow_dispatch`로 커밋 SHA(40자리)를 받고 main에서만 돈다. `concurrency`로 한 번에 하나만 실행하고 진행 중인 실행은 취소하지 않는다.
  - 순서: `releases/<커밋>/index.html`이 있는지 확인(없으면 실패) → `index.html`을 뺀 파일 복사 → `index.html` 복사 → 공개 주소의 `version.txt`가 고른 커밋과 같은지 확인.
  - 파일: `.github/workflows/web-release.yml`
  - 확인: `actionlint`. 실제 실행은 6번에서 한다(기본 브랜치에 있어야 실행할 수 있다)
- [x] 5. **문서와 리뷰.**
  - `docs/operations.md`: 화면 공개와 되돌리기, 순서(새 API가 필요한 화면은 서버를 먼저 갱신하고, 되돌릴 때는 화면을 먼저 되돌린다), 실행 뒤 `version.txt` 확인(기다리던 실행은 새 실행이 들어오면 취소된다). `docs/design.md`: 화면 파일은 서버를 거치지 않고 GCS에서 준다는 결정.
  - `liftoff-infra/docs/`: 토큰 권한, 비밀과 Actions 비밀 등록, 확인 명령.
  - 새 컨텍스트에서 두 PR의 코드 리뷰를 받는다.
  - 파일: `docs/operations.md`, `docs/design.md`, `liftoff-infra/README.md`, `liftoff-infra/docs/`
  - 확인: 두 PR의 CI
- [x] 6. **운영 적용과 실제 확인.** apply, VM 켜기, 머지는 각각 사용자 승인을 받는다.
  1. Actions 비밀 두 개(1번에서 만든 게시용 서비스 계정과 버킷)를 등록하고 `liftoff` PR을 머지한다. main-ci가 화면과 서버 이미지를 올린다.
  2. 2번 설정과 새 서버 이미지를 적용한다. VM은 아직 꺼 둔다. 이어서 client secret 값을 `add_once`로 등록한다(값이 없으면 서버가 시작하지 않는다).
  3. Cloud SQL → 서버 VM 순서로 켠다. 서버가 시작하면서 DB 마이그레이션 0012를 적용한다. 정상 동작을 확인하고 `liftoff-infra` PR을 머지한다.
  4. `web-release`로 새 커밋 공개 → `40abfcd`로 되돌리기 → 다시 공개. 없는 커밋은 실패하는지 본다.
  5. 아래 시험을 마치고 `production`·`previous` 이미지 태그를 옮긴 뒤, 켠 것을 다시 끄고 단위를 완료로 바꾼다.
  - 파일: `liftoff-infra/control-plane/gcp/ops.auto.tfvars`, `plan/user-onboarding-2-web-release.md`, `units/user-onboarding.md`
  - 확인: 아래 표 전체(`결정·메모`의 남은 확인 세 가지는 빼고), `check-spec`

## 테스트
| 완료 기준 | 확인 방법 |
|---|---|
| 가입 → 대기 → 승인 → 첫 화면 → 취소 → 로그아웃 | 브라우저에서 GitHub 계정 두 개 |
| 화면 직접 열기, 없는 JS, 캐시, 압축, 보안 헤더 | 공개 주소에 `curl`. HSTS는 `api.mainship.cloud` 응답에 없음 |
| 로그인과 `/api/` 응답은 캐시 안 됨 | `/api/me`와 `/api/auth/github/login`을 두 번씩 `curl`: `Cache-Control: no-store`, `cf-cache-status`가 `HIT`가 아님 |
| `/apps`·`/webhooks/github`·`/agent/v1/poll`이 서버에 안 닿음 | `curl`로 보낸 요청이 서버 로그에 없음. `api.mainship.cloud`의 `/healthz`와 앱 조회는 그대로 200 |
| 실패한 커밋은 안 올라감, 올린 것만으로 공개가 안 바뀜 | `publish-web`의 조건, main-ci 뒤에도 `version.txt`가 그대로 |
| 공개, 되돌리기, 없는 커밋, 한 번에 하나 | `web-release` 실행 기록과 `version.txt` |
| 열린 탭에서 `Users` 열림 | 공개 전에 연 탭에서 누름, 이전 커밋의 `assets/` 파일이 모두 200 |
| CSP 위반 없음 | 네 화면에서 브라우저 콘솔 |
| 서버가 멈춰도 화면과 안내가 나옴 | 서버 VM을 끈 뒤 브라우저 |
| 쓰기 권한, 목록 비공개 | 버킷 IAM 조회, 로그인하지 않은 목록 요청 |
| client secret이 남지 않음 | state와 서버·Actions 로그에서 값을 화면에 찍지 않고 비교, `gitleaks` |
| `/api/` 요청 수 제한 | 10초 안에 100회는 429 없음, 300회는 429. `/apps`도 같은 방법 |

## 결정·메모
버킷 구성:
```
assets/…               이름에 해시가 든 파일. 모든 커밋이 함께 쓰고 지우지 않는다
releases/<커밋>/…       그 커밋의 index.html, theme.js, 아이콘, version.txt
index.html, theme.js…  지금 공개 중인 화면. releases/<커밋>/에서 복사한 것
```
main-ci는 `assets/`와 `releases/<커밋>/`에만 올린다. 공개는 `releases/<커밋>/`을 맨 위로 복사하는 일이고, 이전 커밋을 복사하면 되돌리기다.

- Cloud Connector는 Tunnel 주소에서도 된다(2026-12-17 확인). 화면 파일은 GCS에서, `/api/`는 Tunnel에서 답해 Worker는 쓰지 않는다.
- 방문 통계는 Cloudflare Web Analytics로 본다(사용자 결정). Cloudflare가 HTML에 넣는 스크립트의 주소를 CSP에 허용한다.
- 운영 서버는 `40abfcd` 이미지로 적용했다. 이 단위의 `liftoff` PR은 서버 코드를 바꾸지 않았고, 그 커밋의 이미지는 에이전트 이미지의 새 취약점 때문에 게시되지 않았다.
- 맨 위 파일은 몇 초에 걸쳐 바뀐다. `index.html`이 가리키는 `assets/` 파일은 이미 모두 올라가 있어 그 사이에 열어도 깨지지 않는다.
- 공개 중간에 실패하면 워크플로가 실패로 끝난다. 같은 커밋으로 다시 실행하면 된다.
- `/apps` 같은 경로를 공개 주소에서 열면 404가 아니라 화면이 열린다. 서버에는 닿지 않는다.
- 목록 권한이 없어 없는 파일은 404 대신 403일 수 있다.
- 버킷 파일은 GCS 주소로도 읽힌다. 공개 저장소의 빌드 결과라 비밀이 없다.
- CSP는 Cloudflare 규칙에 있어, 화면이 새 외부 주소를 쓰면 `liftoff-infra`도 바꿔야 한다.
- 새 테이블만 더하므로 서버를 이전 이미지로 되돌려도 DB는 호환된다. 이전 이미지는 새 로그인 설정을 쓰지 않는다.
- 추가 비용은 GCS 저장과 전송뿐이고 지금 크기(몇 MB)에서는 거의 없다.
- 실제 프로젝트 ID, 버킷 이름, Client ID는 저장소 파일에 쓰지 않는다. 버킷 이름은 프로젝트 ID로 만든다.
- 구현은 Opus 5.5 별도 세션에 맡기고, 리뷰는 작성자와 다른 새 세션이 한다. 클라우드 적용은 이 세션에서 한다.

남은 확인(2026-12-17). 1·2는 다음에 운영 서버를 켤 때 새 이미지를 올리기 전에, 3은 다음에 바뀐 화면을 공개할 때 본다. 하나라도 실패하면 이 단위를 `진행`으로 되돌린다.
1. 승인이 취소된 계정이 운영 주소에서 취소 화면을 본다. 승인 취소 요청은 성공했지만 그 뒤 그 계정으로 로그인하지 않았다. 로컬에서는 1단위 때 실제 계정으로 확인했다.
2. `api.mainship.cloud`에서 운영자 토큰을 넣은 앱 조회가 200이다. `/healthz` 200과 토큰 없는 조회의 401만 확인했다.
3. 공개하기 전에 관리자로 연 탭에서, `Users`를 누르지 않은 채 바뀐 화면을 공개한 뒤 눌러도 열린다. 시험한 두 커밋은 화면 파일이 같아 구분되지 않았다. 이전 파일이 모두 200인 것은 확인했다.
