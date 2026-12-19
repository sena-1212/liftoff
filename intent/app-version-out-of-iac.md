# app-version-out-of-iac

## 문제
서버·에이전트 이미지를 출시·롤백하려면 liftoff-infra의 `ops.auto.tfvars`에 다이제스트를 커밋하고 terraform apply한 뒤, 서버는 VM을 재부팅하고 에이전트는 유닛을 재시작한다. 서버 다이제스트는 GCE user-data에, 에이전트 다이제스트는 Terraform이 관리하는 SSM 값에 들어 있다. 그래서 출시마다 IaC와 무관한 커밋·infra CI(과금)가 생기고 앱 출시가 인프라 변경 절차에 묶인다.

## 원하는 결과
- 서버·에이전트의 출시와 롤백을 liftoff-infra 커밋과 terraform apply 없이, 서버 재부팅 없이 한다.
- 출시는 배포 도구가 승인을 받은 뒤 운영 중인 VM에 지정한 다이제스트를 받게 하고 다시 띄운다. 롤백은 이전 다이제스트로 같은 출시를 하는 것이다.
- 출시 기록(언제·어떤 버전·누가 승인)과 직전 버전은 배포 도구의 기록에 남는다.
- 지금 운영 버전 값은 Terraform 밖에 두고, 새로 만들거나 다시 시작한 VM도 그 버전으로 뜬다.
- Terraform은 인프라와 값의 자리만 관리하고, 출시 뒤 `terraform plan`에 버전 차이가 없다.

## 영향받는 사용자·시스템
- 운영자의 출시·롤백 절차
- liftoff: 출시 워크플로, `docs/operations.md`
- liftoff-infra: 변수, cloud-init, SSM 자원, 권한, 문서
- GCP 서버 VM, AWS 앱 VM

## 제약
- 일반적인 방식을 따른다. VM은 배포 도구가 VM에 배포하고 기록을 갖는 방식(CodeDeploy, 云效 주기 배포, Kamal, GitHub Actions+SSM Run Command), 승인은 GitHub environment 승인자 지정이 근거 5곳 이상이다.
- 서버 1대를 전제하지 않는다. 여러 VM이 같은 버전으로 뜰 수 있어야 한다.
- 이미지는 다이제스트로 고정해 실행하고, 출시·롤백은 사용자 승인 뒤에만 운영에 반영한다.
- 빈 환경을 처음 만들 때도 동작한다.
- 이미 쌓인 infra 커밋 기록은 고쳐 쓰지 않고, 새 저장소는 만들지 않는다.

## 미해결 질문
- GCP 서버 VM에 원격으로 반영하는 방법(GCP에는 SSM Run Command 같은 기능이 없다). spec에서 근거를 조사해 고른다.
