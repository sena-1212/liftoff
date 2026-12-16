# cloud-deploy-6-image-release

## Context
상위 spec: `spec/cloud-deploy-6-image-release.md`(승인됨, 커밋 1a948fc).

지금은 운영자가 자기 컴퓨터에서 이미지를 빌드해 올린다. main-ci는 이미지를 빌드·스캔만 하고 버리므로, 운영 이미지가 스캔한 이미지라는 보장이 없다. PR Review가 `GITHUB_TOKEN`으로 자동 머지한 커밋(#20, #21)은 main-ci가 아예 돌지 않았다. 스캔한 이미지를 main-ci가 그대로 게시하게 하고, 운영자는 게시된 다이제스트로 갱신한다.

흐름: 이미지 job이 빌드·스캔 → 이미지를 파일로 넘김 → 검사와 두 스캔이 모두 통과하면 게시 job이 그 파일을 그대로 push → 운영자가 다이제스트를 `liftoff-infra`에 적고 apply → 서버 재부팅, 에이전트 재시작.

`liftoff` PR 하나, `liftoff-infra` PR 하나로 구현한다. 운영에 적용한 다이제스트와 완료 기록만 뒤에 따로 커밋한다(3·5단위와 같다).

## 바뀌는 파일
`liftoff`
- `.github/workflows/main-ci.yml` — 이미지 파일 넘기기, `publish` job, `main-ci-ok`의 `needs`
- `.github/actions/image/action.yml` — 스캔을 통과한 이미지를 `docker save`로 파일에 남김
- `.github/scripts/publish-image.sh` — 이미지 파일 하나를 태그 하나로 게시. 이미 있으면 건너뜀
- `.github/workflows/main-ci-after-merge.yml` — 새 파일. 자동 머지 뒤 main-ci 실행
- `.github/pr-review/config.json` — 게시 스크립트를 바꾸는 PR은 자동 머지하지 않음(`sensitive_paths`)
- `.github/workflows/pr-ci.yml` — `main-ci-ok`와 같다는 주석만 고침
- `Dockerfile`, `.trivyignore.yaml` — 에이전트 베이스 이미지의 docker CLI를 29.10.2로 올리고 buildx 취약점을 기한부로 제외(PR #22)
- `docs/operations.md` — 게시된 이미지를 고르는 방법, 되돌릴 때 먼저 끌 기능
- `spec/cloud-deploy-6-image-release.md` — 요구 2와 자동 머지 완료 기준에 "몇 초 사이에 이어서 머지되면 마지막 커밋 하나로 게시될 수 있다"를 더함
- `plan/cloud-deploy-6-image-release.md`, `units/cloud-deploy.md`

`liftoff-infra`
- `liftoff-infra/control-plane/gcp/publish.tf` — 새 파일. GitHub용 Workload Identity 풀·공급자, 게시용 서비스 계정, 저장소 쓰기 권한
- `liftoff-infra/control-plane/gcp/project.tf` — `sts`, `iamcredentials` API 켜기, Artifact Registry 쓰기 감사 로그
- `liftoff-infra/control-plane/gcp/registry.tf` — 정리 규칙
- `liftoff-infra/control-plane/gcp/ops.auto.tfvars` — 새 파일. 운영 중인 서버 다이제스트
- `liftoff-infra/control-plane/gcp/terraform.tfvars.example`, `liftoff-infra/control-plane/gcp/outputs.tf`
- `liftoff-infra/app-runtime/aws/publish.tf` — 새 파일. GitHub OIDC 공급자, 게시용 역할
- `liftoff-infra/app-runtime/aws/registry.tf`, `liftoff-infra/app-runtime/aws/outputs.tf` — `previous` 태그와 정리 규칙
- `liftoff-infra/app-runtime/aws/ops.auto.tfvars` — 운영에 적용한 에이전트 다이제스트
- `liftoff-infra/README.md` — 게시·갱신·되돌리기 절차

## 작업 순서
- [x] 1. **게시 스크립트.** 입력은 이미지 파일과 `저장소:태그`, 출력은 다이제스트다. 러너에 있는 `skopeo`를 쓴다.
  - 태그가 있으면 push하지 않고 그 다이제스트를 낸다. "없음"(manifest unknown)일 때만 push하고, 인증·네트워크 오류는 실패로 끝낸다.
  - push 뒤 config 다이제스트가 파일의 것과 같은지 확인하고, 다르면 실패한다.
  - 파일: `.github/scripts/publish-image.sh`
  - 확인: 로컬 `registry` 컨테이너에 처음 게시, 같은 태그에 다른 이미지로 재실행(다이제스트 그대로), 닿지 않는 레지스트리(실패), `shellcheck`
- [x] 2. **main-ci에 게시를 더한다.**
  - 이미지 action이 스캔 통과 뒤 `docker save`하고, 이미지 job이 아티팩트로 올린다(보관 7일. 실패한 게시 job만 다시 돌릴 때 쓴다).
  - `publish` job: `needs: [checks, image]`, `id-token: write`는 이 job에만. 조건은 취소되지 않았고, `needs.checks`·`needs.image` 결과가 모두 `success`이고, ref가 `refs/heads/main`일 때다. `checks` 안에는 main에서 늘 건너뛰는 job(`dependency-review`)이 있어, 기본 조건에 맡기지 않고 결과를 직접 본다. `server`·`agent` matrix에 `fail-fast: false`로, 서로의 실패에 멈추지 않는다. 각 job은 자기 클라우드에만 로그인한다.
  - 같은 커밋·이미지의 게시는 `concurrency`로 하나씩만 돈다(취소하지 않음).
  - 실행 요약에는 커밋, 이미지 이름, 다이제스트만 적는다. 레지스트리 주소·역할 ARN·공급자 이름은 공개 로그에서 가려지도록 Actions 비밀에 둔다(키가 아니라 식별자).
  - 로그인 액션이 프로젝트 ID와 계정 ID를 로그에 남기지 않게 한다(`export_environment_variables: false`, `create_credentials_file: false`, `mask-aws-account-id: true`).
  - `main-ci-ok`의 `needs`에 `publish`를 더하고, main에서는 `publish`가 `success`일 때만 통과시킨다(지금 규칙은 건너뛴 job도 통과로 본다).
  - 새 액션은 기존처럼 커밋 SHA로 고정한다.
  - 파일: `.github/workflows/main-ci.yml`, `.github/actions/image/action.yml`
  - 확인: `actionlint`, 시험 브랜치에서 `workflow_dispatch`로 게시가 건너뛰어지고 main-ci가 통과, 러너가 만든 이미지 파일을 `skopeo`가 읽음
- [x] 3. **자동 머지 뒤 main-ci를 실행한다.** PR Review가 끝나면(`workflow_run`) main의 최신 커밋에 main-ci 실행이 있는지 보고, 없으면 `gh workflow run main-ci.yml --ref main`을 부른다. 코드를 checkout하지 않고 `actions: write`만 쓴다.
  - spec에 연속 머지 예외 한 문장을 같은 커밋에서 더한다(`## 결정·메모` 참고).
  - 파일: `.github/workflows/main-ci-after-merge.yml`, `spec/cloud-deploy-6-image-release.md`
  - 확인: `actionlint`, 7번에서 실제 자동 머지로 확인
- [x] 4. **인프라: 게시 권한과 보관 규칙.** plan을 검토하고 사용자 확인을 받아 루트마다 apply한다.
  - 신뢰 조건은 두 클라우드 모두 `sub`가 이 저장소의 main과 정확히 같을 때다: `repo:sena-1212@363141440/liftoff@1488191188:ref:refs/heads/main`.
  - GCP: 서비스 계정 `liftoff-image-publisher`에 저장소 `liftoff`의 `roles/artifactregistry.writer`만 준다(삭제 권한 없음을 확인했다).
  - AWS: 역할 `liftoff-image-publish`에 로그인 토큰 발급과 `liftoff-agent`의 push·매니페스트 조회만 준다.
  - 보관: 두 저장소에서 `production`(운영 중)과 `previous`(직전 운영) 태그를 항상 남기고, 그 밖에는 최근 10개를 남긴다. ECR은 변경 허용 태그에 `previous`를 더하고 태그마다 규칙을 따로 둔다(한 규칙에 패턴 둘이면 둘 다 붙은 이미지만 고른다). Artifact Registry는 삭제 규칙 하나(모든 이미지)와 보관 규칙 셋(두 태그, 최근 개수)을 함께 둔다(겹치면 보관이 이긴다). 처음에는 최근 2개·dry run으로 적용했고, 삭제 예정 목록을 기다리지 않고 10개로 바꾸면서 켰다(아래 운영 검증 결과).
  - 지금 운영 중인 이미지와 직전 이미지에 두 태그를 먼저 붙인 뒤 정리 규칙을 적용한다.
  - `terraform output -raw server_image`에서 `@` 뒤의 `sha256:…`만 `ops.auto.tfvars`의 `server_image_digest`로 옮기고 `terraform.tfvars`에서는 지운다.
  - 파일: `liftoff-infra/control-plane/gcp/publish.tf`, `liftoff-infra/control-plane/gcp/project.tf`, `liftoff-infra/control-plane/gcp/registry.tf`, `liftoff-infra/control-plane/gcp/ops.auto.tfvars`, `liftoff-infra/control-plane/gcp/terraform.tfvars.example`, `liftoff-infra/control-plane/gcp/outputs.tf`, `liftoff-infra/app-runtime/aws/publish.tf`, `liftoff-infra/app-runtime/aws/registry.tf`, `liftoff-infra/app-runtime/aws/outputs.tf`
  - 확인: `terraform fmt -check`, `terraform validate`, `tflint`, plan에 VM 변경이 없음, apply 뒤 `terraform plan`이 "No changes"
- [x] 5. **문서.** 로컬 빌드·push 절차를 "main-ci 실행 요약에서 다이제스트 고르기"로 바꾼다.
  - 갱신: VM에 새 이미지 받기 → 다이제스트 커밋·plan·apply → 서버는 재부팅, 에이전트는 유닛 재시작 → 실행 중인 이미지와 동작 확인 → `previous`를 이전 이미지로, `production`을 새 이미지로 옮김. 확인 전에 실패하면 태그는 그대로이고 이전 다이제스트로 되돌린다.
  - 되돌리기: DB 호환 확인, 구버전이 모르는 기능 끄기(예: `enable_aws_build`), 같은 절차로 적용하고 확인한 뒤 두 태그를 맞바꿈.
  - Actions 비밀 등록 단계를 더한다. 빈 환경을 처음 만들 때는 2부에서 main-ci를 실행해 서버 이미지가 게시되면 진행하고(에이전트 게시는 저장소가 없어 실패한다), 4부 8 뒤에 다시 실행해 에이전트를 채운다.
  - `server_image_digest`를 `terraform.tfvars`에서 바꾸라는 네 곳(1부 7, 2부 2, 4부 6, 5부 4)을 `ops.auto.tfvars`로 고친다. 5부 6의 "서버를 되돌릴 때 `enable_aws_build`를 먼저 끈다"는 구버전이 그 기능을 모를 때로 한정한다.
  - 파일: `liftoff-infra/README.md`, `docs/operations.md`
  - 확인: 7번에서 README만 보고 절차를 실행
- [x] 6. **리뷰, 머지, 게시 확인.** 두 PR을 새 컨텍스트에서 리뷰받는다. 순서는 인프라 apply·머지 → Actions 비밀 등록 → 시험 브랜치에서 스캔 실패와 로그인 거절 확인 → `liftoff` 머지 → 게시 확인이다.
  - 파일: `.github/workflows/main-ci.yml`, `.github/workflows/main-ci-after-merge.yml`
  - 확인: `## 테스트`의 게시 표
- [x] 7. **운영 갱신과 되돌리기.** 사용자 확인을 받고 Cloud SQL·서버 VM이 켜져 있는지 본 뒤 NAT → 앱 VM 순서로 켠다. 게시된 이미지로 갱신 → 이전 이미지로 되돌리기 → 다시 갱신한다. 끝나면 검증하려고 켠 인스턴스를 앱 VM → NAT 순서로 끈다. 결과를 적은 PR을 올려 자동 머지로 게시되는지 확인하고, `check-spec`이 통과하면 6단위를 `완료`로 바꾸는 PR을 따로 올린다.
  - 파일: `liftoff-infra/control-plane/gcp/ops.auto.tfvars`, `liftoff-infra/app-runtime/aws/ops.auto.tfvars`, `plan/cloud-deploy-6-image-release.md`, `units/cloud-deploy.md`
  - 확인: `## 테스트`의 운영 표, `check-spec`

## 테스트
**게시**

| 완료 기준 | 확인 |
|---|---|
| 게시, 스캔한 이미지와 같음 | main-ci 실행 요약의 다이제스트와 두 저장소의 SHA 태그 비교. config 다이제스트는 스크립트가 비교 |
| 실패하면 게시 안 함 | 시험 브랜치에서 `publish`의 ref 조건만 빼고 스캔을 일부러 실패시킴 → `publish`가 건너뛰어짐 |
| main만 자격 증명을 받음 | 같은 브랜치에서 스캔을 통과시킴 → `publish`가 시작되고 두 클라우드가 로그인을 거절. 확인 뒤 브랜치를 지움 |
| 재실행, 빠진 쪽 채우기 | 게시된 커밋에서 전체 재실행 → 성공, 다이제스트 그대로. 한쪽 저장소의 시험 태그를 운영자가 지우고 재실행 → 그쪽만 다시 올라감 |
| 자동 머지 | 7번의 결과 기록 PR이 자동 머지된 커밋에 main-ci 실행과 두 태그가 있음 |
| 권한 | AWS는 `simulate-principal-policy`로 삭제와 `liftoff-apps/*` push가 거부. GCP는 역할의 권한 목록과 서비스 계정에 붙은 역할 조회 |

**보관**: ECR은 `start-lifecycle-policy-preview`에 보관 수를 낮춘 시험 규칙을 넘긴다(실제 규칙은 그대로). Artifact Registry는 4번의 dry run이 감사 로그에 남긴 삭제 예정 목록을 본다(하루쯤 걸린다. 실제로는 하지 않았다. 아래 운영 검증 결과). 두 태그의 이미지가 없고 범위를 벗어난 이미지가 있어야 한다.

**운영**: 바깥에서 `app-a`·`app-b`를 1초마다 호출해 시각과 상태 코드를 남긴다.
- 세 번의 전환 동안 두 앱의 응답이 모두 200
- 전환마다 실행 중인 이미지가 커밋된 다이제스트와 같고 `/healthz` 200, `agent_seen_at` 갱신
- 마지막 갱신 뒤 최신 버전 배포 API로 `app-a` 배포 성공, 두 루트의 `terraform plan`이 "No changes"

## 결정·메모
- 이미지를 다시 빌드하지 않고 파일로 넘긴다. 빌드 시각 라벨 때문에 같은 커밋도 다시 빌드하면 다이제스트가 달라진다.
- Artifact Registry의 불변 태그는 쓰지 않는다. 켜면 태그 붙은 이미지를 정리할 수 없다. 덮어쓰기는 스크립트가 막고, ECR은 지금처럼 저장소도 막는다.
- GCP는 서비스 계정을 거친다. `google-github-actions/auth`는 Docker 로그인에 쓸 access token을 만들 때 서비스 계정을 요구한다.
- 자동 머지 대응은 별도 워크플로로 둔다. `pr-review.yml`과 `review.py`는 리뷰 키트를 갱신하면 덮어써진다.
- 자동 머지가 몇 초 사이에 이어지면 main-ci는 마지막 커밋에서만 돌 수 있다. 앞 커밋의 변경도 그 이미지에 들어 있어 운영에서 잃는 것은 없다. 커밋마다 돌게 하려면 GitHub App을 만들어 그 토큰으로 머지해야 하는데, 앱의 개인 키를 새로 보관해야 하고 리뷰 키트를 갱신할 때마다 워크플로를 다시 고쳐야 해서 쓰지 않는다.
- `production`·`previous`는 보관용 표시다. VM은 태그가 아니라 커밋된 다이제스트로 받으므로 태그가 바뀌어도 실행 중인 이미지는 바뀌지 않는다.
- ECR 로그인은 `amazon-ecr-login` 액션 대신 `aws ecr get-login-password`를 표준 입력으로 넘긴다(그 액션은 토큰을 프로세스 인자로 넘긴다). 비밀은 전체 문자열만 가려지므로 GCP 프로젝트 ID는 따로 가린다.
- 두 레지스트리 모두 없는 태그에 `MANIFEST_UNKNOWN`을 돌려주는 것을 실제로 확인했다(아직 이미지가 없는 Artifact Registry도 같다).
- apply·머지·VM 켜기는 매번 사용자 확인을 받는다.
- 구현을 시작하면 이 plan을 `plan/cloud-deploy-6-image-release.md`로 저장하고 그 파일만 먼저 커밋한다.

### 운영 검증 결과(2026-12-16)
- **게시:** 첫 게시는 커밋 e968d8e다. 두 저장소의 이미지가 스캔한 파일과 같았고, 같은 실행을 다시 돌려도 다이제스트가 그대로였다.
- **실패와 권한:** 시험 브랜치에서 에이전트 스캔이 실패하자 두 게시가 모두 건너뛰어졌다. 스캔이 통과해도 main이 아닌 브랜치는 GCP와 AWS가 모두 로그인을 거절했다. 권한 조회에서 AWS 역할은 이미지 삭제와 `liftoff-apps/*` push가 거부됐고, GCP 서비스 계정에는 프로젝트 역할이 없었다.
- **전환:** 갱신 → 되돌리기 → 다시 갱신하는 동안 1초마다 호출한 `app-a`·`app-b`는 각각 481번 모두 200이었다. 서버는 재부팅마다 1분 안에 돌아왔다. 마지막 갱신 뒤 `app-a` 최신 버전 배포가 성공했다.
- **순서:** 이번에는 에이전트를 먼저 바꿨다. 운영 문서와 spec의 기본 순서(서버 먼저)와 다르지만 두 이미지의 서버·에이전트 코드가 같아 영향은 없었다. 게시된 이미지로 갱신하는 절도 "업그레이드 순서"를 가리키게 했다.
- **문서:** 이미지 받기, apply, 재부팅·재시작, 확인, 태그 이동, VM 켜고 끄기를 `liftoff-infra` README(3부 3, 4부 12·16)의 명령으로 했다. 다이제스트 커밋만 apply와 동작 확인 뒤에 했다. 세 번의 전환을 이어서 하느라 확인된 값만 커밋했고, 평소에는 README대로 커밋한 뒤 apply한다.
- **ECR 보관:** 보관 수를 1로 낮춘 미리보기에서 삭제 예정은 두 태그가 없는 이미지 하나뿐이었다.
- **스캔 예외:** 에이전트 이미지의 `docker-buildx`에 고친 버전이 없는 취약점 5종이 있어 2027-01-31까지 제외했다(PR #22).
- **Artifact Registry 보관:** 하루를 기다려 dry run 목록을 보는 대신, 옛 이미지 세 개를 직접 지우고 최근 10개 보관으로 바로 켰다(사용자 결정). 남은 이미지 인덱스가 가리키는 매니페스트는 저장소가 삭제를 거절하는 것을 확인했다. 지금은 모두 보관 범위 안이라 자동 삭제는 아직 일어나지 않았다.
- **인프라 적용:** 두 루트의 plan에 VM 변경이 없었고, apply 뒤와 마지막 갱신 뒤 모두 "No changes"였다.
- **자동 머지:** PR #24가 자동 머지된 커밋 3e1fc15에 `main-ci-after-merge`가 main-ci를 시작했고 두 이미지가 게시됐다.
- **빠진 쪽 채우기:** 3e1fc15의 에이전트 이미지를 ECR에서 지우고 다시 실행하자 에이전트만 다시 올라갔고 서버 다이제스트는 그대로였다.
- **보지 못한 것:** Artifact Registry는 spec의 정리 미리보기를 하지 않았다(위 사용자 결정). 적용된 규칙과 남은 이미지만 조회했고, 10개를 넘은 오래된 이미지가 실제로 자동 삭제되는 것은 아직 보지 못했다. `check-spec`은 완료 기준 9개 중 8개를 통과했고 이 기준은 ECR만 통과했다. 사용자가 이 상태로 6단위를 끝내기로 했다.
