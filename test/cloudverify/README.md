# cloudverify

Liftoff을 실제 클라우드 VM에 올려 보며 배포·주소·무중단·앱 간 격리를 확인하는 검증용 HTTP 앱이다. 표준 라이브러리만 쓰고, Liftoff가 저장소 루트의 `Dockerfile`로 빌드한다. 경로는 고정이고, 운영자가 고치는 값은 `app.json`의 이름·헬스 지연·포트와 `probe.json`의 B 주소뿐이다.

## 두 계정 저장소에 넣기
1. GitHub 계정 두 개에 각각 빈 저장소를 만든다(예: A 계정 `app-a`, B 계정 `app-b`).
2. 이 폴더의 내용(폴더 자체가 아니라 안의 파일)을 각 저장소 **루트**에 복사해 push한다. `go.mod`, `main.go`, `Dockerfile`, `app.json`, `probe.json`, `.dockerignore`가 루트에 있어야 한다.
3. 저장소마다 `app.json`의 `name`을 다르게 고쳐 어느 앱이 응답했는지 보이게 한다(`app-a`, `app-b`).
4. Liftoff에 두 앱 모두 **`port: 8080`**으로 등록한다(등록 기본 포트는 80이라 꼭 넣는다). 헬스체크 경로는 기본값 `/up`을 그대로 쓴다. `app.json`의 `port`를 바꿨으면 그 값으로 등록한다.

`app.json`은 `name`, `port`(기본 8080), `health_delay_ms`(기본 0)만 받는다. 모르는 필드(예: 예전의 `health_path`, `health_delay` 같은 오타)가 있으면 앱이 시작하지 않고 로그에 사유를 남긴다.

## 응답 읽기
| 경로 | 내용 |
| --- | --- |
| `/` | `app`(앱 이름), `sha`(커밋 SHA), `deployment`(배포 ID). 새 커밋이 전환됐는지 `sha`로 본다. |
| `/up` | 헬스체크. 시작 후 `health_delay_ms`가 지나야 200, 그 전에는 503. |
| `/headers` | 앱이 받은 `host`, `x_forwarded_proto`, `x_forwarded_for`만 돌려준다. `x_forwarded_proto`가 `https`인지 본다. |
| `/probe` | `build`는 이미지 빌드 중 `RUN`이 남긴 연결 시도 결과다. `runtime`은 실행 중인 컨테이너의 최근 측정 결과다. 동시에 요청하면 같은 측정을 기다리며, 측정이 끝난 뒤 10초 동안 결과와 `ran_at`(UTC)을 재사용한다. |

`build.results`와 `runtime.results`에는 항상 세 대상이 이 순서로 나온다.
- `b`: `probe.json`의 B 주소로 TCP 연결 시도.
- `imds-token`: `PUT http://169.254.169.254/latest/api/token`(헤더 `X-aws-ec2-metadata-token-ttl-seconds`).
- `imds-no-token`: 토큰 없는 `GET http://169.254.169.254/latest/meta-data/`.

항목마다 `result`가 나온다.
- `연결됨`은 TCP 연결이 성립했거나 HTTP 응답을 받은 경우다. IMDSv2를 요구하는 VM에 토큰 없이 요청해 `HTTP 401 Unauthorized`를 받아도 메타데이터에 닿은 것이다.
- `차단`은 실제 연결 시도가 거부되거나 시간 제한(대상당 3초)을 넘긴 경우다. 사유는 `detail`에서 확인한다.
- `확인 불가`는 B 주소가 비었거나(`대상 미설정`) 잘못된 경우(`설정 오류`), 요청 생성 실패처럼 연결을 시도하기 전에 끝난 경우다. 빌드 결과 파일이 없을 때 `build`도 이 값이다.
- `build.ran_at`은 그 `RUN`이 실제로 돈 시각(UTC), `build.deployment`는 그 `RUN`을 실행한 배포 ID다.

## 헬스체크를 늦게 통과하는 커밋 만들기
`app.json`의 `health_delay_ms`를 `15000`(15초)으로 고쳐 push한다. 새 컨테이너가 시작하고 15초 동안 `/up`이 503이므로, Liftoff가 헬스체크를 기다리는 동안 기존 커밋이 계속 응답해야 한다. 전환 뒤에는 `/`의 `sha`가 새 커밋이다. 기본 배포 대기는 30초다. 더 긴 지연을 시험하려면 먼저 `PATCH /apps/{name}`에서 `deploy_timeout_seconds`를 지연보다 여유 있게 늘린다. 헬스체크 지연을 되돌릴 때는 `0`으로 고친다.

## 격리 검증(A에서 B와 IMDS로)
`probe.json`은 B의 내부 `IP:포트` 하나만 둔다. IP 리터럴만 받는다(호스트 이름 안 됨). 비워 두면 B 결과는 `확인 불가`다.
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
5. **대상 대조.** `build.results`와 `runtime.results`의 `b` 결과에 적힌 `target`이 둘 다 1에서 응답을 확인한 B의 `IP:8080`과 같은지 본다. 다르면(오타, 다른 IP·포트) 그 `차단`은 B 격리를 뜻하지 않는다.
6. **배포 ID 대조.** 운영자 API의 배포 이력에서 A의 이번 배포 ID를 확인하고, `build.deployment`와 `/`의 `deployment`를 각각 그 값과 비교한다(두 값을 서로 비교하지 않는다. 이전 이미지가 계속 응답하면 두 값이 이전 ID로 같을 수 있다).

**통과 조건:** `build.results`와 `runtime.results`에 세 대상씩 결과 6개가 모두 있고 6개가 모두 `차단`이며, 1·3·4·5·6의 대조가 모두 맞아야 A의 격리 검증을 통과한다. `확인 불가`가 하나라도 있거나, 결과가 빠졌거나, 대조가 하나라도 실패하면 통과가 아니다.

**빌드 캐시:** `Dockerfile`은 배포 ID(`LIFTOFF_DEPLOYMENT_ID` 빌드 인자)를 연결 시도 `RUN`의 입력으로 넣는다. 그래서 같은 VM에서 다른 앱이 같은 소스로 빌드했어도 배포마다 그 `RUN`이 다시 돈다. 새 결과인지는 `build.deployment`와 `build.ran_at`으로 확인한다.

## 로컬에서 확인
```sh
docker build --build-arg LIFTOFF_COMMIT_SHA=abc123 --build-arg LIFTOFF_DEPLOYMENT_ID=1 -t cloudverify .
docker run --rm -p 8080:8080 cloudverify
curl localhost:8080/
curl localhost:8080/probe
curl -H 'X-Forwarded-Proto: https' localhost:8080/headers
```
