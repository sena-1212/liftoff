# 운영

설정 이름은 `cmd/liftoff-server/`와 `cmd/liftoff-agent/`에 있고, 기본값과 범위는 그 코드와 거기서 쓰는 `internal/`의 상수에 있다. 여기에는 코드만 봐서는 알기 어려운 운영 판단을 적는다.

## 업그레이드 순서
일반적인 갱신에서는 Liftoff 서버를 모두 먼저 올리고 그다음 에이전트를 올린다. 에이전트가 새로 알리는 값과 서버가 새로 보내는 명령은 새 서버가 있어야 쓰인다. 에이전트는 모르는 명령을 실행하지 않고 실패로 답하므로, 새 기능은 서버와 에이전트를 모두 올린 뒤에 켠다.

앱의 환경 변수(마이그레이션 `0033`부터)는 서버와 에이전트를 모두 올린 뒤에 저장한다. 그 전에 저장하면 이전 서버가 처리한 배포는 변수 없이 뜰 수 있다. 자동 출시는 화면을 마지막에 공개하므로, 사용자 API를 직접 부를 때만 생긴다.

## 이미지 출시와 롤백
main에서 검사와 두 이미지 스캔이 모두 통과하면 main-ci가 서버·에이전트 이미지를 게시한다. 입력이 바뀌지 않은 이미지는 다시 게시하지 않는다. 게시가 끝나면 auto-release가 서버, 에이전트, 화면 순서로 운영에 출시한다. 출시에는 `liftoff-infra` 커밋과 `terraform apply`, 서버 재부팅이 필요 없다. 운영 버전(이미지 다이제스트)은 Terraform 밖의 클라우드 설정 저장소(서버: GCP Parameter Manager, 에이전트: SSM 파라미터)에 있고, VM은 서비스가 시작될 때마다 그 값을 읽는다.

### 자동 출시
- main에서 가장 뒤 커밋의 main-ci가 기록한 버전만 출시한다. 앞 단계가 그 버전으로 운영 중일 때만 다음 단계로 간다.
- 한 번 시도한 버전(운영 버전 값을 바꾸기 시작한 것)은 자동으로 다시 출시하지 않는다. 원인이 버전에 있지 않았으면 손으로 출시하고, 버전에 있으면 고친 커밋을 머지한다. 값을 바꾸기 전에 실패한 것은 다음 자동 출시가 다시 한다. 실패한 실행의 "Re-run failed jobs"는 쓰지 않는다. 그 사이 새 버전이 나갔을 수 있어 건너뛴다. 아래처럼 새로 실행한다.
- 켜진 VM이 없으면 아무것도 바꾸지 않고 건너뛴다. 운영 자원을 켠 뒤나 밀린 것이 있을 때는 손으로 한 번 실행한다.

  ```sh
  gh workflow run auto-release.yml --ref main
  ```

- 출시나 main의 main-ci가 실패하면 GitHub 이슈가 열린다. 열려 있는 동안의 같은 실패는 댓글로 달리고, 같은 종류가 다시 성공하면 저절로 닫힌다. 주간 검사의 이슈는 다음 주간 검사가 성공해야 닫힌다.
- 끄고 켜기: `gh workflow disable auto-release.yml`, `gh workflow enable auto-release.yml`. 꺼도 main-ci와 손으로 하는 출시는 된다.
- 먼저 할 일(`liftoff-infra` 적용, CSP)이 있는 PR은 그 일이 끝날 때까지 draft로 둔다. 머지하면 바로 출시되고, PR Review는 draft를 머지하지 않는다.

### 손으로 출시하고 되돌리기
되돌릴 때는 자동 출시를 먼저 끄고, main을 고친 뒤 켠다. 끄지 않으면 같은 문제가 든 다음 이미지가 올라간다.

1. 배포할 커밋의 성공한 main-ci 중 push·dispatch 실행 요약에 적힌 이미지 커밋을 쓴다(주간 실행은 출처 요약이 없다). 성공한 main-ci가 없는 커밋은 고르지 않는다. 직전 버전은 `production-<구성 요소>` Deployment 기록이나 레지스트리의 `previous` 태그에서 찾는다.
2. main에서 release를 실행한다. 이전 커밋을 넣으면 롤백이다. 승인 없이 바로 시작하고, 실행한 사람은 Deployment에 남는다.

   ```sh
   gh workflow run release.yml --ref main -f component=<server|agent> -f commit=<커밋 SHA>
   ```

### 출시하는 동안 일어나는 일
켜진 VM 모두에서 새 이미지를 먼저 받는다. 하나라도 실패하면 아무것도 바꾸지 않는다. 그다음 저장소 값을 바꾸고 VM을 한 대씩 재시작해 실행 중인 다이제스트를 확인한다. 서버는 healthz와 로드 밸런서의 상태도 보고, 에이전트는 새 컨테이너가 15초 동안 그대로 떠 있고 서버의 응답을 받았는지 본다. 서버는 비정상인 것부터 바꾸고, 다른 정상 서버가 없으면 정상인 서버를 재시작하지 않고 실패한다. 모두 정상이면 `previous`·`production` 태그를 옮긴다.

- 저장소 값을 바꾼 뒤 실패하거나 취소·시간 초과로 끊기면 `production` 태그의 버전으로 값과 VM을 되돌린다. 실패한 구성 요소만 되돌리고, 실행은 실패로 남는다. 되돌리기까지 실패하면 더 시도하지 않으므로 이슈를 보고 손으로 고친다.
- 에이전트가 서버의 응답을 받았는지는 에이전트의 "connected to server" 로그로 본다. 그래서 손으로 에이전트를 출시할 때 서버가 꺼져 있으면 실패한다. 이 로그가 없는 `82ff18c`까지의 에이전트도 손으로 출시하면 실패하므로, 그 버전으로 돌아가려면 이전 코드를 되살린 커밋을 머지한다. 자동 되돌리기는 이 로그를 보지 않는다.
- 서버를 먼저, 에이전트를 나중에 출시한다(위 업그레이드 순서). 서버를 되돌릴 때는 반대로 에이전트를 먼저 되돌린다.
- 자동이든 손으로든, 구성 요소가 달라도(화면 포함) 출시는 한 번에 하나씩 차례로 돈다.
- `production`·`previous`는 위치 표시라 출시마다 옮겨진다. 롤백할 이미지는 출시마다 더하는 바뀌지 않는 `release-<UTC 시각>` 태그로 보존하고, 두 레지스트리의 정리 규칙이 이 태그가 붙은 이미지를 모두 남긴다(태그를 붙인 뒤 출시가 실패해도 남는다). 출시하지 않은 이미지는 정리 규칙대로 지워진다.
- 꺼진 VM은 건너뛰고, 켜면 그때의 저장소 값으로 뜬다. 다만 서버 VM 하나가 꺼졌거나 만들어지는 중이면 아무것도 바꾸지 않고 실패하므로, 두 대가 정상이 된 뒤 다시 실행한다.
- 명령이 닿지 않거나 어떤 버전으로도 정상이 되지 않는 VM이 켜져 있으면 나머지도 출시할 수 없다.
  - 서버 VM은 꺼도 그룹이 다시 띄우므로 `gcloud compute instance-groups managed recreate-instances liftoff-server --zone=<영역> --instances=<VM>`으로 새로 만들고, 새 VM이 로드 밸런서에서 정상이 된 뒤 다시 실행한다. 저장소 값이 고장 난 버전이면 새 VM도 정상이 되지 않으므로, 기다리지 말고 SSH가 되는 대로 이전 커밋으로 다시 실행한다.
  - 앱 VM은 끄지 않는다. 한 대뿐이라 끄면 사용자 앱이 모두 끊긴다. `liftoff-infra` `docs/4-app-vm.md` 12의 비상 절차로 VM 안에서 고친다.
- 로드 밸런서는 `/readyz`로 서버를 고르므로 `/readyz`가 없는 `dfaf9a2` 앞 버전은 출시하거나 롤백하지 않는다. 첫 서버가 정상이 되지 않아 출시가 실패한다.
- 반영과 태그는 끝났는데 Deployment 기록만 실패하면 실행이 "반영 완료·기록 미확정"으로 실패한다. 같은 커밋으로 다시 실행하면(이미 반영된 VM도 재시작·확인을 거친다) 기록과 태그가 맞춰진다.
- 로드 밸런서가 새 서버를 정상으로 본 뒤 다음 서버를 바꾸므로 요청이 끊기지 않는다. 서버가 한 대뿐이면 재시작하는 동안 짧게 끊긴다.

되돌릴 때는 이미지만 되돌리고 마이그레이션의 Down은 돌리지 않는다. Down은 되살릴 수 없는 기록까지 지운다. 이전 이미지로 되돌리기 전에는 다음을 확인한다.
- 새 버전이 적용한 DB 마이그레이션이 이전 이미지와 호환되는지 본다.
- 이전 버전이 모르는 기능은 모든 서버에서 먼저 끄고, 그 기능이 이미 시작한 작업이 끝났는지 확인한다.
- 환경 변수를 모르는 버전(마이그레이션 `0033` 이전)으로 되돌리면 변수가 있는 앱의 새 배포가 변수 없이 뜨고, `PORT`로 정한 포트를 잊어 앱을 만들 때 정한 포트로 연결한다. 이미 서비스 중인 앱도 프록시를 다시 연결하면 그 포트를 쓴다. 저장한 값은 DB에 남아 새 버전으로 돌아오면 다시 쓴다. 변수가 있는 앱은 `SELECT name FROM apps WHERE env_version_id IS NOT NULL`로 찾는다.

`production` environment(배포 브랜치 main만)와 출시 신원 비밀(`RELEASE_GCP_WORKLOAD_IDENTITY_PROVIDER`, `RELEASE_GCP_SERVICE_ACCOUNT`, `RELEASE_AWS_ROLE_ARN`) 설정, 클라우드별 확인 명령은 `liftoff-infra` 저장소의 `docs/`에 있다.

## 화면 공개와 되돌리기
main에서 검사를 통과하면 main-ci가 그 커밋의 화면을 버킷의 `releases/<커밋>/`에 올린다. 입력이 바뀌지 않은 화면은 다시 올리지 않고, 공개는 auto-release가 서버와 에이전트를 출시한 뒤에 한다(위 "자동 출시"). 아래는 손으로 고를 때다.

1. 공개할 커밋의 성공한 main-ci 중 push·dispatch 실행 요약에 적힌 화면 커밋을 쓴다(주간 실행은 출처 요약이 없다). 성공한 main-ci가 없는 커밋은 고르지 않는다.
2. GitHub Actions의 web-release를 main에서 실행하고 커밋 SHA 40자리를 넣는다. 이전 커밋을 넣으면 되돌리기다.

   ```sh
   gh workflow run web-release.yml --ref main -f commit=<커밋 SHA>
   ```

3. 끝나면 `https://app.mainship.cloud/version.txt`가 고른 커밋인지 확인한다.

- 새 API가 필요한 화면은 서버를 먼저 갱신한 뒤 공개한다. 되돌릴 때는 화면을 먼저 되돌리고 서버를 되돌린다.
- 공개 중간에 실패하거나 끊기면 공개 전의 화면으로 되돌리고 실패로 남는다. 결과는 `production-web` Deployment에 남는다.
- 버킷의 `assets/`와 `releases/`는 지우지 않는다. 이미 열린 탭과 되돌리기가 쓴다.
- 화면이 새 외부 주소를 쓰면 공개하기 전에 `liftoff-infra`의 CSP에 먼저 더한다.

버킷, 주소, Actions 비밀 등록과 확인 명령은 `liftoff-infra` 저장소의 `docs/`에 있다.

## CodeBuild와 ECR 적용
적용 절차는 `liftoff-infra`의 `docs/5-image-build.md`에 있다.
- 빌드 방식(`LIFTOFF_BUILDER=aws`)은 에이전트와 서버를 모두 준비한 뒤 마지막에 켠다. 먼저 켜면 에이전트가 ECR 이미지를 받지 못해 배포가 실패한다.
- 레지스트리 인증 파일과 웹 ID 토큰 파일은 파일이 아니라 **폴더**를 컨테이너에 붙인다. 그래야 호스트가 파일을 원자적으로 교체했을 때 새 파일이 보인다.
- CodeBuild로 빌드하면 빌드하는 동안과 CodeBuild 한도를 기다리는 동안에도 서버의 동시 배포 자리(`LIFTOFF_MAX_DEPLOYMENTS`)를 쓴다. 자리가 모두 차면 빌드가 필요 없는 롤백도 기다린다.

에이전트가 빌드한 이미지는 ECR에 올라가지 않으므로 빌드한 머신에 남아 있는 동안만 롤백할 수 있다. 앱 저장소에는 ECR 수명 주기 정책을 설정하지 않는다. Liftoff가 보관할 다이제스트를 제외하고 정리 대상과 게시한 지 1시간이 지난 이미지를 정리한다.

종료 신호를 받은 서버는 `/readyz`에 503으로 답하고, 진행 중인 배포가 없어도 `LIFTOFF_SHUTDOWN_DRAIN`(기본 30초) 동안 요청을 계속 처리한다. 로드 밸런서가 서버를 뺀 시점을 서버는 알 수 없으므로, 이 값을 로드 밸런서가 빼는 데 걸리는 시간보다 길게 둔다. 앞에 로드 밸런서가 없으면 0으로 두어도 된다. `/readyz`는 DB를 보지 않는다. DB가 잠깐 흔들릴 때 모든 서버가 함께 빠지지 않게 하려는 것이다.

서버를 멈출 때는 강제 종료까지 `LIFTOFF_SHUTDOWN_GRACE`(기본 2분)와 `LIFTOFF_SHUTDOWN_DRAIN` 중 긴 값보다 1분 이상 길게 기다린다(`docker stop -t 180`). 서버는 빌드를 기다리던 배포를 바로 넘기고, 컨테이너 실행과 전환 중인 배포는 그 한도까지 기다린다. CodeBuild 빌드는 멈추지 않고 계속 돈다. 두 시간은 함께 흐르고, 그 뒤 이미 받은 요청을 최대 50초 기다린다.

배포 중에 서버나 에이전트, 프록시가 재시작되면 다른 서버나 다시 뜬 서버가 그 배포를 이어받아 끝낸다. 도는 중인 빌드는 이어서 기다리고, 잃은 빌드는 새로 한다(`the build was lost; building the same deployment again` 경고). 빌드가 끝난 뒤 재시작되면 확인 중으로 두고 실제 트래픽 전환 여부를 본다. 전환됐으면 성공으로 끝내고, 아니면 진행 중으로 되돌려 남은 단계를 잇는다(`traffic was not switched; continuing the interrupted deployment` 경고). 새 빌드와 다시 띄우기를 합쳐 5번까지 하고, 그래도 중단되면 Liftoff 쪽 문제로 실패한다. 전환 명령의 결과를 잃으면 판정 기한(헬스체크 대기와 드레인 시간에 20초를 더한 시간)까지 확인 중으로 남을 수 있다.

AWS 빌드를 끌 때는 모든 서버에서 `LIFTOFF_BUILDER`를 비워 에이전트 빌드로 전환한다. 이때 ECR 정리는 멈춘다. 이미 게시한 이미지로도 롤백할 수 있도록 레지스트리 인증 파일 갱신은 유지한다.

## 등록 브랜치의 최신 버전 배포
같은 이름으로 다시 만든 앱에 옛 요청이 적용되지 않게 하려면 토큰 API `GET /apps/{name}`에서 받은 앱 `id`를 설정 변경·최신 배포·롤백·자동 배포 재개·다시 배포 요청에 `?id=42`처럼 붙인다(`POST /apps/blog/deployments?id=42`). 이름과 ID가 다르면 404 `app_not_found`이고, 생략하면 이름만으로 처리한다.

웹훅 전달을 놓쳤다면 토큰 API `POST /apps/{name}/deployments`를 운영 토큰으로 호출한다. 빌드가 시작될 때의 브랜치 HEAD로 배포한다. 모든 서버에 `LIFTOFF_DEPLOY_LATEST_ENABLED=true`를 설정해야 켜지고, 꺼도 이미 접수한 작업의 처리는 계속된다. 사용자 화면의 "최신 커밋 배포"도 같은 설정을 따른다.

배포가 실패했을 때 이력에 커밋 SHA가 있으면 그 기록을 다시 배포하고, 비어 있으면 최신 버전 배포를 다시 요청한다.

자동 배포가 멈춘 앱도 최신 버전 배포를 접수하며 멈춤 상태를 유지한다. 자동 배포를 재개할 때, 보류된 마지막 push보다 뒤에 접수한 최신 버전 배포가 끝나지 않았거나 성공했으면 그 push는 배포하지 않는다. 이 판단은 재개할 때 확정되므로, 그 배포가 나중에 실패해도 push를 자동으로 다시 배포하지 않는다.

## 앱 일시 중지와 삭제
스위치 `LIFTOFF_APP_REMOVAL_ENABLED`는 운영에서 켜져 있다. 꺼도 이미 접수한 일시 중지·삭제의 정리는 계속된다. 삭제를 마친 이름을 다시 쓴 뒤에는 `0017`의 Down이 실패한다.

오래 끝나지 않는 정리(일시 중지 중인데 계속 응답하는 앱, 끝나지 않는 삭제)는 아래로 찾는다. 서버 로그의 `app cleanup deferred`에 까닭이 적힌다. 간격은 연달아 실패할수록 늘어 최대 5분이다.
- `app resources remain: ...`: 지운 뒤에도 남은 경로·컨테이너·이미지·네트워크다. 운영팀이 앱 이미지에 직접 태그를 붙였거나 그 이미지로 라벨 없는 컨테이너를 띄워 두면 지우지 않고 남는다. 그 VM에서 태그나 컨테이너를 지운다.
- `retire command ...: outcome unknown: ...`: 에이전트가 지우다 실패한 것이다. 예를 들어 `remove the app network`는 라벨 없는 조사용 컨테이너가 앱 네트워크에 붙어 있을 때 난다. 그 컨테이너를 네트워크에서 떼거나 지운다.
- `waiting for earlier agent commands`: 같은 에이전트가 허락받은 명령의 결과를 아직 보내지 않은 것이다. 에이전트를 재시작하면 다음 차례에 이어 간다.

```sql
SELECT id, name, taken_down_at, deleted_at, offline_at, wait_reason, retry_after, removal_attempts FROM apps
WHERE delete_finished_at IS NULL AND ((deleted_at IS NOT NULL AND deleted_at < now() - interval '30 minutes')
   OR (taken_down_at IS NOT NULL AND offline_at IS NULL AND taken_down_at < now() - interval '30 minutes')
   OR removal_attempts >= 10);  -- 일시 중지한 뒤 되살아난 경로를 다시 지우다 계속 실패하는 앱
```

## 다시 배포
토큰 API `POST /apps/{name}/deployments/{id}/redeploy`는 끝난 기록의 커밋을 그대로 새로 빌드해 배포한다. 결과(성공·실패·건너뜀·취소)와 종류(롤백 포함)는 묻지 않고, 지금 서비스 중인 커밋이어도 건너뛰지 않는다. 사용자 앱도 브랜치 최신으로 바꾸지 않는다. 커밋이 비어 있는 기록(빌드 전에 끝난 최신 버전 배포)은 거절되므로 최신 버전 배포를 다시 요청한다.

앞선 작업이 있으면 받아 대기시킨다. 대기는 push·최신 버전 배포와 함께 앱마다 하나이고, 가장 나중 요청만 남고 앞의 대기는 건너뜀이 된다. 롤백이 끝나지 않았으면 `rollback_unfinished`로 거절한다. 자동 배포가 멈춘 앱에서도 실행되고 멈춤은 그대로다.

## 빌드 로그
두 빌더는 빌드하는 동안 가린 로그를 서버에 보낸다. 에이전트는 명령 API(`POST /agent/v1/commands/{id}/logs`)로, CodeBuild는 신원 증명(아래 `## 비공개 저장소`)으로 `POST /build/v1/log-token`에서 받은 토큰으로 `POST /build/v1/logs`에 보낸다. 로그 전송이 실패하거나 느려도 빌드 결과·취소·빌드 시간은 그대로다.

- `LIFTOFF_PUBLIC_URL`: CodeBuild가 로그를 보낼 서버 주소(`https://호스트`, 경로 없음)다. 모든 서버에 같은 값을 넣고, CodeBuild에서 그 주소의 `/build/v1/logs`에 닿아야 한다. 비우면 CodeBuild 빌드는 로그 없이 돌고, 상세에는 실패 출력 끝부분만 보인다. 처리기는 이때도 받는다(아래). 운영 서버는 언제나 이 값을 넣는다. 비공개 저장소의 자격 증명도 이 주소로 받으므로, 비우면 비공개 저장소의 앱은 Liftoff 쪽 문제로 실패하고 서버가 시작할 때 경고를 남긴다. 넣으면 토큰을 받지 못해도 가리기 전 출력을 CodeBuild 기록에 남기지 않는다(아래). 토큰은 그 시도의 로그에 덧붙이는 데만 쓸 수 있고, CodeBuild 콘솔과 `BatchGetBuilds`에는 보이지 않는다.
- **처리기(`liftoff-buildlog`)**: 빌드 스크립트와 로그 처리기가 든 작은 이미지(`Dockerfile`의 `buildlog` 타깃, 바이너리 `/liftoff-buildlog` 하나)다. 빌드 시작 요청의 크기에 상한이 있어(CodeBuild는 25,600자) 요청에는 처리기를 받아 실행하는 부분과 클라우드별 함수만 싣는다. main-ci가 처리기 이미지를 먼저 만들고 그 다이제스트를 서버 이미지에 넣는다(`LIFTOFF_BUILD_LOG_HELPER_DIGEST`). 서버는 `LIFTOFF_AWS_BUILD_LOG_HELPER_REPOSITORY`(태그 없는 저장소 주소, infra `aws_build.build_log_helper_repository`)와 그 다이제스트로 `저장소@다이제스트` 이미지를 CodeBuild에 넘기고, 내용은 Docker가 받으면서 확인한다. 둘 중 하나가 없거나 형식이 틀리면 `LIFTOFF_BUILDER=aws`인 서버는 시작하지 않는다. 서버마다 자기 버전의 처리기를 가리키므로 서버를 바꾸는 동안에도 요청과 처리기의 스크립트가 맞는다. 처리기 이미지는 빌더의 레지스트리에 올린다(지금은 ECR `liftoff-buildlog`, 비밀 `PUBLISH_AWS_BUILDLOG_REPOSITORY`). 태그는 다이제스트의 64자다. 태그가 없는 이미지는 저장소가 7일 뒤 지운다. main-ci는 서버 이미지에 든 다이제스트가 처리기 이미지와 다르면 둘 다 올리지 않는다. main-ci는 처리기 이미지를 먼저 올린 뒤에야 서버 이미지를 게시하므로, 처리기 게시가 실패한 커밋의 서버는 출시할 수 없다. `publish (server)`를 다시 돌려 채운다.
- CodeBuild는 `pre_build`에서 CodeBuild 역할로 ECR에 로그인해 처리기 이미지를 받고(`docker pull`·`create`·`cp`, 한 번에 60초, 모두 합쳐 120초 안에서 최대 5번), 처리기의 스크립트로 빌드마다 하나 뜨는 전송 프로세스(`serve`)를 띄운다. 받는 방법만 클라우드별 빌더(`internal/awsbuild/start_adapter.sh`의 `fetch_helper`)가 알고, 빌드 스크립트의 나머지(`internal/buildscript/`)와 처리기·가림·전송 규약은 클라우드와 무관하다. build 단계의 명령은 처리기(`run`)가 자식으로 실행해 종료값·시간 초과를 직접 재고(로컬 빌더와 같다), 가린 줄을 로그 폴더의 스풀(빌드 전체 4MiB, 넘으면 오래된 것부터 버리고 번호를 건너뜀)에 덧붙이고 `serve`가 따라 읽어 보낸다. `run`과 가릴 값 등록은 `serve`에 묻거나 기다리지 않는다: 가릴 값은 로그 폴더의 `secrets`(0600), 개인 키 상태는 `state` 파일로 명령 사이에 넘긴다. `serve`는 번호와 4MiB 큐를 메모리에 두고 명령 사이에도 보낸다. 넘기기가 밀리면 줄을 버리고 번호를 건너뛰며(받지 못한 부분으로 보인다) 명령을 막지 않는다.
- 가림·분류는 처리기가 에이전트와 같은 `deploy.LogStream`으로 한다(로그인 값, 로그 토큰, 레지스트리와 그 인코딩, 형식 규칙, 여러 줄 개인 키, 64KiB 줄 나누기). 로그인 값은 로그인할 때마다 로그 폴더의 가릴 값 파일에 덧붙인다. 실패 분류는 로컬 빌더처럼 원문의 마지막 2000바이트로 하고, CodeBuild에는 분류 코드와 가린 요약만 남는다(`LIFTOFF_FAILURE_CLASSIFIED=1`). 서버는 그 코드를 그대로 쓰고 요약만 다시 가린다. 가리기 전 출력은 빌더 밖으로 나가지 않는다.
- **처리기를 쓰지 못한 빌드**: 처리기를 끝내 받지 못하거나 실행하지 못하면 소스를 받기 전에 실패한다. 처리기 `run`이 도중에 죽으면 그 명령이 출력 없는 일반 문구(`docker build failed` 등)로 실패한다. 둘 다 Liftoff 쪽 실패로 보아 빌드 시간 사용량을 면제한다. 토큰을 받지 못했거나 로그 서버가 멈춰도 처리기는 받으므로 결과·사유 코드·요약은 로그를 끈 빌드와 같다. 서버는 `build helper failed` 경고를 `deployment_id`·`build_id`·`reason`과 함께 남긴다. `reason`은 `fetch_failed`(받지 못함), `fetch_timeout`(시간 초과), `prepare_failed`(실행하지 못함), `not_prepared`(준비 단계가 돌지 않음), `run_failed`(도중에 죽음)다. 이 경고가 이어지면 처리기 이미지 게시와 레지스트리 권한을 확인한다.
- **`serve`가 죽거나 멈춤**: 명령은 그대로 가려 스풀에 쓰고 결과·사유 코드·요약은 같다. 멈췄다가 다시 돌면 그동안의 줄을 빠짐없이 보낸다. 끝까지 돌지 않으면 끝 표시가 없어 받지 못한 부분이 있다고 보인다. build 단계 시간은 늘지 않는다.
- **로그인 값을 등록하지 못함·가릴 값 파일을 읽지 못함**: 그 명령부터 로그를 넘기지 않고(소켓 이름을 `s.halted`로 바꾼다) 요약도 남기지 않는다. 결과·사유 코드는 같다.
- **빌드가 끝날 때 로그가 다 가지 못함**: post_build가 분류 단어만 내보내고 서버가 `build log incomplete` 경고를 `deployment_id`·`build_id`·`reason`과 함께 남긴다. `token_missing`(로그 토큰을 받지 못해 아무것도 보내지 않음), `serve_missing`(전송 프로세스가 뜨지 못함), `serve_dead`(죽음), `serve_unresponsive`(멈춤), `log_halted`(로그를 끊음·끝나지 않은 명령), `log_dropped`(4MiB 상한으로 버림), `log_unsent`(서버가 받지 않음·기한 안에 못 보냄). `token_missing`이 이어지면 같은 때의 신원 확인 경고(`## 비공개 저장소`)와 공개 주소를, `serve_*`가 이어지면 처리기 이미지와 빌드 머신 자원을, `log_unsent`가 이어지면 공개 주소·로그 API를 확인한다.
- 빌드 시간 사용량 구간은 `pre_build`가 끝난 때부터 build 단계가 끝난 때까지다(로그를 끈 빌드도 같다, 준비·정리 시간은 넣지 않는다). 로그 토큰 받기(최대 120초)도 `pre_build`라 들지 않는다. 두 시각은 실제 시각이라 사용량의 주기는 build 단계가 실제로 끝난 때를 따른다. `pre_build` 끝을 모르면 기존처럼 시작에서 대기열 시간만 뺀다. CodeBuild는 남은 로그와 끝 표시를 `post_build`에서 최대 약 10초 보낸다. `post_build` 중에 멈춘 빌드는 build 단계가 남긴 결과로 사용량을 정하고, 결과를 읽지 못하거나 Liftoff 쪽 실패면 면제한다.
- 한 배포의 로그는 4MB까지 남기고, 넘으면 앞부분부터 줄 단위로 버린다. 배포가 끝나고 2분 뒤에 온 조각은 버린다.
- 끝난 지 30일이 된 배포는 로그와 출력 끝부분(실패 사유 세부값, 실패 문구 속 출력)을 바로 내지 않고, 각 서버가 1시간마다 돌리는 정리가 1000건씩 지운다. 배포 기록·결과·사유 코드·빌드 시간 사용량은 남는다. 정리는 서버 여러 대가 함께 돌려도 한 대만 지운다.

서버를 이전 이미지로 되돌려도 서버가 자기 처리기를 가리키므로 처리기는 따로 되돌릴 것이 없다(처리기 저장소는 최근 100개를 남긴다). `0023`의 Down은 저장한 로그를, `0025`의 Down은 로그를 지운 배포의 단계 기록을 지운다.

## 자동 빌드
Dockerfile이 없는 저장소는 Railpack으로 빌드한다. 버전은 `internal/autobuild/autobuild.go`의 `Image` 하나이고, 에이전트와 처리기(`liftoff-buildlog`)에 들어 있어 Liftoff를 출시할 때만 바뀐다.

### Railpack 올리기
1. `Image`의 태그와 다이제스트를 바꾼다(`docker buildx imagetools inspect ghcr.io/railwayapp/railpack-frontend:<버전>`).
2. 실패를 Railpack과 mise의 문구로 가르므로(`internal/autobuild/classify.go`) `make e2e RUN='^TestAutoBuild'`로 사유가 그대로인지 본다. 네트워크가 끊겼을 때의 문구는 시험이 만들 수 없으니, 감지 컨테이너에서 `mise-versions.jdx.dev`와 `nodejs.org`를 함께 끊어 직접 본다.
3. 모든 언어를 배포해 본다: `LIFTOFF_E2E_ALL_LANGUAGES=1 make e2e VERBOSE=1 RUN='^TestAutoBuild(Languages|Rails|GradleAnswers)$$'`, 이어서 같은 명령에 `RUN='^TestAutoBuildJavaProjects$$'`(약 45분). Railpack이 새 기본 이미지를 쓰면 이 시험이 알린다. 그러면 `classify.go`의 `railpackImages`에 더한다. 빠뜨리면 그 이미지를 받지 못한 것이 다시 시도되지 않는다.
4. `internal/autobuild`의 `project.go`와 `java.go`의 보완이 아직 필요한지 본다. Railpack의 기본 JDK가 바뀌었으면 `defaultJDK`와, 그 JDK에서 돌지 못하는 Gradle에 줄 JDK(`gradleJDK`)를 고친다. 시작 명령의 모양이 바뀌었으면 실행 이미지에서 SDK와 JDK를 뺄지 정하는 `builtApp`도 고친다(맞지 않으면 앱은 돌지만 이미지가 커져 `TestAutoBuildLanguages`가 실패한다). 새 언어가 생겼으면 이어 쓸 언어 목록(`languageNames`)에 더한다.

언어 버전을 저장소에 적지 않은 앱은 Railpack을 올려도 전에 쓰던 버전(패치 번호까지)을 쓴다. **언어의 보안 패치를 받으려면 저장소에 버전을 적어야 한다**(예: `package.json`의 `engines.node`를 `24`로 적으면 빌드할 때마다 그 안의 최신 패치를 쓴다). 앱이 쓰는 버전은 `deployments.build_packages`에 있다(Gradle이 스스로 받은 JDK는 패치가 다를 수 있고, 실제 버전은 빌드 로그의 `Runtime JDK`에 있다).

### 외부에서 받는 것
빌드 머신에서 아래에 닿아야 한다. 받지 못하면 2분 안에서 5번까지 시도하고, 그래도 안 되면 Liftoff 쪽 문제로 끝난다(사유 `liftoff`, 사용량 면제). 같은 때 여러 앱이 이렇게 실패하면 이 가운데 하나가 멈춘 것이다.
- `ghcr.io/railwayapp`: Railpack과 빌드·실행 기본 이미지. PHP는 Docker Hub의 `dunglas/frankenphp`도 받는다.
- `github.com/jdx/mise`, `mise-versions.jdx.dev`: 언어를 설치하는 도구와 언어 버전 목록(고를 수 있는 JDK의 목록 포함).
- 언어를 내려받는 곳(`nodejs.org`, GitHub의 언어별 릴리스, JDK 배포사 등)과 패키지 저장소. Gradle(`services.gradle.org`)과 Maven Central도 여기에 든다. 이미지를 만드는 중의 설치 실패는 사용자 코드의 빌드 실패로 본다.

### 배포 순서와 되돌리기
- 서버만 새 버전이고 에이전트가 이전 버전이면, 에이전트가 빌드하는 서버에서는 Dockerfile이 없는 앱의 배포가 "Dockerfile 없음"으로 실패한다. 에이전트까지 올리면 된다. CodeBuild를 쓰는 서버는 처리기를 함께 바꾸므로 바로 된다.
- 이전 서버(마이그레이션 `0038` 이전)로 되돌리면 Dockerfile이 없는 커밋의 새 빌드만 실패한다. 서비스 중인 앱, 롤백, 재개는 그대로다. 사용자가 고른 배포 방법은 무시되고 이전 규칙대로 배포된다. `0038`의 Down은 언어 버전과 고른 방법을 지운다.

## 비공개 저장소
빌더는 소스를 받기 직전에 서버에서 저장소 자격 증명을 받는다. 에이전트는 `POST /agent/v1/commands/{id}/source-credential`, CodeBuild는 빌드 역할로 서명한 신원 증명으로 `POST /build/v1/source-credential`을 부른다. 서버는 그 증명을 AWS STS(`sts.<리전>.amazonaws.com`)에 보내 확인하고 `codebuild:BatchGetBuilds`로 도는 중인 빌드인지 본다. CodeBuild 콘솔에는 요청할 주소만 보인다. 빌드 역할은 CodeBuild만 맡을 수 있어야 한다(infra의 신뢰 정책). `could not verify the build identity` 경고가 이어지면 서버에서 STS에 닿는지와 CodeBuild 조회 권한을 확인한다. `refused the build identity` 경고는 거절한 까닭(서명, 세션 이름, 역할, 끝난 빌드)을 `error`에 남긴다. `not a signed caller identity request`는 빌드가 증명을 만들지 못했을 때(`aws eks get-token` 실패)도 남는다. 신원을 인정받지 못한 빌드는 인증 없이 소스를 받으므로, 공개 저장소의 앱은 배포되고 비공개 저장소의 앱만 Liftoff 쪽 문제로 실패한다. GitHub App의 저장소 권한은 Contents와 Metadata 읽기 그대로다.

## 사용자별 한도
앱 수 `LIFTOFF_USER_APP_LIMIT`, 동시 빌드 수 `LIFTOFF_USER_BUILD_CONCURRENCY`, 한 달 빌드 시간(분) `LIFTOFF_USER_BUILD_MINUTES`는 모든 서버에 같은 양의 정수를 넣는다. 한 사용자만 다르게 하려면 `users` 행의 같은 이름 열(`app_limit`, `build_concurrency`, `monthly_build_minutes`)에 넣고, NULL로 되돌리면 서버 값을 따른다. 상한을 낮춰도 이미 만든 앱과 이미 시작한 빌드는 그대로다.

```sql
SELECT id, github_login FROM users WHERE github_login = '<GitHub 로그인>';
UPDATE users SET build_concurrency = 3, monthly_build_minutes = 1000 WHERE id = <사용자 ID>;
UPDATE users SET app_limit = NULL, build_concurrency = NULL, monthly_build_minutes = NULL WHERE id = <사용자 ID>;
-- 모든 사용자의 지금 주기(가입한 날부터 한 달씩, 한국 시간) 사용량. limit_minutes가 비어 있으면 서버 값을 따른다.
SELECT u.id, u.github_login, u.monthly_build_minutes AS limit_minutes, coalesce(sum(d.build_minutes), 0) AS used_minutes
FROM users u
CROSS JOIN LATERAL (SELECT max(day) AT TIME ZONE 'Asia/Seoul' AS start FROM (
  SELECT date_trunc('day', u.created_at AT TIME ZONE 'Asia/Seoul') + make_interval(months => n) AS day
  FROM generate_series(0, 1200) n) days WHERE day <= now() AT TIME ZONE 'Asia/Seoul') period
LEFT JOIN apps a ON a.owner_id = u.id
LEFT JOIN deployments d ON d.app_id = a.id AND d.build_charge = 'charged' AND d.build_charged_at >= period.start
GROUP BY u.id ORDER BY used_minutes DESC;
-- 아직 끝나지 않은 빌드가 쥔 자리
SELECT d.id, a.name, d.status, d.build_started_at, d.external_build_id, d.external_build_until FROM apps a JOIN deployments d ON d.app_id = a.id
WHERE a.owner_id = <사용자 ID> AND d.build_started_at IS NOT NULL AND d.build_finished_at IS NULL;
```

외부 빌드를 예약한 직후 서버가 강제로 꺼지면 빌드 ID 없이 예약만 남는다. 그 배포는 이어받은 서버가 바로 새로 빌드하지만, 이어받기 전에 취소하면 그 자리가 `external_build_until`까지 잡힌다. 그 사용자가 배포하지 못하면 위 쿼리로 확인하고, `build_concurrency`를 잠시 올렸다가 그 시각이 지나면 원래 값으로(따로 준 값이 없었으면 NULL로) 되돌린다.

`0021`의 Down은 쌓인 사용량과 사용자별 한도를 지운다.

## GitHub 로그인
로그인과 저장소 연결에 필요한 설정에는 GitHub App 개인 키와 웹훅 비밀값도 포함된다. 하나라도 없거나 형식이 틀리면 서버가 시작하지 않는다. 모든 서버 인스턴스에 같은 값을 넣는다.

### GitHub App 만들기
개발용과 운영용을 따로 만든다. GitHub의 Settings → Developer settings → GitHub Apps에서 다음과 같이 정한다.
- Redirect URI: `<화면의 주소>/api/auth/github/callback`. GitHub 문서에는 Callback URL로 나온다.
- Setup URL은 `<화면의 주소>/apps/new`로 하고 `Redirect on update`를 켠다. 저장소를 고르거나 바꾼 사용자가 Liftoff로 돌아온다.
- `Request user authorization (OAuth) during installation`은 끈다. 켜면 Setup URL을 쓸 수 없다.
- Repository permissions는 Contents 읽기와 GitHub가 함께 켜는 Metadata 읽기만 둔다.
- Webhook의 Active를 켜고 Push를 구독한다. 운영용 Webhook URL은 API 주소의 `https://api.mainship.cloud/webhooks/github-app`이다. 화면 주소(`app.mainship.cloud`)는 `/api/`만 서버로 보낸다. 기존 토큰으로 등록한 앱의 `/webhooks/github`는 그대로 둔다.
- Optional features의 `User-to-server token expiration`을 켠다. 끄면 새어 나간 사용자 토큰이 만료되지 않는다.
- 설치 범위는 `Any account`로 한다. `Only on this account`로 두면 다른 사람이 로그인할 수 없다.

만든 뒤 나오는 Client ID(App ID가 아니다)를 `LIFTOFF_GITHUB_CLIENT_ID`에, 새로 만든 client secret을 `LIFTOFF_GITHUB_CLIENT_SECRET`에 넣는다. `LIFTOFF_GITHUB_APP_SLUG`에는 App 주소(`github.com/apps/<이름>`)의 이름을 넣는다. 비밀값은 저장소에 쓰지 않는다.

권한을 더하면 이미 설치한 사용자가 GitHub에서 승인하기 전까지 그 설치에는 새 권한이 없다.

### 사용자 앱 배포 설정
GitHub App에서 만든 RSA 개인 키의 PEM 전체를 base64 한 줄로 인코딩해 `LIFTOFF_GITHUB_APP_PRIVATE_KEY`에 넣는다. Webhook secret은 새로 만들어 GitHub App과 `LIFTOFF_GITHUB_APP_WEBHOOK_SECRET`에 같은 값을 넣는다. 저장소별 웹훅과 비밀값을 나누어 한쪽의 서명으로 다른 쪽에 요청할 수 없게 한다.

### 웹훅 비밀값 교체
서버는 웹훅 서명을 현재 비밀값으로 확인하고, 맞지 않으면 이전 비밀값 하나로 다시 확인한다. 이전 비밀값은 저장소별 웹훅이 `LIFTOFF_WEBHOOK_SECRET_PREVIOUS`, GitHub App 웹훅이 `LIFTOFF_GITHUB_APP_WEBHOOK_SECRET_PREVIOUS`다. 비워 두면 쓰지 않는다. 값이 있는데 앞뒤 공백이나 제어 문자가 있으면 서버가 시작하지 않는다.

GitHub는 비밀값을 하나만 가지므로 서버가 먼저 두 값을 모두 받게 한 뒤 GitHub 쪽을 바꾼다.
1. 모든 서버에서 지금 값을 `_PREVIOUS`에, 새 값을 현재 변수에 넣고 다시 시작한다. 한 대라도 빠지면 그 서버는 교체 뒤의 웹훅을 거절한다.
2. GitHub(저장소 웹훅 또는 GitHub App 설정)의 Webhook secret을 새 값으로 바꾼다.
3. 새 값으로 서명한 웹훅이 받아들여지는 것을 확인한 뒤 모든 서버에서 `_PREVIOUS`를 지우고 다시 시작한다. 남겨 두면 이전 값으로 서명한 요청이 계속 통한다.

### 개발용 웹훅 전달
[GitHub의 로컬 웹훅 시험 방법](https://docs.github.com/en/webhooks/testing-and-troubleshooting-webhooks/testing-webhooks)에 따라 [smee.io](https://smee.io/)에서 새 채널을 만들고 개발용 App의 Webhook URL에 채널 주소를 넣는다. 웹훅 본문이 외부 중계기를 거치므로 개발용 시험 저장소에만 쓴다.

`npm install --global smee-client`로 클라이언트를 설치하고 서버와 별도 터미널에서 다음 명령을 실행한다. 서버의 수신 포트를 바꿨다면 `--port`도 맞춘다.

```sh
smee --url '<채널 주소>' --path /webhooks/github-app --port 8080
```

### 암호화 키
`LIFTOFF_ENCRYPTION_KEY`는 DB에 저장하는 사용자의 GitHub 토큰과 앱의 환경 변수를 암호화한다. `openssl rand -base64 32`로 만들고 모든 서버에 같은 값을 넣는다. 서버마다 다르면 다른 서버가 저장한 토큰과 환경 변수를 풀지 못한다.

키를 바꾸거나 잃으면 저장한 토큰을 풀 수 없어 모든 사용자가 GitHub에 다시 연결해야 한다. 로그인은 유지된다. 저장한 환경 변수도 풀 수 없어, 변수가 있는 앱의 새 배포는 주인이 값을 모두 다시 넣을 때까지 실패하고, 그 전 버전으로의 롤백과 재개도 실패한다. 이미 떠 있는 앱은 그대로 서비스된다.

### 화면의 주소와 관리자
- `LIFTOFF_WEB_URL`은 브라우저가 보내는 주소와 글자까지 같아야 한다. 소문자로 쓰고, 끝의 `/`와 기본 포트(`:443`, `:80`)는 적지 않는다. 값을 바꾸면 GitHub App의 Redirect URI도 함께 바꾼다.
- `LIFTOFF_ADMIN_GITHUB_IDS`에는 사용자 이름이 아니라 숫자 ID를 쉼표로 나눠 적는다. `gh api users/<이름> --jq .id`로 확인한다.
- 관리자를 빼려면 모든 서버에서 값을 바꾸고 다시 시작한다. 이전 값으로 실행 중인 서버가 남아 있으면 그 서버에서는 계속 관리자다.

### 로컬에서 화면 띄우기
1. 개발용 GitHub App의 Redirect URI를 `http://localhost:5173/api/auth/github/callback`, Setup URL을 `http://localhost:5173/apps/new`로 한다.
2. `make dev-up` 뒤 `LIFTOFF_WEB_URL=http://localhost:5173`과 나머지 필수 설정으로 서버를 띄운다.
3. `make web-dev`를 실행하고 Chrome이나 Firefox에서 `http://localhost:5173`을 연다. Node.js 버전은 `web/.node-version`에 있다.

`127.0.0.1`로 열거나 Safari를 쓰면 쿠키가 맞지 않아 로그인되지 않을 수 있다. 개발 서버는 `/api`를 `127.0.0.1:8080`으로 넘기므로 서버의 주소를 바꿨다면 `web/vite.config.ts`도 맞춘다.

## 앱별 헬스체크 대기와 종료 대기
앱마다 두 시간을 초 단위로 정할 수 있다. 토큰 API로 등록할 때 정하거나 `PATCH /apps/{name}`로 바꾼다. 사용자 API에는 이 설정이 없다.

- 배포는 진행 중으로 바뀌는 순간의 두 값을 자기 기록에 고정한다. 종료 대기는 컨테이너마다 그것을 만든 배포의 값을 쓰므로, 바꾼 값은 그 뒤에 만든 컨테이너를 멈출 때부터 쓰인다. Kubernetes의 옛 pod와 ECS의 옛 task가 자기 정의의 종료 대기로 끝나는 것과 같다.
- 값을 정하지 않은 앱은 에이전트의 설정을 따른다. 헬스체크 대기는 에이전트의 `LIFTOFF_DEPLOY_TIMEOUT`(기본 30초)이고, 종료 대기는 10초다. 앱에 값을 정하면 그 앱에서는 에이전트의 `LIFTOFF_DEPLOY_TIMEOUT`보다 앱의 값이 우선한다(정하지 않았을 때만 에이전트의 값을 쓰므로, 에이전트에 따로 정한 값이 있는 머신에서는 응답의 기본값(30)과 실제 대기가 다를 수 있다).
- 헬스체크 대기의 상한 300초는 Railway의 기본 대기, 종료 대기의 상한 120초는 AWS ECS Fargate의 `stopTimeout` 상한과 같다.
- 헬스체크 대기가 길수록 실패하는 배포가 끝나기까지 오래 걸리고, 그동안 그 앱의 다음 배포는 기다린다. 서버의 종료 유예(`LIFTOFF_SHUTDOWN_GRACE`)보다 오래 걸리는 배포는 확인 중으로 남고, 다른 서버나 다시 뜬 서버가 이어서 끝낸다.

## 설정을 바꿀 때
### 앱 메모리 한도
`LIFTOFF_APP_MEMORY`를 낮추기 전에 머신마다 앱 컨테이너의 최대 메모리 사용량을 확인한다. `docker stats`는 그 순간의 값만 보여 주므로, 부하가 가장 컸던 때의 지표나 대표 부하에서 지켜본 최댓값을 본다. 한도가 최대 사용량에 가까우면 앱이 배포 직후 메모리 부족으로 종료되고 다시 시작되기를 되풀이할 수 있다. 바꾼 값은 앱의 다음 배포부터 걸린다.

### 앱 도메인
에이전트를 처음 연결하기 전에 모든 서버 인스턴스에 같은 `LIFTOFF_APP_DOMAIN` 값을 설정한다. 운영 중 값을 바꾸거나 되돌릴 때는 모든 서버 인스턴스에 같은 값을 적용하고 이전 값으로 실행 중인 서버가 모두 내려간 뒤 앱마다 다시 배포한다. 각 앱의 토큰 API `GET /apps/{name}` 응답에서 `host`가 변경한 설정과 일치하고, 그 주소가 재배포한 커밋 SHA로 응답하면 전환이 완료된 것이다.

### DB 연결 수
서버 인스턴스 하나는 DB 연결을 기본 6개까지 쓴다. 풀 5개와, 알림을 받는 LISTEN 연결 1개다. LISTEN 연결은 `pg_stat_activity`에서 `application_name`이 `liftoff-listen`인 행이고, 끊겨 있는 동안에는 새 일을 최대 15초 늦게 시작한다. 풀 상한을 바꾸려면 `LIFTOFF_DATABASE_URL`에 `pool_max_conns`를 붙인다(예: `...?sslmode=require&pool_max_conns=16`). 연결 예산은 다음을 맞춘다.
- 서버 수 × (풀 상한 + 1) + 동시에 시작하는 서버 수(서버마다 시작할 때 마이그레이션 연결을 하나 더 연다. 다른 서버의 마이그레이션 잠금을 기다리는 동안에도 쥔다) + 관리용 접속 + 같은 DB 인스턴스에 붙는 그 밖의 접속(다른 데이터베이스 포함. `pg_stat_activity`에서 `datname`이 있는 행으로 확인한다)
- 이 합이 `max_connections`에서 `superuser_reserved_connections`(기본 3)와 `reserved_connections`(PostgreSQL 16부터, 기본 0)를 뺀 값보다 작아야 한다.

Cloud SQL의 `max_connections` 기본값은 등급의 메모리로 정해지고(`db-f1-micro`는 25), 플래그로 바꿀 수 있다. 실제 값은 `SHOW max_connections;`, `SHOW superuser_reserved_connections;`, `SHOW reserved_connections;`(16부터)로 확인한다.

### 명령 침묵 한도
서버에서 `LIFTOFF_COMMAND_SILENCE`를 바꾸면 에이전트에도 같은 값을 설정한다. 에이전트는 결과 전송에 성공하거나 포기한 명령의 ID를 이 기간 동안 무시한다. 서버는 이 시간(기본 20초) 동안 폴링이 없는 에이전트를 끊긴 것으로 보고 새 일을 시작하지 않는다.

서버는 줄 명령이 없는 폴링을 최대 5초 붙잡는다. 침묵 한도를 20초보다 줄이면 붙잡는 시간도 그 4분의 1로 줄고, 늘려도 5초를 넘지 않는다. 침묵 한도는 15초 이상으로 둔다. 더 짧으면 폴링 하나가 제한 시간(10초)까지 멈추기만 해도 에이전트가 끊긴 것으로 보일 수 있다. 에이전트와 서버 사이의 프록시나 로드 밸런서의 요청 제한 시간은 붙잡는 시간보다 길어야 한다. 짧으면 폴링이 매번 실패해, 명령을 늦게 받거나 에이전트가 끊긴 것으로 보일 수 있다.

### 동시 실행 수
서버 상한은 인스턴스별이다. 머신 하나에서 동시에 실행되는 명령 수의 전체 상한은 서버 수와 상관없이 에이전트의 `LIFTOFF_MAX_COMMANDS`가 지킨다.

## 서비스 중인 컨테이너 점검
에이전트는 10초(`LIFTOFF_REPORT_INTERVAL`)마다 머신의 앱 전체의 컨테이너 상태와 프록시의 대상을 서버에 보고한다. 서버는 기록과 다른 앱만 점검해 고치고, 같은 앱은 30초(`LIFTOFF_PROXY_CHECK_INTERVAL`)가 지나야 다시 점검한다. 보고 간격의 2.5배(기본 25초, 점검 간격보다 길어지지는 않는다) 동안 보고가 없는 머신은 앱마다 점검 간격에 한 번씩 점검한다. 보고 간격이 점검 간격보다 길면 보고 사이마다 앱별 점검이 돌아오므로 그보다 짧게 둔다. 이전 에이전트는 보고하지 않아 늘 앱마다 점검한다.

에이전트가 Docker나 프록시를 읽지 못하면 보고하지 않고 에이전트 로그에 `state report failed`를 남긴다. 바꿀 앱을 다른 일이 잠그고 있어 건너뛰었을 때도 `state report failed`(409)를 남기고 1~3초 뒤 다시 보고한다. 머신이 마지막으로 보고한 때는 `machines.reported_at`이다.

컨테이너는 `unless-stopped` 재시작 정책으로 띄우지만, Docker 데몬이 비정상 종료되거나 누가 `docker stop`으로 멈추면 멈춘 채 남는다. 그동안 프록시는 대상을 그대로 갖고 502로 답한다.

자동 재시작은 기본으로 꺼져 있고, 모든 서버에 `LIFTOFF_CONTAINER_RESTART_ENABLED=true`를 설정하면 켜진다. 꺼도 컨테이너 상태는 계속 관측한다.

토큰 API `GET /apps/{name}`의 컨테이너 상태에 따라 이렇게 한다.
- `stopped`: 자동 재시작이 켜져 있고 프록시의 대상이 그 컨테이너일 때만 서버가 다시 시작한다(앱마다 1분에 한 번). 대상이 다르거나 조회하지 못하면, 또는 대기 중인 배포·롤백이 있으면 시작하지 않는다.
- `missing`: 새로 만들지 않는다. 다시 배포하거나 롤백한다.
- `dead`: Docker가 지우다 실패한 컨테이너다. `docker rm`으로 정리한 뒤 다시 배포하거나 롤백한다.
- `paused`: 점검은 풀지 않는다. 끝났는지 모르는 전환을 막으려고 Liftoff가 멈춘 것일 수 있다. 이력에 확인 중인 작업이 있으면 확정을 기다리고, 없으면 `docker unpause`로 풀거나 다시 배포하거나 롤백한다.

재시작 요청의 결과가 확실해질 때까지 그 앱의 다음 배포·롤백은 기다린다. 에이전트가 결과를 끝내 알리지 못하면 약 2분 뒤 결과 모름으로 확정하고 진행한다.

확인 시각(`checked_at`)은 이 상태를 점검이나 보고로 마지막으로 확인한 때다. 정상이면 보고마다 새로워진다. 점검할 앱, 서버가 차례를 잡고 점검·배포하는 앱, 일시 중지·삭제를 요청한 앱, 보고된 상태가 기록과 다른데 아직 적지 못한 앱은 보고 시각을 쓰지 않고, 기록된 상태를 마지막으로 적은 때를 보인다.

상태는 에이전트가 실제로 읽은 값만 적는다. 다시 시작한 뒤 상태를 읽지 못했으면 `stopped`가 남는다. 프록시 컨테이너를 조회하지 못하면 확인 시각이 그대로다. 앱의 대상만 읽지 못하면 상태와 확인 시각은 새로 적지만 다시 시작하지 않는다.

## 앱 컨테이너 실행 조건
앱 컨테이너는 `no-new-privileges`로 실행한다. 컨테이너 안에서 `sudo`, `su`나 setuid 실행 파일로 권한을 올리는 앱은 그 부분이 동작하지 않는다. 시작할 때 root에서 다른 사용자로 내려가는 것(`gosu`, `su-exec`, `USER`)은 그대로 된다. 이런 앱을 그 머신에서 띄워야 하면 에이전트에 `LIFTOFF_APP_ALLOW_PRIVILEGE_ESCALATION=true`를 설정하고 다시 시작한다. 그 머신의 모든 앱에 적용되며 이미 실행 중인 컨테이너는 바뀌지 않고, 다음 배포·롤백부터 걸린다. 롤백도 같은 실행 경로를 쓰므로, 이 설정을 켜기 전에는 그런 앱을 롤백으로도 되살릴 수 없다. Docker의 `--init`은 넣지 않는다. 자체 init이 PID 1이어야 하는 이미지(s6-overlay 등)가 시작하지 못하기 때문이다. 자식 프로세스를 거두거나 신호를 넘겨야 하는 앱은 이미지에 tini 같은 init을 넣는다.

## 머신 설정 전제
Liftoff는 앱마다 Docker 네트워크를 하나씩 만든다. 아래 항목은 `liftoff-infra/app-runtime/aws/cloud-init.yaml`에서 설정한다.
- 앱 네트워크가 많아지면 Docker의 기본 주소 대역이 모자라 새 앱을 띄우지 못한다(배포가 실행 단계에서 실패한다). 앱 수에 맞춰 `/etc/docker/daemon.json`의 `default-address-pools`를 넓힌다.
- 컨테이너 로그는 Docker가 회전하지 않으면 디스크를 계속 쓴다. 로그 드라이버의 `max-size`와 `max-file`을 정한다.
- 빌드 캐시는 에이전트가 정리하지 않는다. 주기적으로 `docker builder prune`을 돌린다. 자동 빌드가 앱마다 나눠 쓰는 캐시 폴더도 이것으로 지워진다.
- 디스크는 `앱 수 × (LIFTOFF_IMAGE_RETAIN + 1) × 이미지 크기`로 잡는다. 자동 빌드한 이미지는 정적 사이트·Go·Rust가 약 0.2GB, 그 밖은 0.5~1.2GB다(압축을 푼 크기, 2026-12-26 예제 기준). 자동 빌드는 빌드마다 층을 새로 만들어 기본 이미지 말고는 나눠 쓰지 않는다. 여기에 `docker builder prune`을 돌리는 간격 동안 쌓이는 빌드 캐시를 더한다. 자동 빌드의 캐시는 앱의 캐시 폴더 말고는 다시 쓰이지 않아 빌드마다 이미지만큼 는다고 본다.

이미지 정리는 앱의 라벨(`dev.liftoff.app-id`)이 붙은 이미지만 대상이다. 라벨이 없는 이미지는 지우지 않는다. 자동 빌드의 라벨 없는 중간 이미지(`liftoff-auto-build`)는 빌드가 끝날 때 지우고, 에이전트가 죽어 남은 것은 그 에이전트가 다시 시작할 때 지운다.

## 롤백과 정리된 이미지
보관 범위를 벗어나 정리 대상이 된 이미지로는 롤백할 수 없다. 이미지가 실제로 지워졌는지와 상관없고, `LIFTOFF_IMAGE_RETAIN`을 늘려도 되살아나지 않는다. 그 커밋으로 돌아가려면 새로 배포한다.
