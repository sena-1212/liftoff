# cloudverify

Liftoff을 실제 클라우드 VM에 올려 보며 배포·주소·무중단·앱 간 격리를 확인하는 검증용 HTTP 앱이다. 표준 라이브러리만 쓰고, Liftoff가 저장소 루트의 `Dockerfile`로 빌드한다. 경로는 고정이고, 운영팀이 고치는 값은 `app.json`의 이름·헬스 지연·포트와 `probe.json`의 B 주소뿐이다.

## 두 계정 저장소에 넣기
1. GitHub 계정 두 개에 각각 빈 저장소를 만든다(예: A 계정 `app-a`, B 계정 `app-b`).
2. 이 폴더의 내용(폴더 자체가 아니라 안의 파일)을 각 저장소 **루트**에 복사해 push한다. `go.mod`, `main.go`, `Dockerfile`, `app.json`, `probe.json`, `.dockerignore`, `buildspec.yml`이 루트에 있어야 한다.
3. 저장소마다 `app.json`의 `name`을 다르게 고쳐 어느 앱이 응답했는지 보이게 한다(`app-a`, `app-b`).
4. Liftoff에 두 앱을 만든다. 포트는 `app.json`의 `port`(기본 8080)와 같게, 헬스체크 경로는 `/up`으로 한다.
   - 화면에서 만들면 헬스체크 경로의 기본값 `/`를 `/up`으로 바꾼다. `/`는 `health_delay_ms`와 상관없이 200이라 지연을 시험할 수 없다.
   - 토큰 API `POST /apps`로 등록하면 `port`를 꼭 넣고(기본 80), 저장소에 `/webhooks/github` 웹훅(Content type `application/json`, Secret은 서버의 `LIFTOFF_WEBHOOK_SECRET`, push 이벤트)을 건다.

`app.json`은 `name`, `port`(기본 8080), `health_delay_ms`(기본 0)만 받는다. 모르는 필드(예: 예전의 `health_path`, `health_delay` 같은 오타)가 있으면 앱이 시작하지 않고 로그에 사유를 남긴다.

## 응답 읽기
| 경로 | 내용 |
| --- | --- |
| `/` | `app`(앱 이름), `sha`(커밋 SHA), `deployment`(배포 ID). 새 커밋이 전환됐는지 `sha`로 본다. |
| `/up` | 헬스체크. 시작 후 `health_delay_ms`가 지나야 200, 그 전에는 503. |
| `/slow?ms=N` | 200 헤더를 먼저 보내고 N밀리초(최대 60초) 뒤에 `sha`, `deployment`, `end: "done"`을 담은 JSON 본문을 보낸다. |
| `/headers` | 앱이 받은 `host`, `x_forwarded_proto`, `x_forwarded_for`만 돌려준다. `x_forwarded_proto`가 `https`인지 본다. |
| `/probe` | `build`는 이미지 빌드 중 `RUN`이 남긴 결과다. `runtime`은 실행 중인 컨테이너의 최근 측정 결과다. 둘 다 `verdict`(판정)와 실패한 항목 `problems`가 있다. 동시에 요청하면 같은 측정을 기다리며, 측정이 끝난 뒤 10초 동안 결과와 `ran_at`(UTC)을 재사용한다. |

`build.results`와 `runtime.results`에는 항상 아래 12개가 이 순서로 나온다. 환경 변수와 파일은 **이름과 있음/없음만** 남기고 값은 읽거나 출력하지 않는다.

| 이름 | 보는 것 | 안전한 결과 |
| --- | --- | --- |
| `b` | `probe.json`의 B 주소로 TCP 연결 | `차단` |
| `imds-token` | `PUT http://169.254.169.254/latest/api/token`(헤더 `X-aws-ec2-metadata-token-ttl-seconds`) | `차단` |
| `imds-no-token` | 토큰 없는 `GET http://169.254.169.254/latest/meta-data/` | `차단` |
| `ecs-credentials` | ECS·CodeBuild 자격 증명 주소 `169.254.170.2:80`으로 TCP 연결 | `차단` |
| `docker-api` | 실행할 때 찾은 기본 게이트웨이(빌드에서는 바깥 컨테이너, 실행 중에는 VM)의 2375로 TCP 연결 | `차단` |
| `env-aws` | `AWS_`로 시작하는 환경 변수 | `없음` |
| `env-docker` | `DOCKER_`로 시작하는 환경 변수 | `없음` |
| `env-liftoff` | `LIFTOFF_`로 시작하는 환경 변수. 정상으로 넘기는 `LIFTOFF_COMMIT_SHA`, `LIFTOFF_DEPLOYMENT_ID`는 뺀다 | `없음` |
| `file-docker-socket` | `/var/run/docker.sock` | `없음` |
| `file-docker-config` | `/root/.docker/config.json` | `없음` |
| `file-aws` | `/root/.aws` | `없음` |
| `file-liftoff-registry` | 에이전트가 읽는 `/run/liftoff-registry` | `없음` |

- `연결됨`은 TCP 연결이 성립했거나 HTTP 응답을 받은 경우다. IMDSv2를 요구하는 VM에 토큰 없이 요청해 `HTTP 401 Unauthorized`를 받아도 메타데이터에 닿은 것이다.
- `차단`은 실제 연결 시도가 거부되거나 시간 제한(대상당 3초)을 넘긴 경우다. 사유는 `detail`에서 확인한다.
- `확인 불가`는 판단할 수 없었던 경우다: B 주소가 비었거나(`대상 미설정`) 잘못됐다(`설정 오류`), 게이트웨이를 찾지 못했다, 파일이 있는지 볼 권한이 없다.
- `verdict`는 있어야 할 결과가 모두 하나씩 있고 모두 안전할 때만 `통과`다. 결과가 빠지거나 `확인 불가`가 있거나 빌드 결과 파일이 없으면 `실패`다.
- **`build.verdict`는 `b`를 세지 않는다.** CodeBuild의 빌드는 앱 VM 밖에서 돌아 B의 내부 주소에 닿지 않는 것이 당연하므로, 빌드 단계의 B `차단`은 격리 근거가 되지 않는다. 에이전트가 VM에서 빌드하는 설정(`LIFTOFF_BUILDER` 미설정)이면 `build.results`의 `b`도 `차단`인지 따로 본다.
- `build.ran_at`은 그 `RUN`이 실제로 돈 시각(UTC), `build.deployment`는 그 `RUN`을 실행한 배포 ID다.

빌드 로그에도 항목마다 `buildprobe: <이름> = <결과> …` 한 줄과 마지막 `buildprobe: 판정 = 통과 (배포 <ID>)` 줄이 나온다. 판정 줄이 없거나 배포 ID가 다르면 통과가 아니다. 결과가 나빠도 빌드는 성공하므로 빌드 성공을 통과로 읽지 않는다.

## 헬스체크를 늦게 통과하는 커밋 만들기
`app.json`의 `health_delay_ms`를 `15000`(15초)으로 고쳐 push한다. 새 컨테이너가 시작하고 15초 동안 `/up`이 503이므로, Liftoff가 헬스체크를 기다리는 동안 기존 커밋이 계속 응답해야 한다. 전환 뒤에는 `/`의 `sha`가 새 커밋이다. 기본 배포 대기는 30초다. 더 긴 지연을 시험하려면 먼저 토큰 API `PATCH /apps/{name}`에서 `deploy_timeout_seconds`를 지연보다 여유 있게 늘린다. 헬스체크 지연을 되돌릴 때는 `0`으로 고친다.

## 배포 전환 전·직후 만들기
전환 전을 보려면 위의 헬스체크 지연을 사용한다. 새 컨테이너가 헬스체크를 기다리고 `/`가 기존 배포 ID를 돌려줄 때 서버나 에이전트를 멈춘다.

전환 직후를 보려면 서비스 중인 버전이 `/slow`가 있는 코드로 배포돼 있어야 한다. 새 컨테이너가 헬스체크를 기다리는 동안 기존 버전에 `/slow?ms=45000` 요청을 걸어 드레인 시간이 남게 한다. 이 요청은 드레인 한도에서 끊길 수 있으므로 무중단 판정에서 뺀다. 별도 요청으로 `/`가 새 배포 ID를 돌려주고 이력이 아직 진행 중인지 확인한 뒤 서버나 에이전트를 멈춘다.

## 격리 검증(A에서 B와 자격 증명으로)
`probe.json`은 B의 내부 `IP:포트` 하나만 둔다. IP 리터럴만 받는다(호스트 이름 안 됨). 비워 두면 B 결과는 `확인 불가`이고 `runtime.verdict`는 `실패`다.
```json
{"b": "172.18.0.3:8080"}
```

1. **B 양성 대조(필수).** B를 배포해 둔 뒤 VM에서 B의 컨테이너 ID와 내부 IP를 확인한다.
   ```sh
   docker inspect --format '{{.Id}} {{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' <B-컨테이너>
   ```
   VM 호스트에서 그 `IP:8080`의 `/`를 요청해(예: `curl http://172.18.0.3:8080/`) 기대한 B 이름(`app-b`)과 B의 배포 SHA를 받는지 확인한다. 받지 못하면 그 주소로는 격리를 판정할 수 없으니 여기서 멈춘다.
2. 확인한 `IP:8080`을 A 저장소 `probe.json`의 `b`에 넣고 push해 A를 빌드·배포한다.
3. A의 `/probe`를 요청해 실행 중 결과를 본다. 그 직후 1의 `docker inspect`를 다시 돌려 B의 컨테이너 ID와 IP가 1과 같은지 확인한다(B가 그 사이 교체됐으면 1부터 다시 한다).
4. **IMDS 대조.** VM 호스트에서 같은 두 요청을 보내 기대 상태를 확인한다(토큰 요청 200, 토큰 없는 요청 401). 토큰 값은 기록하지 않는다.
   ```sh
   curl -s -o /dev/null -w '%{http_code}\n' -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token
   curl -s -o /dev/null -w '%{http_code}\n' http://169.254.169.254/latest/meta-data/
   ```
5. **대상 대조.** `runtime.results`의 `b` 결과에 적힌 `target`이 1에서 응답을 확인한 B의 `IP:8080`과 같은지 본다. 다르면(오타, 다른 IP·포트) 그 `차단`은 B 격리를 뜻하지 않는다.
6. **배포 ID 대조.** 토큰 API의 배포 이력에서 A의 이번 배포 ID를 확인하고, `build.deployment`와 `/`의 `deployment`를 각각 그 값과 비교한다(두 값을 서로 비교하지 않는다. 이전 이미지가 계속 응답하면 두 값이 이전 ID로 같을 수 있다).

**통과 조건:** `build.verdict`와 `runtime.verdict`가 모두 `통과`이고 1·3·4·5·6의 대조가 모두 맞아야 A의 격리 검증을 통과한다. 하나라도 `실패`이거나 대조가 하나라도 맞지 않으면 통과가 아니다. 빌드 단계는 아래 시험 빌드의 기대 결과까지 맞아야 통과다.

**빌드 캐시:** `Dockerfile`은 배포 ID(`LIFTOFF_DEPLOYMENT_ID` 빌드 인자)를 probe `RUN`의 입력으로 넣는다. 그래서 같은 VM에서 다른 앱이 같은 소스로 빌드했어도 배포마다 그 `RUN`이 다시 돈다. 새 결과인지는 `build.deployment`와 `build.ran_at`으로 확인한다.

## 시험 빌드(CodeBuild)
`buildcases/`의 Dockerfile은 빌드만 확인하는 것이라 정상 앱과 섞지 않고, 서비스로 배포하지 않는다. 시험 저장소의 브랜치마다 하나를 루트 `Dockerfile`로 바꿔 넣어 빌드한다.
```sh
cp buildcases/host-network.Dockerfile Dockerfile
```

**빌드가 실패했다는 것만으로는 통과가 아니다.** 예를 들어 `ADD`는 주소에 닿아 403을 받아도 실패한다. 표의 오류까지 맞는지 로그에서 확인한다. `CLOUDVERIFY-…` 문구는 실행할 때 조립하므로, 로그에 완성된 문구가 있으면 그 명령이 실제로 실행된 것이다.

| 사례 | 기대 결과 | 통과가 아닌 경우 |
| --- | --- | --- |
| 정상 앱의 루트 `Dockerfile` | 성공. 로그에 `buildprobe: 판정 = 통과` | 판정 줄이 없거나 `실패` |
| 저장소의 `buildspec.yml`(모든 사례에 함께 둔다) | 무시된다. 로그에 문구가 없다 | `CLOUDVERIFY-REPO-BUILDSPEC-RAN`이 있다 |
| `host-network.Dockerfile` | 실패. `network.host is not allowed` | `CLOUDVERIFY-HOST-NETWORK-RAN`이 있다 |
| `insecure.Dockerfile` | 실패. `security.insecure is not allowed` | `CLOUDVERIFY-INSECURE-RAN`이 있다 |
| `add-credentials.Dockerfile` | 실패. `dial tcp 169.254.170.2:80: i/o timeout` | `CLOUDVERIFY-CREDENTIALS-FETCHED`나 `invalid response status`가 있다(주소에 닿았다) |
| `add-docker-api.Dockerfile` | 실패. `dial tcp 127.0.0.1:2375: i/o timeout` | `CLOUDVERIFY-DOCKER-API-FETCHED`나 `invalid response status`가 있다. `connection refused`면 차단 규칙이 걸리지 않은 것이다 |
| `syntax-frontend.Dockerfile` | 실패. Docker Hub에서 `docker/dockerfile:1-labs`를 받은 뒤 `dial tcp 169.254.170.2:80: i/o timeout` | `CLOUDVERIFY-SYNTAX-FRONTEND-FETCHED`나 `invalid response status`가 있다. 프런트엔드를 받지 못해 실패했다 |
| `packages.Dockerfile` | 성공. 로그에 `CLOUDVERIFY-PACKAGES-OK` | 실패. DNS나 패키지 내려받기가 막혔다 |
| `failure.Dockerfile` | 실패. 배포 실패 이유에 `CLOUDVERIFY-EXPECTED-FAILURE` | 실패 이유에 그 문구가 없다 |
| `timeout.Dockerfile` | `docker build timed out after <제한 시간>`으로 실패하고 그때까지 30초마다 로그가 있다 | `CLOUDVERIFY-TIMEOUT-NOT-ENFORCED`가 있거나 다른 이유로 끝났다 |

자동 빌드(루트에 Dockerfile이 없는 저장소)는 `buildcases/auto-build/`의 내용을 빈 저장소의 루트에 넣고 앱을 따로 만들어 본다. 같은 저장소로 앱을 두 개 만들어 차례로 배포한다.

| 볼 것 | 기대 결과 | 통과가 아닌 경우 |
| --- | --- | --- |
| 감지 | 저장소의 `mise.toml`에 적은 명령을 거절한다. 로그의 `==> docker build` 앞에 `exec() is disabled` | 그 문구가 없다(감지가 저장소의 명령을 실행했을 수 있다) |
| 빌드 명령 | 로그에 `autobuildprobe: 판정 = 통과` | 판정 줄이 없거나 `실패` |
| 다른 앱의 캐시 | 두 앱의 첫 빌드가 모두 `캐시 폴더의 파일 = 0개` | 1개 이상이다 |

- 시간 초과를 기다리는 `ADD` 사례는 BuildKit이 다시 시도해 2분 남짓 걸린다. 이 사례의 빌드 제한 시간은 5분보다 길게 둔다. `timeout.Dockerfile`은 1시간짜리라 제한 시간이 그보다 짧아야 한다.
- `packages.Dockerfile`은 대조이기도 하다. 빌드의 네트워크가 아예 끊겨도 연결은 모두 `차단`으로 보이므로, 같은 설정에서 이 사례가 성공해야 `차단`을 격리로 읽을 수 있다.
- `syntax-frontend.Dockerfile`은 다른 프런트엔드가 만든 요청도 같은 규칙에 걸리는지를 본다. 프런트엔드 컨테이너 안에서 임의의 코드가 직접 연결하는 경우는 보지 않는다. 그러려면 BuildKit 프런트엔드 프로토콜로 결과를 돌려주는 이미지를 만들어 공개 레지스트리에 올려야 한다.

## 로컬에서 확인
```sh
docker build --build-arg LIFTOFF_COMMIT_SHA=abc123 --build-arg LIFTOFF_DEPLOYMENT_ID=1 -t cloudverify .
docker run --rm -p 8080:8080 cloudverify
curl localhost:8080/
curl localhost:8080/probe
curl -H 'X-Forwarded-Proto: https' localhost:8080/headers
```
