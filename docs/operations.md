# 운영

## 업그레이드 순서
Liftoff 서버를 모두 먼저 올리고 그다음 에이전트를 올린다. 에이전트가 새로 알리는 값과 서버가 새로 보내는 명령은 새 서버가 있어야 쓰인다. 에이전트는 모르는 명령을 실행하지 않고 실패로 답하므로, 새 기능은 서버와 에이전트를 모두 올린 뒤에 켠다.

## 게시된 이미지로 갱신과 되돌리기
main에서 검사와 두 이미지 스캔이 모두 통과하면 main-ci가 서버·에이전트 이미지를 게시한다. 적용할 이미지는 main-ci 실행 요약의 커밋과 다이제스트에서 고른다.

갱신 순서는 위 "업그레이드 순서"를 따른다(서버 먼저).

이전 이미지로 되돌리기 전에는 다음을 확인한다.
- 새 버전이 적용한 DB 마이그레이션이 이전 이미지와 호환되는지 본다.
- 이전 버전이 모르는 기능은 모든 서버에서 먼저 끄고, 그 기능이 이미 시작한 작업이 끝났는지 확인한다.

클라우드별 명령은 `liftoff-infra` 저장소의 `docs/`에 있다.

## CodeBuild와 ECR 적용

새 환경에서 AWS 빌드를 처음 켜는 순서다.

1. 각 머신에서 받아 오기에 쓸 Docker 인증 설정을 준비하고 에이전트를 띄운다. 호스트가 갱신하는 `config.json`의 **폴더**를 에이전트에 읽기 전용으로 붙이고 `LIFTOFF_REGISTRY_CONFIG`에 컨테이너 안의 파일 경로를 준다. 폴더를 붙여야 호스트가 파일을 원자적으로 교체했을 때 새 파일이 보인다.
2. `LIFTOFF_BUILDER`를 비워 둔 채 모든 서버를 띄운다. 호스트가 갱신하는 웹 ID 토큰 폴더를 서버에 읽기 전용으로 붙이고, 컨테이너 안의 파일 경로와 역할 ARN을 설정한다.
3. 에이전트 연결과 서버 역할 인수를 확인한 뒤 모든 서버에 `LIFTOFF_BUILDER=aws`와 아래 설정을 적용한다. 검증 앱을 배포해 이력에 `저장소@sha256:…`가 기록되고 그 이미지로 서비스하는지 확인한다.

| 서버 환경 변수 | 값 |
|---|---|
| `LIFTOFF_BUILDER` | 기본은 빈 값(에이전트 빌드). AWS 배치에서는 `aws`. |
| `AWS_REGION` | CodeBuild 프로젝트와 ECR 레지스트리의 리전. |
| `LIFTOFF_AWS_BUILD_PROJECT` | CodeBuild 프로젝트 이름. |
| `LIFTOFF_AWS_APP_REGISTRY` | `<계정>.dkr.ecr.<리전>.amazonaws.com/<접두사>`. 앱 저장소는 `<접두사>/<앱 ID>-<앱 이름>`이다. |
| `LIFTOFF_BUILD_TIMEOUT` | `docker build` 제한 시간. 기본 `20m`, 범위 `1s`~`2140m`(Go 시간 표기). |
| `AWS_ROLE_ARN`, `AWS_WEB_IDENTITY_TOKEN_FILE` | 서버 역할 ARN과 호스트가 갱신하는 웹 ID 토큰 파일의 컨테이너 경로. SDK가 자격 증명을 갱신할 때 파일을 다시 읽는다. |

CodeBuild 프로젝트는 `aws/codebuild/amazonlinux-x86_64-standard:6.0`을 privileged 환경으로 실행한다. 서버가 buildspec을 덮어쓰고 소스는 `NO_SOURCE`로 지정한다. 프로젝트는 `LIFTOFF_DOCKERHUB_USERNAME`과 `LIFTOFF_DOCKERHUB_TOKEN_PARAMETER`(SSM SecureString 이름)를 제공한다. 빌드 스크립트가 로그인 직전에 공개 저장소 읽기 전용 토큰을 SSM에서 읽는다. `AWS_REGION`은 CodeBuild가 제공한다.

- 서버 역할은 지정한 GCP 서비스 계정의 `sts:AssumeRoleWithWebIdentity`를 신뢰한다. 지정 프로젝트·빌드에 `codebuild:StartBuild`, `codebuild:BatchGetBuilds`, `codebuild:StopBuild`를, 앱 저장소 접두사에 `ecr:DescribeRepositories`, `ecr:CreateRepository`, `ecr:DescribeImages`, `ecr:BatchDeleteImage`를 허용한다.
- 빌드 역할은 `ecr:GetAuthorizationToken`과 앱 저장소 접두사의 `ecr:BatchCheckLayerAvailability`, `ecr:InitiateLayerUpload`, `ecr:UploadLayerPart`, `ecr:CompleteLayerUpload`, `ecr:PutImage`, `ecr:BatchGetImage`를 허용한다. 기본 SSM 관리 키로 암호화한 지정 파라미터에는 `ssm:GetParameter`를 허용한다. 자기 로그 그룹에 `logs:CreateLogStream`, `logs:PutLogEvents`를 허용한다. 로그 그룹은 인프라에서 만든다.
- 앱 VM 역할은 `ecr:GetAuthorizationToken`과 앱 저장소 접두사의 `ecr:BatchGetImage`, `ecr:GetDownloadUrlForLayer`를 허용한다.

에이전트가 빌드한 이미지는 ECR에 올라가지 않으므로 빌드한 머신에 남아 있는 동안만 롤백할 수 있다. 앱 저장소에는 ECR 수명 주기 정책을 설정하지 않는다. Liftoff가 보관할 다이제스트를 제외하고 정리 대상과 게시한 지 1시간이 지난 이미지를 정리한다.

서버를 멈출 때는 강제 종료까지 `LIFTOFF_SHUTDOWN_GRACE`(기본 2분)보다 1분 이상 길게 기다린다(`docker stop -t 180`). 서버는 그 한도까지 진행 중인 배포를 기다린 뒤 남은 CodeBuild 빌드의 중지를 요청한다. 먼저 강제 종료되면 빌드가 제한 시간까지 돌며 비용이 나간다.

배포 도중 서버나 에이전트가 재시작되면 Liftoff는 실제 트래픽 전환 여부를 확인해 배포 결과를 확정한다. 중단된 배포는 자동으로 다시 실행하지 않는다. 빌드 중에 중단된 배포는 실패로 남으므로 운영자가 다시 배포해야 한다. 중단된 빌드가 나중에 성공해도 그 결과를 사용하지 않는다.

AWS 빌드를 끌 때는 모든 서버에서 `LIFTOFF_BUILDER`를 비워 에이전트 빌드로 전환한다. 이때 ECR 정리는 멈춘다. 이미 게시한 이미지로도 롤백할 수 있도록 레지스트리 인증 파일 갱신은 유지한다.

## 등록 브랜치의 최신 버전 배포

웹훅 전달을 놓쳤다면 운영자 토큰으로 `POST /apps/{name}/deployments`를 호출한다. 본문 없이 앱 이름만 경로에 넣는다. 응답은 `202 Accepted`이며 `deployment_id`와 `auto_deploy_paused`를 담는다.

빌더가 실행될 때 앱의 등록 브랜치를 받아 그 시점의 HEAD로 이미지를 만든다. `GET /apps/{name}/deployments`에서 `kind: "deploy_latest"`인 기록을 찾을 수 있다. `commit_sha`는 접수 때 비어 있고, 빌드가 성공하거나 에이전트가 SHA와 함께 확실한 빌드 실패를 보내면 채워진다. SHA가 기록된 실패는 `POST /apps/{name}/deployments/{id}/redeploy`로 같은 커밋을 다시 배포할 수 있다. 실패 기록의 SHA가 비어 있으면 최신 배포를 다시 요청한다.

자동 배포가 멈춘 앱도 최신 배포를 접수하며 멈춤 상태를 유지한다. 끝나지 않은 롤백이 있으면 `409 rollback_unfinished`로 거절한다. 최신 배포와 자동 배포는 마지막으로 접수한 한 건만 대기에 남는다. 자동 배포 재개 시, 보류된 마지막 push 이후에 접수된 최신 배포가 대기·진행·확인 중이거나 성공했다면 그 push로 새 자동 배포를 만들지 않는다. 뒤에 접수된 최신 배포가 실패했다면 보류된 push로 배포할 수 있다. 멈춘 동안 들어온 push 자체는 건너뜀으로 기록되며 대기 중인 최신 배포에 영향을 주지 않는다. 롤백을 접수하면 대기 중인 최신 배포는 건너뛰고 전환 명령을 만들기 전의 진행 중인 최신 배포는 취소하며, 둘 다 자동 배포 재개 때 되살아나지 않는다.

모든 서버에 `LIFTOFF_DEPLOY_LATEST_ENABLED=true`를 설정하면 켜진다. 기본값은 비활성이며 API는 `503 deploy_latest_disabled`를 반환한다. 꺼도 이미 접수한 작업의 처리는 계속된다.

자동 배포 재개 시점에 후속 최신 배포가 대기·진행·확인 중이면 보류된 push의 사용 여부를 그때 확정한다. 후속 배포가 재개 이후에 실패해도 이전 push를 자동으로 다시 배포하지 않는다.

## 앱별 헬스체크 대기와 종료 대기
앱마다 두 시간을 초 단위로 정할 수 있다. 등록(`POST /apps`)할 때 정하거나, 등록된 앱을 `PATCH /apps/{name}`로 바꾼다. 둘 다 운영자 토큰이 필요하다.

배포는 대기 중이던 기록이 진행 중으로 바뀌는 순간 그 앱의 두 값을 읽어 그 기록에 고정한다(앞선 배포가 끝나기를 기다리거나 프록시 재등록으로 시작이 늦어지는 동안 한 수정은 그 배포에 반영된다). 헬스체크 대기는 그 배포와 그 컨테이너의 프록시 복구 등록이 쓰고, 종료 대기는 컨테이너마다 그것을 만든 배포의 값을 쓴다. 그래서 PATCH한 값은 그 뒤에 시작하는 배포가 만든 컨테이너를 멈출 때부터 쓰이고, 이미 있는 컨테이너는 만들 때의 값으로 멈춘다(이전 컨테이너 제거, 서버가 넘겨받아 한 확정, 지연된 남은 컨테이너 정리, 롤백이 취소한 배포의 정리 모두 같다). Kubernetes의 옛 pod가 자기 spec의 `terminationGracePeriodSeconds`로, ECS의 옛 task가 자기 task definition의 `stopTimeout`으로 끝나는 것과 같은 규칙이다.

| 필드 | 기본값 | 범위 | 뜻 |
|---|---|---|---|
| `deploy_timeout_seconds` | `30` | 1~300 | 새 버전이 헬스체크를 통과하기를 기다리는 시간. 넘기면 전환하지 않고 기존 버전이 계속 서비스한다. |
| `stop_timeout_seconds` | `10` | 1~120 | 이전 버전 컨테이너에 종료 신호(SIGTERM)를 보낸 뒤 강제로 끝내기까지 기다리는 시간. |

- 등록할 때 값을 주지 않거나 `0`이면 기본값이다. 수정할 때는 보낸 필드만 바뀌고, `0`을 보내면 기본값으로 되돌린다. 응답에는 항상 정수가 있고, 정하지 않은 앱은 기본값이 보인다. 범위 밖이면 `400 invalid_request`이다.
- 값을 정하지 않은 앱은 에이전트의 설정을 따른다. 헬스체크 대기는 에이전트의 `LIFTOFF_DEPLOY_TIMEOUT`(기본 30초)이고, 종료 대기는 10초다. 앱에 값을 정하면 그 앱에서는 에이전트의 `LIFTOFF_DEPLOY_TIMEOUT`보다 앱의 값이 우선한다(정하지 않았을 때만 에이전트의 값을 쓰므로, 에이전트에 따로 정한 값이 있는 머신에서는 응답의 기본값(30)과 실제 대기가 다를 수 있다).
- 상한의 근거. 헬스체크 대기 300초는 Railway의 헬스체크 기본 대기와 같다. 에이전트의 전환 제한 시간과 서버의 전환 판정 기한은 이 값을 따라 늘어나고, 서버의 작업 차례 임대는 일하는 동안 갱신하며, 명령을 실행 중이라는 알림은 폴링마다 하므로 대기가 길어져도 부딪히지 않는다. 종료 대기 120초는 AWS ECS Fargate의 `stopTimeout` 상한과 같다. 컨테이너를 지우는 에이전트의 호출 제한(`callTimeout`, 2분)에는 이 대기를 더해 종료 대기가 끝나기 전에 끊지 않는다.
- 헬스체크 대기가 길수록 실패하는 배포가 끝나기까지 오래 걸리고, 그동안 그 앱의 다음 배포는 기다린다. 서버가 종료 신호를 받았을 때 진행 중인 배포를 기다리는 한도(`LIFTOFF_SHUTDOWN_GRACE`, 기본 2분)보다 길게 걸리는 배포는 확인 중으로 남고, 다른 서버(또는 다시 뜬 서버)가 프록시를 조회해 결과를 정한다.

값은 서버가 명령 내용(payload)에 실어 에이전트에 보낸다(전환에는 헬스체크 대기, 컨테이너를 지우는 명령에는 그 컨테이너의 종료 대기, 남은 컨테이너 정리에는 컨테이너별 종료 대기).

전환 결과가 불명확해 새 컨테이너를 동결한 뒤 실패를 확정하는 경로에서는 늦은 프록시 전환을 차단하기 위해 즉시 강제 삭제한다.

## 환경 변수
에이전트(`liftoff-agent`, 머신마다 하나):

| 이름 | 기본값 | 뜻 |
|---|---|---|
| `LIFTOFF_MAX_COMMANDS` | `8` | 머신에서 동시에 실행하는 명령 수. 양의 정수여야 한다. |
| `LIFTOFF_MAX_BUILDS` | `2` | 그중 빌드 수. 양의 정수여야 하고 `LIFTOFF_MAX_COMMANDS`보다 크면 시작하지 않는다. |
| `LIFTOFF_APP_MEMORY` | `512m` | 새로 띄우는 앱 컨테이너의 메모리 한도(스왑 포함 한도도 같다). Docker 크기 표기(`512m`, `1g`)이고 6MiB 이상이어야 한다. 바꾼 값은 앱의 다음 배포부터 걸린다. |
| `LIFTOFF_APP_CPUS` | `1` | 앱 컨테이너 한 개가 쓸 수 있는 CPU 수. 소수 가능(`0.5`). 0보다 크고 Docker의 NanoCPUs(1e-9 단위)로 나타낼 수 있어야 하며, Docker 호스트의 CPU 수보다 크면 경고만 남긴다. |
| `LIFTOFF_APP_PIDS` | `512` | 앱 컨테이너의 프로세스 수 한도. 양의 정수여야 한다. |
| `LIFTOFF_DEPLOY_TIMEOUT` | `30s` | 앱이 `deploy_timeout_seconds`를 정하지 않았을 때 새 버전의 헬스체크를 기다리는 시간. Go 시간 표기. |

`LIFTOFF_APP_MEMORY`를 낮추기 전에 머신마다 앱 컨테이너의 최대 메모리 사용량을 확인한다. `docker stats`는 그 순간의 값만 보여 주므로, 부하가 가장 컸던 때의 지표나 대표 부하에서 지켜본 최댓값을 본다. 한도가 최대 사용량에 가까우면 앱이 배포 직후 메모리 부족으로 종료되고 다시 시작되기를 되풀이할 수 있다.

서버(`liftoff-server`, 인스턴스마다):

| 이름 | 기본값 | 뜻 |
|---|---|---|
| `LIFTOFF_APP_DOMAIN` | 빈 값 (`<앱>.localhost`) | 앱 주소에 붙일 소문자 DNS 이름. 예를 들어 `mainship.site`를 설정하면 앱 주소는 `<앱>.mainship.site`다. |
| `LIFTOFF_MAX_DEPLOYMENTS` | `16` | 이 서버가 동시에 실행하는 배포 작업 수(자동 배포, 최신 배포, 롤백, 다시 배포). 1 이상의 정수여야 한다. 자리가 없으면 기록은 대기로 남고 자리가 난 서버가 시작한다. CodeBuild로 빌드하면 빌드하는 동안과 CodeBuild 한도·대기열을 기다리는 동안에도 자리를 쓰므로, 자리가 모두 차면 빌드가 필요 없는 롤백도 기다린다. |
| `LIFTOFF_MAX_MAINTENANCE` | `16` | 이 서버가 동시에 진행하는 확정·점검·정리 수. 1 이상의 정수여야 한다. |
| `LIFTOFF_IMAGE_RETAIN` | `5` | 앱마다 지금 서비스 중인 이미지 외에 롤백용으로 남기는, 그 전에 서비스한 서로 다른 이미지 수. 0 이상의 정수여야 하며 0이면 서비스 중인 것만 남긴다. |
| `LIFTOFF_IMAGE_PRUNE_INTERVAL` | `1h` | 새로 끝난 배포 기록이 없을 때 앱의 이미지를 다시 정리하는 간격. Go 시간 표기(`30m`)이고 1초 이상이어야 한다. 배포가 끝나면 유지보수 자리가 있을 때 차례를 놓기 전에 정리한다. |

에이전트를 처음 연결하기 전에 모든 서버 인스턴스에 같은 `LIFTOFF_APP_DOMAIN` 값을 설정한다. 운영 중 값을 바꾸거나 되돌릴 때는 모든 서버 인스턴스에 같은 값을 적용하고 이전 값으로 실행 중인 서버가 모두 내려간 뒤 앱마다 다시 배포한다. 각 앱의 `GET /apps/{name}` 응답에서 `host`가 변경한 설정과 일치하고, 그 주소가 재배포한 커밋 SHA로 응답하면 전환이 완료된 것이다.

서버 인스턴스 하나의 DB 연결 풀 상한은 기본 8이다. 바꾸려면 `LIFTOFF_DATABASE_URL`에 `pool_max_conns`를 붙인다(예: `...?sslmode=require&pool_max_conns=16`). 연결 예산은 다음을 맞춘다.
- 서버 수 × 풀 상한 + 동시에 시작하는 서버 수(서버마다 시작할 때 마이그레이션 연결을 하나 더 연다. 다른 서버의 마이그레이션 잠금을 기다리는 동안에도 쥔다) + 관리용 접속 + 같은 DB 인스턴스에 붙는 그 밖의 접속(다른 데이터베이스 포함. `pg_stat_activity`에서 `datname`이 있는 행으로 확인한다)
- 이 합이 `max_connections`에서 `superuser_reserved_connections`(기본 3)와 `reserved_connections`(PostgreSQL 16부터, 기본 0)를 뺀 값보다 작아야 한다.

Cloud SQL의 `max_connections` 기본값은 등급의 메모리로 정해지고(`db-f1-micro`는 25), 플래그로 바꿀 수 있다. 실제 값은 `SHOW max_connections;`, `SHOW superuser_reserved_connections;`, `SHOW reserved_connections;`(16부터)로 확인한다.

서버 상한은 인스턴스별이다. 머신 하나에서 동시에 실행되는 명령 수의 전체 상한은 서버 수와 상관없이 에이전트의 `LIFTOFF_MAX_COMMANDS`가 지킨다.

## 서비스 중인 컨테이너 점검
서버는 앱마다 하는 주기 점검(`LIFTOFF_PROXY_CHECK_INTERVAL`, 기본 `30s`)에서 프록시의 대상과 함께 서비스 중인 컨테이너의 상태를 읽는다. 컨테이너는 `unless-stopped` 재시작 정책으로 띄우지만, Docker 데몬이 비정상 종료되거나 누가 `docker stop`으로 멈추면 멈춘 채 남는다. 그동안 프록시는 대상을 그대로 갖고 502로 답한다.

| 상태 | 뜻 | 서버가 하는 일 |
|---|---|---|
| `running` | 돈다 | 없음 |
| `stopped` | 멈췄다(Docker의 `exited`, `created`) | 자동 재시작이 켜져 있고 프록시의 대상이 그 컨테이너라고 확인됐으면 같은 컨테이너를 그대로 다시 시작한다(`restart` 명령, 허락 필요). 대상이 없거나, 다르거나(불일치), 대상을 읽지 못했으면 상태만 적는다. 다시 시작은 앱마다 1분에 한 번만 허락한다(마지막으로 허락한 때부터 잰다). 실패가 확실하면 그 뒤 첫 점검에서 다시 해 본다. |
| `restarting` | Docker가 재시작 정책으로 다시 시작하는 중이다 | 경고 로그만 남긴다 |
| `paused` | 일시 정지됐다. 끝났는지 모르는 전환을 막으려고 Liftoff가 건 것일 수 있다 | 없음 |
| `missing` | 컨테이너가 없다 | 새로 만들지 않는다. 경고 로그를 남긴다. 다시 배포하거나 롤백해 새 컨테이너를 띄운다. |
| `dead` | Docker가 지우다 실패했다. Docker는 지우는 것만 받는다 | 시작하지 않는다. 경고 로그를 남긴다. `docker rm`으로 정리한 뒤 다시 배포하거나 롤백한다. |
| `removing` | Docker가 지우는 중이다 | 시작하지 않는다. 경고 로그를 남긴다. |

자동 재시작은 기본으로 꺼져 있다. 모든 서버에 `LIFTOFF_CONTAINER_RESTART_ENABLED=true`를 설정하면 켜진다. 꺼도 컨테이너 상태는 계속 관측한다. 에이전트는 시작 직전에 프록시 대상을 재확인하고, 대상이 다르거나 조회할 수 없으면 시작하지 않는다.

재시작의 Docker 시작 요청은 허락 기한 안에서 기다린다. 요청이 이미 Docker에 도달했다면 연결이 끊어져도 Docker가 처리할 수 있다. 서버가 종료되거나 임대가 만료돼도 확실한 결과가 오기 전까지 해당 앱의 다음 배포·롤백을 대기에 둔다. 대기 사유는 `waiting for the container restart result`로 표시한다. Docker가 시작 실패로 답하면(없는 컨테이너, 포트 충돌 같은 500 응답) 실패가 확실하므로 배포를 막지 않는다.

에이전트가 결과를 끝내 알리지 못하면(허락 직후 에이전트 재시작, 호스트 재부팅 등) 서버가 허락 시각에서 약 2분 뒤 컨테이너 상태를 읽어 그 restart를 결과 모름(`unknown`)으로 확정하고, 대기 배포를 진행한다. 상태를 읽지 못해도 확정하며, 늦게 온 에이전트 결과는 반영하지 않는다.

대기 중인 배포·롤백이 있는 앱은 자동으로 다시 시작하지 않는다(배포·롤백이 먼저다). 재시작을 멈추려면 모든 서버에 `LIFTOFF_CONTAINER_RESTART_ENABLED=false`를 설정한다.

마지막으로 본 상태와 시각, 마지막 재시작 허락 시각은 `GET /apps/{name}`의 `container`(`name`, `state`, `checked_at`, `restart_attempted_at`)로 본다. `state`와 `checked_at`은 에이전트가 실제로 읽은 상태만 적는다. 다시 시작한 뒤 상태를 다시 읽지 못했으면 점검에서 읽은 `stopped`가 남는다.

점검이 실패하는 경로는 둘이다.
- 프록시 프로세스(인스턴스)를 조회하지 못하면 조회 명령이 실패하고 상태를 새로 적지 않는다(`checked_at`이 그대로다).
- 인스턴스 조회는 되고 앱의 대상 조회만 실패하면 컨테이너 상태와 `checked_at`은 새로 적지만, 그 컨테이너가 트래픽을 받는지 모르므로 다시 시작하지 않는다.

## 머신 설정 전제
Liftoff는 앱마다 Docker 네트워크를 하나씩 만든다. 아래 항목은 `liftoff-infra/app-runtime/aws/cloud-init.yaml`에서 설정한다.
- 앱 네트워크가 많아지면 Docker의 기본 주소 대역이 모자라 새 앱을 띄우지 못한다(배포가 실행 단계에서 실패한다). 앱 수에 맞춰 `/etc/docker/daemon.json`의 `default-address-pools`를 넓힌다.
- 컨테이너 로그는 Docker가 회전하지 않으면 디스크를 계속 쓴다. 로그 드라이버의 `max-size`와 `max-file`을 정한다.
- 빌드 캐시는 에이전트가 정리하지 않는다. 주기적으로 `docker builder prune`을 돌린다.

이미지 정리는 앱의 라벨(`dev.liftoff.app-id`)이 붙은 이미지만 대상이다. 라벨이 없는 이미지는 지우지 않는다.

## 롤백과 정리된 이미지
보관 범위를 벗어나 정리 대상이 된 이미지(지우는 중이거나 지운 것)의 기록으로 롤백을 요청하면 `409 image_not_retained`로 거절한다. 이 제한은 서버가 정리 대상으로 정한 때부터 적용되고 이미지가 실제로 지워졌는지와는 별개다. 거절은 자동 배포와 다른 기록의 상태를 바꾸지 않는다. 정리 대상이 된 이미지는 `LIFTOFF_IMAGE_RETAIN`을 늘려도 되살아나지 않는다. 그 커밋으로 돌아가려면 새로 배포한다. 같은 이미지 ID가 다시 서비스되면 그 이미지의 정리 대상 기록이 풀린다.
