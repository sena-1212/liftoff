# app-version-out-of-iac

## 바뀌는 파일
liftoff-infra(PR 1)
- `control-plane/gcp/project.tf`, `control-plane/gcp/secrets.tf`, `control-plane/gcp/iam.tf`, `control-plane/gcp/publish.tf`, `control-plane/gcp/server.tf`, `control-plane/gcp/cloud-init.yaml`, `control-plane/gcp/variables.tf`, `control-plane/gcp/outputs.tf`, `control-plane/gcp/ops.auto.tfvars`, `control-plane/gcp/terraform.tfvars.example`
- `app-runtime/aws/secrets.tf`, `app-runtime/aws/publish.tf`, `app-runtime/aws/vm.tf`, `app-runtime/aws/variables.tf`, `app-runtime/aws/outputs.tf`, `app-runtime/aws/ops.auto.tfvars`, `app-runtime/aws/terraform.tfvars.example`
- `docs/`

liftoff(PR 2)
- `.github/workflows/release.yml`(새 파일), `.github/scripts/release.sh`(새 파일)
- `docs/operations.md`, `spec/app-version-out-of-iac.md`, `plan/ci-path-filters.md`, `plan/app-version-out-of-iac.md`

## 작업 순서
- [x] 1. **서버 버전 저장소.**
  - Parameter Manager API를 켜고 파라미터 `liftoff-server-image`와 첫 버전을 만든다. 첫 버전 값은 `initial_server_image_digest`(커밋하지 않는 `terraform.tfvars`, 비어 있으면 검사 실패)이고 `ignore_changes`로 다시 만들지 않는다.
  - 서버 서비스 계정에 그 파라미터의 읽기 권한을 준다.
  - `server_image_digest` 변수와 `ops.auto.tfvars`의 값을 지우고, `server_image` 출력은 이미지 이름만 낸다.
  - 파일: `control-plane/gcp/project.tf`, `control-plane/gcp/secrets.tf`, `control-plane/gcp/iam.tf`, `control-plane/gcp/variables.tf`, `control-plane/gcp/outputs.tf`, `control-plane/gcp/ops.auto.tfvars`, `control-plane/gcp/terraform.tfvars.example`
  - 확인: `terraform validate`·`tflint`, 운영 루트 `terraform plan`(파라미터·버전·IAM 추가, VM은 user-data·라벨 변경).
- [x] 2. **서버 유닛과 재시작 스크립트.**
  - `ExecStartPre` 스크립트가 시작마다 `versions/latest:render`로 다이제스트를 읽어(형식 검사, `secrets.sh`의 메타데이터 토큰·REST 방식 재사용) 이미지 참조를 실행 파일에 쓰고, `ExecStart`는 그 참조로 띄운다. user-data에서 다이제스트를 뺀다.
  - `/etc/liftoff/restart-server.sh <다이제스트>`를 둔다: 그 이미지를 먼저 받고, 받기에 실패하면 서비스를 건드리지 않고 실패한다. 받으면 `systemctl restart` 뒤 healthz와 실행 다이제스트를 확인한다.
  - VM에 라벨 `liftoff-role=server`를 단다.
  - 파일: `control-plane/gcp/cloud-init.yaml`, `control-plane/gcp/server.tf`
  - 확인: 1번 plan, 적용 뒤 VM에서 `systemctl status liftoff-server`, 실행 다이제스트, 레지스트리를 막고 `restart-server.sh` 실행 시 기존 컨테이너 유지.
- [x] 3. **에이전트 값.**
  - SSM 파라미터의 `count` 조건을 없애 항상 만들고, `ignore_changes = [insecure_value]`로 둔다. 변수는 `initial_agent_image_digest`(커밋하지 않음, 비어 있으면 검사 실패)로 바꾸고 `ops.auto.tfvars`의 값을 지운다.
  - VM에 태그 `liftoff-role=apps`를 단다(태그만 제자리 변경, user_data는 그대로라 VM을 교체하지 않는다).
  - 파일: `app-runtime/aws/secrets.tf`, `app-runtime/aws/variables.tf`, `app-runtime/aws/vm.tf`, `app-runtime/aws/ops.auto.tfvars`, `app-runtime/aws/terraform.tfvars.example`
  - 확인: `terraform plan`이 태그 변경 하나와 SSM 값 무시만 보인다(`count` 제거는 `moved`로 주소만 옮긴다).
- [x] 4. **출시 권한.** GitHub OIDC의 `environment:production` sub만 받는 출시용 신원을 게시용(main sub)과 분리해 둔다.
  - GCP: WIF provider 조건이 main sub와 `environment:production` sub를 함께 받게 하고, 서비스 계정마다 자기 sub만 묶는다. 서비스 계정 `liftoff-releaser`: 파라미터 버전 추가, 서버 VM 조회, IAP 터널, OS Login 관리자(sudo), 서버 서비스 계정 사용, Artifact Registry 태그 변경.
  - AWS: 역할 `liftoff-release`: 에이전트 SSM 파라미터 읽기·쓰기, `AWS-RunShellScript`로 `liftoff-role=apps` 태그 VM에만 SendCommand와 결과 조회, EC2 조회, 에이전트 ECR 이미지 조회·태그 쓰기.
  - 앱 VM에서 SendCommand가 실제로 도는지 먼저 확인한다(2026-12-19 운영팀 프로필 AccessDenied). 인스턴스 역할 쪽이 막으면 plan을 고친다.
  - 파일: `control-plane/gcp/publish.tf`, `control-plane/gcp/outputs.tf`, `app-runtime/aws/publish.tf`, `app-runtime/aws/outputs.tf`
  - 확인: plan, 적용 뒤 출시 신원으로 무해한 SendCommand(`true`)와 IAP SSH 접속이 성공한다.
- [x] 5. **infra 문서와 적용.**
  - 다이제스트 고르기·갱신·롤백 절차를 출시 워크플로 기준으로 고친다.
  - 로컬 리뷰 뒤 PR(사용자가 생성)·머지하고, 처음 값을 지금 운영 다이제스트로 넣어 apply한다(사용자 승인, 서버 재부팅 1회).
  - 파일: `docs/`
  - 확인: 적용 뒤 healthz 200·실행 다이제스트 그대로, 두 루트 `terraform plan` "No changes".
- [x] 6. **출시 워크플로.** `release.yml`(workflow_dispatch: component, commit), `concurrency: release-<component>`(`cancel-in-progress: false`, `queue: max`), job `environment: {name: production, deployment: false}`, main에서만 실행. `release.sh` 순서:
  1. 커밋 태그 이미지의 다이제스트를 찾는다. 없으면 바꾸지 않고 실패.
  2. 입력 커밋을 ref로 Deployment(`production-<component>`)를 만들고 진행 중으로 둔다. 실행의 승인 기록(`actions/runs/{id}/approvals`)에서 승인자를 읽어 설명에 넣는다.
  3. 켜진 대상 VM을 라벨·태그로 찾는다(꺼진 VM은 건너뜀). 모두에서 이미지를 먼저 받는다. 하나라도 실패하면 아무것도 바꾸지 않고 실패.
  4. 저장소 값을 새 다이제스트로 바꾼다.
  5. 재시작: 서버는 `gcloud compute ssh --tunnel-through-iap`로 한 대씩 `restart-server.sh`를 실행하고 실패하면 멈춘다. 에이전트는 SendCommand로 재시작 뒤 VM마다 명령 상태와 실행 다이제스트를 확인하고, 하나라도 실패면 실패.
  6. 성공하면 `previous`를 지금 `production` 태그가 가리키는 이미지로, `production`을 새 이미지로 옮기고 Deployment를 성공으로 둔다. 실패면 태그를 그대로 두고 Deployment를 실패로 둔다.
  - 저장소 설정(사용자 승인): `production` environment에 승인자 지정, 배포 브랜치 main만, 자기 승인 허용. 출시 신원 이름은 저장소 변수로 둔다.
  - 파일: `.github/workflows/release.yml`, `.github/scripts/release.sh`
  - 확인: actionlint, `bash -n`, 승인 거절·다른 브랜치·없는 커밋 실행(spec 7·8).
- [x] 7. **liftoff 문서와 PR.**
  - 출시·롤백 절차와 호환 순서(서버 먼저)를 `docs/operations.md`에 적는다.
  - ci-path-filters 5·6단계를 체크한다. 로컬 리뷰 뒤 PR.
  - 파일: `docs/operations.md`, `plan/ci-path-filters.md`, `plan/app-version-out-of-iac.md`
  - 확인: `git diff --check`.
- [x] 8. **운영 검증(사용자 승인).** 새로 만든 앱 VM과 빈 환경 부팅은 미검증이다(결정·메모의 2026-12-20 줄). spec 검증 방법대로 서버·에이전트 출시와 직전 버전 롤백, 실패 출시와 복구, 받기 실패, 새 VM·재부팅·꺼진 VM, 빈 환경 plan을 확인하고 결과를 결정·메모에 남긴다.
  - 파일: `plan/app-version-out-of-iac.md`
  - 확인: spec 완료 기준 1~14.

## 테스트
| 완료 기준 | 확인 |
|---|---|
| 1·2 infra 커밋 없음·plan 차이 없음 | 8번 출시 뒤 `git log`, 두 루트 plan |
| 3·4 재부팅 없음·다이제스트 일치 | 가동 시간, `docker inspect` |
| 5·6 기록·직전 버전 롤백 | Deployment 설명의 커밋·승인자, `previous` 태그, 롤백 실행 |
| 7·8 막힘 | 6번 확인 실행 |
| 9·10 실패·복구 | 실패 이미지 또는 서비스를 막은 VM으로 출시, 이전 커밋으로 다시 실행 |
| 11 받기 실패 | 레지스트리를 막은 VM에서 재시작 경로 실행 |
| 12·13 새 VM·재부팅·꺼진 VM·빈 환경 | 8번 |
| 14 앱 응답 | 1초 간격 curl |

## 결정·메모
- 역할: 저장소 값(SSM·Parameter Manager)은 목표 버전, VM 확인은 실제 반영 결과, Deployment는 출시 이력(스크립트가 다시 읽지 않음), 태그는 이미지 보존이다. 서버 버전은 Parameter Manager(`latest` 별칭, SSM 파라미터에 대응)에 둔다.
- 서버 유닛: ExecStartPre(`server-image.sh resolve`)가 운영 버전을 읽어 이미지가 없으면 받고 런타임 폴더에 값을 두며, ExecStart(`run`)가 그 값으로 띄운다(systemd는 ExecStartPre의 환경을 넘기지 않는다). 읽기·받기가 실패하면 옛 버전으로 대신 뜨지 않고 `Restart=always`가 다시 시도한다(에이전트와 같은 방식, Secret Manager도 시작마다 읽는다). 시작 중 받기 때문에 `TimeoutStartSec=10min`.
- "먼저 받고 실패면 기존 유지"는 systemd 재시작이 기존 컨테이너를 먼저 멈추므로 재시작 경로가 지킨다: 서버 `restart-server.sh`(받기 전용 `--pull-only`, 유닛이 내려가도 쓰는 자체 인증 폴더), 에이전트는 SendCommand 명령. 그래서 앱 VM user_data는 바꾸지 않고 VM을 교체하지 않는다.
- 처음 값: 서버 처음 버전과 에이전트 SSM 파라미터는 VM 켜기와 무관하게 항상 만들고(값이 없으면 `unset`, 이후 값 변경 무시) VM을 끄거나 값을 빼도 지워지지 않는다. VM을 켤 때만 처음 값이 필수다(빈 환경은 레지스트리를 먼저 만들고 이미지 게시 뒤 한 번 `-replace`로 실제 값을 넣는다). Parameter Manager 권한은 파라미터 단위로 줄 수 없어 프로젝트 단위다.
- 출시 워크플로: gcloud는 WIF `auth` + `setup-gcloud`로 서비스 계정 로그인(OS Login에 계정 필요). environment 자동 Deployment는 실행 ref(main)를 기록하므로 `deployment: false`로 끄고 입력 커밋으로 직접 만든다. approvals API는 시도별 조회가 없어 다시 실행(`run_attempt>1`)은 거절하고 새 실행을 요구한다.
- 실패 처리: 저장소 값은 모든 대상이 받은 뒤에만 바꾸고, 바꾼 뒤 대상을 다시 조회해 그사이 켜진 VM도 반영한다. 켜진 VM이 0대면 값만 바꾸고 성공이다. 태그는 옮기기 전 값을 Deployment 진행 중 설명·로그·실행 요약에 남기고, 반영은 끝났는데 기록만 실패하면 "기록 미확정"으로 실패시킨 뒤 같은 커밋의 새 실행으로 맞춘다. 자동 되돌리기는 범위 밖이다.
- 롤백 이미지 보존: `production`·`previous`는 위치 표시이고, 출시마다 더하는 바뀌지 않는 `release-<UTC 시각>` 태그가 붙은 이미지는 두 레지스트리의 정리 규칙이 모두 남긴다(레지스트리 자체 규칙으로 정리하고 지킬 이미지는 보관 규칙으로 빼는 일반 방식, 출시하지 않은 이미지는 기존 규칙대로 정리). ECR 수명 주기에는 보관 동작이 없어 저장소 이미지 수 한도(100,000)를 개수로 둔다. 최근 N개로 줄이지 않는 이유: ECR은 push 시각 순서로 세어 오래된 이미지로 롤백하다 실패하면 그 이미지가 지워질 수 있고, Artifact Registry는 태그 접두어별로 개수를 못 세어 워크플로가 태그를 지워야 하는데 이는 일반 방식이 아니다. 저장 비용이 문제가 되면 정리 작업을 따로 더한다.
- 서버 태그 이동: gcloud `tags add`는 이미 있는 태그를 지우고 다시 만들어 `tags.delete`가 필요하다(2026-12-20 운영 출시에서 확인). 출시 계정은 writer라, 있는 태그는 Artifact Registry API PATCH(`tags.update`)로 가리키는 버전만 바꾼다.
- 리뷰 기준(3라운드 반복 지적 뒤 설계 재검토로 정함): 외부 호출 하나가 실패해 일부만 반영되는 것은 허용하되 거짓 성공이 없고, 다시 실행으로 복구되고, 롤백 이미지가 남아야 한다. 서로 무관한 장애 둘이 겹치는 경우는 한계로 기록한다.
- 구현은 infra(부팅·권한)를 Paseo Opus, liftoff 워크플로를 Sonnet 세션으로 했고, 리뷰는 Sol, 설계 재검토는 Fable·Astra. 브랜치 `feat/app-version-out-of-iac`.
- 운영 검증(2026-12-20): 완료 기준 1~11·14 통과. 12는 재부팅한 서버와 꺼졌다 켠 앱 VM만 확인했고, 새로 만든 VM은 앱 VM이 1대라 교체하면 사용자 앱이 멈춰 사용자 승인으로 미검증으로 남겼다(앱 VM을 늘리거나 교체할 때 확인한다). 13은 빈 상태 `terraform plan`에 처음 값이 들어가고 없으면 검사가 실패하는 것만 봤고, 실제 빈 환경 부팅은 하지 않았다. 출시·롤백 10회 동안 운영 앱 1초 호출은 모두 200이었다. 태그 이동 권한 결함은 PR #58로 고쳤다. 운영팀 계정의 SendCommand는 조직 정책(SCP)으로 AccessDenied지만 출시 역할은 된다.
