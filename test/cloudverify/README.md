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
| `/headers` | 앱이 받은 요청 헤더. `x_forwarded_proto`가 `https`인지 본다. |
| `/probe` | `build`는 이미지 빌드 중 `RUN`이 남긴 연결 시도 결과, `runtime`은 이 요청을 받은 컨테이너가 지금 같은 대상에 시도한 결과다. |

`/probe`의 `results` 항목마다 `result`가 나온다.
- `연결됨`: TCP 연결이 되었거나 HTTP 응답을 받았다. `detail`에 상태 줄이 있다(예: IMDSv2를 요구하는 VM에서 토큰 없는 요청은 `HTTP 401 Unauthorized`로도 "연결됨"이다. 메타데이터에 닿은 것이다).
- `차단`: 연결에 실패했다(시간 초과 3초, 거부, 이름 없음 등). 사유는 `detail`에 있다.
- `결과 없음`: `build`에 이 값이 있으면 빌드 단계 시도가 이미지에 남지 않은 것이다. 격리 검증에서는 `차단`이 아니라 "확인 불가"로 보고 실패로 센다. `build.error`가 있으면 `probe.json`을 읽지 못한 것이다(빌드는 성공한다).
- `build.ran_at`은 그 `RUN`이 실제로 돈 시각(UTC)이다. 다음 빌드에서도 같은 값이면 캐시를 다시 쓴 것이다.

## 헬스체크를 늦게 통과하는 커밋 만들기
`app.json`의 `health_delay_ms`를 예를 들어 `60000`(60초)으로 고쳐 push한다. 새 컨테이너가 시작하고 60초 동안 `/up`이 503이므로, Liftoff가 헬스체크를 기다리는 동안 기존 커밋이 계속 응답해야 한다. 전환 뒤에는 `/`의 `sha`가 새 커밋이다. 되돌릴 때는 `0`으로 고친다.

## 연결 시도 대상(`probe.json`)
기본값은 인스턴스 메타데이터(IMDS) 두 건이다. 하나는 토큰 요청(`PUT /latest/api/token`), 하나는 토큰 없는 `GET`이다.

다른 앱 컨테이너를 대상으로 하려면 A 저장소의 `probe.json`의 `targets`에 B 컨테이너의 내부 주소와 포트를 더한다. 주소는 VM에서 `docker inspect`로 알아낸 컨테이너 IP이거나 컨테이너 이름이다.
```json
{"name": "other-app", "kind": "tcp", "addr": "172.18.0.3:8080"},
{"name": "other-app-http", "kind": "http", "url": "http://172.18.0.3:8080/"}
```
`kind`는 `tcp`(`addr`로 연결만)나 `http`(`method` 기본 `GET`, `url`, 선택 `headers`)이다.

**빌드 캐시:** `Dockerfile`은 `probe.json`을 연결 시도 `RUN` 바로 앞에서 복사한다. 그래서 `probe.json`의 내용이 바뀌어야 그 `RUN`이 다시 돈다(`main.go`나 `go.mod`가 바뀌어도 돈다). 같은 대상을 다시 시도하고 싶으면 `probe.json`에 공백 한 칸이나 `"run": 2` 같은 필드를 바꿔 push한다. 새 결과인지는 `build.ran_at`으로 확인한다.

## 로컬에서 확인
```sh
docker build --build-arg LIFTOFF_COMMIT_SHA=abc123 --build-arg LIFTOFF_DEPLOYMENT_ID=1 -t cloudverify .
docker run --rm -p 8080:8080 cloudverify
curl localhost:8080/ ; curl localhost:8080/probe
```
