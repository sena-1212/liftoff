# cloudverify

Liftoff을 실제 클라우드 VM에 올려 보며 배포·주소·무중단·앱 간 격리를 확인하는 검증용 HTTP 앱이다. 표준 라이브러리만 쓰고, Liftoff가 저장소 루트의 `Dockerfile`로 빌드한다.

## 두 계정 저장소에 넣기
1. GitHub 계정 두 개에 각각 빈 저장소를 만든다(예: A 계정 `app-a`, B 계정 `app-b`).
2. 이 폴더의 내용(폴더 자체가 아니라 안의 파일)을 각 저장소 **루트**에 복사해 push한다. `go.mod`, `main.go`, `Dockerfile`, `app.json`, `probe.json`, `.dockerignore`가 루트에 있어야 한다.
3. 저장소마다 `app.json`의 `name`을 다르게 고쳐 어느 앱이 응답했는지 보이게 한다(`app-a`, `app-b`).
4. Liftoff에 앱을 등록할 때 **포트 `8080`, 헬스체크 경로 `/up`**으로 한다. `app.json`의 `port`·`health_path`를 바꿨으면 그 값으로 맞춘다.

## 응답 읽기
| 경로 | 내용 |
| --- | --- |
| `/` | `app`(앱 이름), `sha`(커밋 SHA), `deployment`(배포 ID). 새 커밋이 전환됐는지 `sha`로 본다. |
| `/up` | 헬스체크. 시작 후 `health_delay_ms`가 지나야 200, 그 전에는 503. |
| `/headers` | 앱이 받은 `host`, `x_forwarded_proto`, `x_forwarded_for`만 돌려준다. `x_forwarded_proto`가 `https`인지 본다. |
| `/probe` | `build`는 이미지 빌드 중 `RUN`이 남긴 연결 시도 결과다. `runtime`은 실행 중인 컨테이너의 최근 측정 결과다. 동시에 요청하면 같은 측정을 기다리며, 측정이 끝난 뒤 10초 동안 결과와 `ran_at`(UTC)을 재사용한다. |

`/probe`의 `results` 항목마다 `result`가 나온다.
- `연결됨`은 TCP 연결이 성립했거나 HTTP 응답을 받은 경우다. IMDSv2를 요구하는 VM에 토큰 없이 요청해 `HTTP 401 Unauthorized`를 받아도 메타데이터에 닿은 것이다.
- `차단`은 실제 연결 시도가 거부되거나 시간 제한(대상당 3초)을 넘긴 경우다. 사유는 `detail`에서 확인한다.
- `확인 불가`는 잘못된 설정·URL, 요청 생성 실패, DNS 해석 실패 등으로 연결 시도 결과를 확인할 수 없는 경우다. 빌드 결과가 없거나 `build.error`가 있는 경우도 여기에 해당한다. 빌드와 실행 중 측정 모두에서 모든 대상이 `차단`이어야 격리 검증을 통과한다.
- `build.ran_at`은 그 `RUN`이 실제로 돈 시각(UTC), `build.deployment`는 그 `RUN`을 실행한 배포 ID다. `build.deployment`와 `/`의 `deployment`가 둘 다 검증하려는 배포의 ID(Liftoff 배포 이력)와 같아야 이번 배포의 결과다. 이전 이미지가 계속 응답하면 두 값이 이전 ID로 서로 같을 수 있으니 이력의 ID와 비교한다.

## 헬스체크를 늦게 통과하는 커밋 만들기
`app.json`의 `health_delay_ms`를 `15000`(15초)으로 고쳐 push한다. 새 컨테이너가 시작하고 15초 동안 `/up`이 503이므로, Liftoff가 헬스체크를 기다리는 동안 기존 커밋이 계속 응답해야 한다. 전환 뒤에는 `/`의 `sha`가 새 커밋이다. 기본 배포 대기는 30초다. 더 긴 지연을 시험하려면 먼저 `PATCH /apps/{name}`에서 `deploy_timeout_seconds`를 지연보다 여유 있게 늘린다. 헬스체크 지연을 되돌릴 때는 `0`으로 고친다.

## 연결 시도 대상(`probe.json`)
기본값은 인스턴스 메타데이터(IMDS) 두 건이다. 하나는 토큰 요청(`PUT /latest/api/token`), 하나는 토큰 없는 `GET`이다.

다른 앱 컨테이너를 대상으로 하려면 VM에서 `docker inspect --format '{{range .NetworkSettings.Networks}}{{println .IPAddress}}{{end}}' <B-컨테이너>`로 B의 현재 컨테이너 IP를 확인한다. 그 IP와 B가 실제로 응답하는 컨테이너 포트를 A 저장소 `probe.json`의 `targets`에 넣는다. B가 교체되면 IP와 포트를 다시 확인한다.
```json
{"name": "other-app", "kind": "tcp", "addr": "172.18.0.3:8080"},
{"name": "other-app-http", "kind": "http", "url": "http://172.18.0.3:8080/"}
```
`kind`는 `tcp`(`addr`로 연결만)나 `http`(`method` 기본 `GET`, `url`, 선택 `headers`)이다.

**빌드 캐시:** `Dockerfile`은 배포 ID(`LIFTOFF_DEPLOYMENT_ID` 빌드 인자)를 연결 시도 `RUN`의 입력으로 넣는다. 그래서 같은 VM에서 다른 앱이 같은 소스로 빌드했어도 배포마다 그 `RUN`이 다시 돈다. 새 결과인지는 `build.deployment`와 `build.ran_at`으로 확인한다.

## 로컬에서 확인
```sh
docker build --build-arg LIFTOFF_COMMIT_SHA=abc123 --build-arg LIFTOFF_DEPLOYMENT_ID=1 -t cloudverify .
docker run --rm -p 8080:8080 cloudverify
curl localhost:8080/
curl localhost:8080/probe
curl -H 'X-Forwarded-Proto: https' localhost:8080/headers
```
