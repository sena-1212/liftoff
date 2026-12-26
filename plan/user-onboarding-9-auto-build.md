상위: `spec/user-onboarding-9-auto-build.md`

# user-onboarding-9-auto-build

## 작업 순서
PR 두 개로 나눈다. PR 1은 서버·빌더·에이전트(1~7), PR 2는 화면(8)이고 이어서 머지한다.

- [x] 1. **DB:** `deployments`에 NULL을 허용하는 열 두 개를 더한다. `rebuild boolean`은 메뉴에서 고른 방법(NULL이면 고르지 않음), `build_packages jsonb`는 자동 빌드가 쓴 언어 버전(NULL이면 자동 빌드가 아님)이다.
- [x] 2. **`internal/autobuild`(새 패키지):** 두 빌더가 함께 쓰는 부분을 한 곳에 둔다. 고정한 Railpack 이미지(버전과 다이제스트), 감지용 Dockerfile과 빌드 인자 만들기, 결과를 이미지 계획·언어 버전·실패 사유로 바꾸기가 들어간다. CodeBuild는 처리기(`liftoff-buildlog`)의 새 하위 명령으로 같은 코드를 부른다.
  - 감지: Railpack 이미지에 CLI와 셸이 들어 있으므로 `docker build` 안에서 `/railpack prepare --error-missing-start`를 실행하고 `--output type=local`로 결과만 꺼낸다. 실패해도 결과를 꺼낼 수 있게 종료 코드와 출력을 파일로 남긴다.
  - 감지용 Dockerfile은 소스 밖에 두고 자기 `.dockerignore`를 함께 둔다. 앱의 `.dockerignore`가 `package.json` 같은 파일을 감지에서 빼지 않게 한다.
  - 감지에는 일반 변수의 이름과 값만 주고, 비밀값은 이름도 주지 않는다. 감지가 끝난 이미지 계획의 `secrets`에 모든 변수의 이름을 더한다. 값은 셸 문자열에 이어 붙이지 않고 파일로 넘겨 독립 인자로 풀며, 감지용 `docker build`의 출력은 인자가 보이므로 로그에 넘기지 않고 Railpack의 출력만 넘긴다.
  - 이미지 만들기: `BUILDKIT_SYNTAX`에 같은 Railpack 이미지를, `cache-key`에 앱마다 다른 이름을 준다(CodeBuild는 앱 ID, 에이전트는 짐작할 수 없는 값). 모든 변수는 `--secret`으로 주고, 층 캐시는 쓰지 않는다. 라벨은 `FROM <이미지>` 빌드를 한 번 더 해서 붙인다.
- [x] 3. **실패 가르기**
  - 새 사유 코드 `build_method_missing`, `start_command_missing`. `info.json`의 `error` 로그 문구로 정하고, 둘 다 아니면 `build_failed`다.
  - 종료 코드 75, `info.json`이 없는 실패, 언어 버전 목록을 받다가 난 네트워크 오류, Liftoff가 정한 이미지를 받지 못한 것은 다시 시도하고(5번, 2분) 끝내 안 되면 사유 `liftoff`로 끝낸다. 네트워크 오류와 없는 버전의 문구가 겹치는지는 구현할 때 실제로 끊어 보고 정한다.
  - 저장소가 정한 기본 이미지가 없거나 비공개인 것은 `build_failed`다. 받지 못한 이미지가 Liftoff나 Railpack이 정한 것(`railpackImages`)일 때만 다시 시도한다.
  - 감지, 재시도, 이미지 만들기, 라벨 붙이기는 빌드 제한 시간 하나를 나눠 쓴다.
- [x] 4. **두 빌더**
  - Dockerfile이 있는지는 링크를 따라가지 않고 본다(`Lstat`, `-e`나 `-L`). 있는데 읽을 수 없으면 `build_failed`다.
  - 에이전트: 중간 이미지는 따로 정한 이름의 태그로 만들고, 끝나면 취소된 뒤에도 지운다. 에이전트가 시작할 때 그 이름으로 남은 것을 지운다.
  - `build.sh`: Railpack 이미지도 지금의 네트워크 차단과 `credential_access -I` 안에서만 쓴다.
- [x] 5. **언어 버전 이어 쓰기:** 빌드를 시작할 때 그 앱에서 배포까지 성공한 마지막 자동 빌드의 `build_packages`를 읽어 요청에 싣고, Railpack의 `--previous`로 준다. 결과는 빌드 결과(에이전트는 명령 결과, CodeBuild는 내보내는 변수)에 담아 이미지와 같은 트랜잭션에서 적는다. 언어만 적고 웹 서버 같은 도구는 뺀다. 이전 에이전트와 이어받은 이전 빌드는 이 값이 없고, 그러면 적지 않는다.
- [x] 6. **빌드 없이·새로 빌드**
  - `POST /api/apps/{name}/env/deployments`가 `{"rebuild": true|false}`를 받는다. 본문이나 값이 없으면 주 버튼과 같다. 대기 중인 `env_change`가 있으면 `rebuild`를 새로 누른 것으로 바꾸고, 빌드가 필요해지면 빌드 시간을 확인한다.
  - 빌드할지는 지금처럼 `store.SQLNeedsBuild` 한 곳에서 정하고 `rebuild`를 먼저 본다. 쓸 이미지가 없으면 `rebuild`가 거짓이어도 빌드한다. 접수의 빌드 시간 확인과 `startNext`도 이것을 쓴다.
  - 앱 응답에 `env_needs_build`(주 버튼을 누르면 빌드하는지)를 더한다.
- [x] 7. **앱 만들기와 문서:** 앱 만들기의 Dockerfile 확인과 이제 쓰지 않는 `github.Login.Dockerfile`을 지운다. `docs/design.md`, `docs/operations.md`는 spec 요구 13대로 고친다.
- [x] 8. **화면:** 시안 승인 없이 별도 세션에서 구현하고 그림을 남긴다. "지금 배포"와 옆 메뉴, 실패 안내 두 가지, 환경 변수 도움말, 첫 화면이 들어간다.

## 테스트
- 기대값은 구현이 아니라 spec의 완료 기준에서 쓰고, 명령은 spec의 `## 검증 방법`을 따른다. Dockerfile 빌드, 환경 변수, 이어받기, 이미지 정리의 지금 시험은 고치지 않고 통과해야 한다. 동작이 바뀌는 것(Dockerfile이 없으면 거절·실패)만 spec에서 다시 쓴다.
- 예제 저장소는 `test/e2e/testdata/autobuild/<언어>`에 작게 둔다. 평소 `make e2e`는 JavaScript, Python, 정적 사이트만, 나머지는 환경 변수로 켠다.
- 큐: 비밀값만·일반 변수·둘 다 바꾼 경우와 `rebuild` 세 값(없음, 참, 거짓)을 표로 본다. 서버 두 대, 대기 중 다시 누르기, 대기 중 저장, 이어받기를 포함한다.
- 받기 실패: 감지 도구, 빌드 도구, 기본 이미지, 버전 목록마다 "풀리면 성공"과 "끝내 실패"를 두 빌더에서 본다.
- 호환: 새 필드가 없는 이전 에이전트의 결과, 이전 서버의 조회문으로 `rebuild`가 적힌 대기 기록을 끝까지 처리하는 것.
- 일부러 망가뜨려 보는 확인은 3건: 라벨 붙이기, 비밀값의 로그 가림, 대기 중 저장한 일반 변수로 다시 빌드하는 것.

## 결정·메모
- 감지를 따로 띄운 컨테이너가 아니라 `docker build` 안에서 한다 — 두 빌더의 지금 격리가 그대로 적용되고, 에이전트가 컨테이너 안에서 돌아도 마운트 경로 문제가 없다(실측: 언어 버전 조회까지 약 30초) — 틀렸을 때 비용: 소스를 빌드에 두 번 보낸다.
- 감지에는 비밀값의 이름도 주지 않고 이미지 계획에 이름을 더한다 — 이름을 주면 `RAILPACK_` 비밀값을 따로 걸러야 하고 빈 값의 변수는 빠진다 — 틀렸을 때 비용: 비밀값이 있는지에 따라 달라지는 감지는 되지 않는다.
- 자동 빌드는 이미지 계획의 모든 단계를 빌드마다 다른 파일로 시작해 층 캐시를 쓰지 않는다 — 층 캐시는 `cache-key`로 나뉘지 않아 소스가 같은 다른 앱의 결과가 들어오고(실측), 비밀값이 바뀌어도 다시 쓰인다. `--no-cache`는 앱의 캐시 폴더까지 비운다(실측) — 틀렸을 때 비용: 에이전트의 자동 빌드가 언어를 매번 설치한다. 운영의 CodeBuild는 원래 캐시가 없다.
- 새 사유 코드를 모르는 이전 서버와 화면은 일반적인 실패로 보인다 — 서버를 먼저 올리고 화면이 뒤따른다 — 틀렸을 때 비용: 그동안 고칠 방법이 덜 자세하다.
- Railpack의 인자는 파일로 넘긴다 — 쉼표·줄바꿈·120KB 값이 그대로 가고 docker의 출력에 값이 보이지 않는다 — 틀렸을 때 비용: 감지용 Dockerfile이 조금 복잡하다.
- 감지 시도 하나를 2분에서 끊는다 — 버전 서버가 답하지 않으면 railpack이 5분 넘게 기다린다(실측) — 틀렸을 때 비용: 2분보다 느린 감지는 다시 시도하다 Liftoff 쪽 문제로 끝난다. 보통 10~20초다.
- 재시도의 2분은 첫 실패부터 세고, 남은 빌드 제한 시간 안에 다시 못 하면 시간 초과가 아니라 Liftoff 쪽 문제로 끝낸다 — 사용자 탓이 아니다 — 틀렸을 때 비용: 사용량을 세지 않는 빌드가 드물게 생긴다.
- PHP는 버전 목록(Docker Hub)에 닿는지 따로 본다 — Railpack이 없는 버전과 목록을 못 받은 것을 같은 문구로 알린다 — 틀렸을 때 비용: PHP의 없는 버전 실패가 몇 초 늦다.
- 에이전트의 캐시 이름은 에이전트 토큰으로 만든다 — Dockerfile은 아무 이름의 캐시나 읽을 수 있어 앱 ID면 짐작된다 — 틀렸을 때 비용: 토큰을 바꾸면 캐시를 새로 채운다.
- 중간 이미지의 이름에 서버 주소의 해시를 넣는다 — 같은 Docker를 쓰는 다른 에이전트의 것을 지우지 않는다 — 틀렸을 때 비용: 서버 주소를 바꾼 뒤에는 앞서 남은 것을 손으로 지운다.
- CodeBuild의 깨진 Dockerfile 링크를 `build_failed`로 끝낸다 — 에이전트와 같게 하고(기준 4), 전에는 사유가 없어 Liftoff 쪽 문제로 세었다 — 틀렸을 때 비용: 없음.
- 언어 버전은 배포 흐름을 거치지 않고 빌드 구현(`jobBuild`)이 작업에 남긴다 — 배포 순서를 고치지 않는다 — 틀렸을 때 비용: 값이 오가는 길이 한 곳 늘어난다.
- 대기 중인 배포를 새로 빌드하도록 바꾸는데 빌드 시간이 없으면 거절하고 먼저 고른 것을 남긴다 — 거절된 요청이 상태를 바꾸지 않는다 — 틀렸을 때 비용: 사용자가 다시 고른다.
- 이어 쓰던 버전을 더는 받을 수 없으면 그것만 빼고 다시 감지한다(spec 요구 8에 더함) — 고치지 않은 앱이 깨지지 않게 한다 — 틀렸을 때 비용: 그 앱의 언어 버전이 바뀐다. 로그에 남는다.
- Gradle·Maven의 JDK, 실행할 JAR, 버전을 적지 않은 Rust를 보완한다(spec 요구 2에 더함) — Spring 공식 생성기의 Kotlin 프로젝트와 edition 2021 Rust가 Railpack만으로는 빌드되지 않았다 — 틀렸을 때 비용: Railpack을 올릴 때 보완이 필요한지 다시 본다.
- 라벨 빌드에 에이전트는 `--provenance=false`를 주지 않는다 — containerd 저장소에서 `--iidfile`이 찾을 수 없는 ID를 적어 실행이 실패했다(e2e에서 발견) — 틀렸을 때 비용: 없음(Dockerfile 빌드와 같다).
- 자동 빌드는 감지가 끝나면 소스의 `.git`을 지운다 — Railpack이 소스를 통째로 이미지에 넣어, PHP처럼 앱 폴더를 내보내는 앱이 이력을 공개한다 — 틀렸을 때 비용: 빌드 명령이 git 이력에서 버전을 읽는 저장소는 버전을 변수로 주거나 Dockerfile을 써야 한다.
- 실행할 JAR는 빌드 끝에 Main-Class가 있는 것을 얕은 모듈, 이름순, 큰 파일 순서로 골라 파일에 적는다. Maven도 Gradle처럼 앱 폴더를 모두 이미지에 넣는다 — 두 도구의 규칙이 같고 고르지 못한 것을 띄우기 전에 안다 — 틀렸을 때 비용: 앱이 여럿이면 다른 것이 뜰 수 있어 로그에 목록과 바꾸는 방법을 보인다. Maven 이미지에 소스가 더 들어간다.
- 실행할 JAR가 없으면 `start_command_missing`으로 끝낸다 — 시작 명령을 정하면 풀리는 실패다 — 틀렸을 때 비용: 없음(전에는 띄운 뒤에 실패했다).
- 빌드 파일이 요구하는 JDK는 해석하지 않고 빌드 전에 Gradle과 Maven에 묻는다(Gradle은 init script로 `help`, Maven은 `effective-pom`) — 속성, 버전 카탈로그, 부모 pom, 플러그인이 정한 것까지 도구가 정확히 안다 — 틀렸을 때 비용: 빌드마다 묻는 시간이 든다(아래 확인한 결과).
- 묻는 것은 빌드와 따로 실행하고 본 빌드에는 init script를 넣지 않는다. 답을 얻지 못하면 묻지 않은 것처럼 기본 JDK로 빌드한다 — 우리 스크립트가 되던 빌드를 깨지 않게 한다 — 틀렸을 때 비용: 묻기가 실패하는 프로젝트는 요구한 JDK를 버전 파일이나 `RAILPACK_JDK_VERSION`으로 적어야 할 수 있다. 로그에 남는다.
- 저장소가 정한 toolchain 저장소(foojay 등)가 먼저 찾고, 못 찾은 것만 mise로 설치한다. 배포사(Amazon, Azul, IBM 등)를 요구하면 mise의 그 배포사 것을 쓴다 — 이미 있는 mise의 목록으로 되고 새로 받는 곳이 생기지 않는다 — 틀렸을 때 비용: 이름을 모르는 배포사는 기본 배포사를 설치하고, Gradle이 받아들이지 않으면 전처럼 빌드 실패다.
- 버전 파일과 `system.properties`는 적은 버전과 배포사를 그대로 쓴다. mise의 목록에 정확히 없으면 점이나 `+` 경계로 앞부분이 같은 것 가운데 가장 새것(`17.0.9` → `17.0.9+9`, `1.8` → 8의 최신)을, 그것도 없으면 같은 주 버전의 최신을 쓰고 로그에 알린다 — 없는 패치 버전 때문에 빌드를 막지 않는다 — 틀렸을 때 비용: 적은 것과 다른 패치로 뜬다. 로그에 남는다.
- 앱을 띄울 JDK는 빌드 뒤에 정한다. 가장 새 toolchain(버전 파일이 더 새로우면 그것), 없으면 빌드를 시작한 JDK이고, 최소 버전이나 배포할 클래스가 더 새로우면 올린다. `RAILPACK_JDK_VERSION`이 가장 먼저다 — 새 JDK는 옛 코드를 실행하지만 반대는 안 된다 — 틀렸을 때 비용: 버전 파일보다 새 JDK로 뜰 수 있다. 로그의 `Runtime JDK`에 보인다.
- 앱을 띄울 JDK가 시작한 JDK와 다르면 앱 폴더(`.liftoff/java`)에 복사하고, 그 버전을 이어 쓸 버전으로 적는다 — 다음 빌드는 그 JDK와 배포사로 시작해 이미지에 JDK가 하나만 든다. 시작한 JDK로 띄우면 Railpack이 감지한 버전이 아니라 우리가 고른 그 JDK를 적는다(고친 것이 없는 다음 배포가 같은 JDK로 뜬다). Gradle이 스스로 받은 JDK가 mise의 목록에 없으면 그대로 적어도 다음에 설치할 수 없으므로 같은 주 버전의 최신을 적는다. 실제로 띄운 버전은 로그의 `Runtime JDK`에 있다 — 틀렸을 때 비용: 첫 이미지가 JDK 하나만큼 크다.
- 고를 수 있는 JDK의 목록은 감지에서 받고, 못 받으면 요구 7대로 다시 시도하고 Liftoff 쪽 문제로 끝낸다. JDK를 설치하지 못한 것은 다른 언어의 설치 실패처럼 빌드 실패다 — 요구 7이 언어 설치 실패를 지금의 분류에 둔다 — 틀렸을 때 비용: JDK를 내려받는 곳이 잠시 멈추면 사용자의 실패로 보인다.
- Gradle이 어느 JDK에서 도는지는 호환표가 아니라 실제로 답하는지로 정한다. 시작한 JDK에서 답하지 않으면 돌 수 있는 LTS로 묻고, 프로젝트가 더 새 JDK를 요구하면 그 JDK에서 도는지 본 뒤 돌면 그것으로 빌드한다 — 표와 실제가 다르다(실측: 8.4는 JDK 21에서 돌고, 9.1은 JDK 26에서 Groovy 스크립트를 읽지 못한다) — 틀렸을 때 비용: 더 새 JDK를 요구할 때 몇 초 더 든다. 어떤 JDK로도 안 되는 조합(8.14와 `sourceCompatibility 25`)은 까닭을 로그에 남기고 javac의 오류로 실패한다.
- toolchain도 버전 파일도 없는 오래된 Gradle(8.4 이하)은 JDK 21이 아니라 Gradle이 공식 지원하는 LTS로 시작한다 — JDK 21은 8.5부터 공식 지원하고, 그 아래는 도는 것도 있지만(8.4) 보장되지 않는다 — 틀렸을 때 비용: 앱도 그 JDK로 뜬다.
- 이어 쓰던 버전이 목록에는 있는데 설치 파일이 없으면 그 언어만 빼고 다시 감지해 빌드한다. 출력의 한 줄에 `이름@버전`과 mise의 "없음" 문구(404, `no metadata found` 등)가 함께 있고 실패한 명령이 `mise install`일 때만이다. PHP는 이미지의 태그가 없다는 답(`not found`)일 때만이고, 볼 수 없다는 답은 다시 받아 본다 — 요구 8을 이미지 단계까지 지키고, 네트워크 오류와 저장소가 적은 버전은 지금의 분류를 따른다 — 틀렸을 때 비용: mise의 문구가 바뀌면 전처럼 빌드 실패다. Zig는 문구를 확인하지 못했다.
- 저장소의 Railpack 설정에 적은 이미지는 이름이 Railpack의 것과 같아도 사용자가 정한 이미지로 본다. 설정 파일에 그 이름의 이미지가 값으로 있는지로 가른다. 저장소의 파일은 저장소 안을 가리키는 링크만 따라가 읽는다 — 형식을 해석하지 않아도 되고, Railpack도 그 링크를 읽는다 — 틀렸을 때 비용: 태그까지는 비교하지 않아, 같은 이름의 Railpack 이미지를 못 받은 것이 사용자의 실패로 보일 수 있다.
- 로그를 끈 CodeBuild의 실패 이유는 앞이 잘린 줄을 뺀다 — 잘린 로그인 값은 가릴 수 없다 — 틀렸을 때 비용: 한 줄이 2000바이트보다 길면 이유에 출력이 없다.
- 감지는 Docker의 캐시를 쓰지 않는다 — 버전 목록은 바뀌고, 실패한 감지도 층으로 남는다 — 틀렸을 때 비용: 감지마다 버전을 다시 조회한다.
- Railpack이 Spring Boot를 알아보지 못한 앱에도 `-Dserver.port=$PORT`를 준다 — Railpack은 루트의 빌드 파일만 본다 — 틀렸을 때 비용: 없음(다른 앱은 이 속성을 읽지 않는다).
- 이어 쓰던 버전이 없어졌는지는 정해진 문구가 아니라 오류에 그 언어와 버전이 함께 있는지로 본다 — Railpack의 문구가 언어마다 다르다 — 틀렸을 때 비용: 감지를 한 번 더 한다.

## 확인한 결과
PR 1(서버·빌더·에이전트), 2026-12-26. 실제 Docker로 한 시험은 `make e2e RUN=<이름>`과 같다.
- 1: `LIFTOFF_E2E_ALL_LANGUAGES=1 … RUN='^TestAutoBuild(Languages|Rails)$'` → 12개 예제(10개 언어, 정적 사이트 둘) 모두 PASS(200). Rails는 `RAILS_ENV`가 없으면 403, `SECRET_KEY_BASE`가 없으면 500이라 둘 다 필요하다.
- 2, 8(로그): `TestAutoBuildLanguages` PASS. Vite의 `/some/page`도 앱이 나온다.
- 3, 4, 6(Procfile), 16(보관 수): `TestAutoBuildFollowsCommit` PASS. 4의 CodeBuild는 `TestBuildScript*` PASS.
- 5: `go test ./internal/api` ok(가짜 GitHub에 Dockerfile이 없다).
- 6(변수), 10, 11, 12, 16(라벨, 앱 삭제): `TestAutoBuildEnv` PASS. 비밀값이 이미지의 파일과 기록, DB, 로그에 없다.
- 7, 8, 16(실패, 에이전트 재시작): `TestAutoBuildFailures`, `TestFailureKeepsCurrentVersion` PASS. 시간 초과는 `TestBuildTimeoutAndCancel` PASS.
- 9: `TestBuildOutcomes`(받지 못함·풀림), `TestBuildScriptAutomaticFailures`(CodeBuild 스크립트) PASS. 문구는 실제로 네트워크를 끊어 얻은 것이다.
- 11~13: `TestEnvDeployMethod`, `TestLastEnvDeployMethodWins`, `TestPlainVariableSavedWhileWaiting`, `TestResumeKeepsEnvDeployMethod`, `TestEnvDeployWithoutBuildMinutes`, `TestUserEnvDeployMethod` PASS.
- 14: `TestBuildPackagesCarryOver`, `TestRunnerCarriesPackages`, `TestBuildReplacesMissingPreviousVersion` PASS.
- 15: `TestAutoBuildIsolation` PASS(에이전트). CodeBuild의 실제 접근 시험은 운영 자원을 켤 때 `test/cloudverify`로 한다.
- 17, 18: 커밋 `65bd0df`의 실제 에이전트·서버 바이너리로 확인. 이전 에이전트는 Dockerfile 앱을 배포하고 없는 커밋은 `dockerfile_missing`으로 끝낸다. 이전 서버로 바꿔도 자동 빌드 앱이 응답하고 롤백과 다음 배포가 된다. 방법을 고른 대기 배포는 `TestPreviousServerIgnoresEnvDeployMethod` PASS.
- 망가뜨려 보기 3건: 라벨 빼기 → `TestBuildWithoutDockerfile` FAIL, 비밀값 가림 빼기 → 같은 시험 FAIL, 일반 변수 비교 빼기 → `TestPlainVariableSavedWhileWaiting` FAIL. 모두 되돌렸다.
- 전체: `bash scripts/check.sh` 모든 검사 통과, `make lint` 0 issues, `make test` 모두 ok, `make e2e`의 시험 전부를 두 묶음으로 나눠 함께 돌려 실패 0(한 번에 돌리면 30분을 넘을 수 있어 `Makefile`의 제한을 45분으로 늘렸다).
- 남은 것: 화면(8), 7·19의 화면 확인, 운영에서의 CodeBuild 확인.

1차 로컬 리뷰의 지적을 고친 뒤, 2026-12-26.
- 1, 15(`.git`): `TestAutoBuildLanguages`, `TestAutoBuildJavaProjects`가 모든 예제의 이미지에 `.git`이 없고 `/.git/HEAD`로 저장소의 내용이 나오지 않는 것을 본다. 두 빌더는 `TestBuildWithoutDockerfile`, `TestBuildScriptWithoutDockerfile` PASS. Dockerfile 빌드가 `.git`을 받는 것은 두 빌더의 지금 시험이 본다.
- 1(Java): `LIFTOFF_E2E_ALL_LANGUAGES=1 … RUN='^TestAutoBuildJavaProjects$'` PASS. Maven 다중 모듈, 루트에 빈 JAR가 있는 Gradle 다중 모듈, 앱이 둘인 프로젝트(기본, `Procfile`), Quarkus, toolchain 11(foojay 있음, 없음), Gradle 8.14와 toolchain 25, Gradle 7.6.
- 6(실행할 JAR): `TestStartJAR`, `TestJavaPlan` PASS.
- 7, 9: `TestBuildOutcomes`(태그 없는 이미지, 비공개 이미지, PHP 이미지, 로그가 없는 재시도), `TestFailureKeepsCurrentVersion`(`build_method_missing`) PASS.
- 14: `TestBuildPackagesCarryOver`(이미지는 만들고 배포가 실패한 빌드), `TestBuildReplacesMissingPreviousVersion`(PHP) PASS.
- 15(캐시): `.git`을 뺀 뒤 `TestAutoBuildIsolation`이 소스가 같은 다른 앱의 층을 다시 쓰는 것을 잡았다. 고친 뒤 PASS(같은 앱은 자기 캐시 폴더를 쓰고 다른 앱은 비어 있다).
- 전체: `bash scripts/check.sh`, `make lint`, `make test`, 자동 빌드 e2e 전부 통과(두 묶음을 함께 돌릴 때 Java 예제가 이 PC의 메모리 부족으로 한 번 실패해 단독으로 다시 확인). 다른 e2e는 고친 코드를 지나지 않아 다시 돌리지 않았다.

2차 로컬 리뷰의 지적을 고친 뒤, 2026-12-26.
- 1(Java): `LIFTOFF_E2E_ALL_LANGUAGES=1 … RUN='^TestAutoBuildJavaProjects$'` 13건 PASS. Maven source·target 25, 속성으로 적은 25, 버전 카탈로그의 25와 foojay, `.java-version` 21과 toolchain 25를 더했고 모두 Java 25로 뜬다. `TestAutoBuildLanguages/(java|kotlin)` PASS.
- 13건을 처음 돌렸을 때 2건이 15분을 넘겼다. 빌드 자리 3개에 한꺼번에 넣어 줄 선 시간까지 쟀고, 먼저 온 앱이 뒤로 밀렸다. 빌드 자리만큼만 함께 돌게 고쳐 제한 시간은 그대로 두고 통과했다.
- 먼저 온 앱이 밀리는 것은 main에 있던 큐의 동작이다(에이전트 빌더만). 두 앱이 마지막 빌드 자리를 두고 겹치면 놓친 앱에 다음 점검 시각이 적혀, `sqlClaim`이 나중에 온 새 앱을 먼저 고른다. 임시 시험으로 재현했고 이번에는 고치지 않았다.
- 6(실행할 JAR): `TestStartJAR`를 세 프로세스에서 10번씩 동시에 돌려 PASS, 남은 파일 없음.
- 전체: `bash scripts/check.sh` 모든 검사 통과, `make lint` 0 issues, `make test` 모두 ok.

JDK를 빌드 도구에 묻게 바꾼 뒤, 2026-12-26.
- 1(Java): `LIFTOFF_E2E_ALL_LANGUAGES=1 … RUN='^TestAutoBuildJavaProjects$'` 20건 PASS. Spring Boot 다중 모듈, 속성과 버전 카탈로그의 25, `sourceCompatibility` 25, `.sdkmanrc`의 `17.0.9-tem`(그대로 17.0.9), `.java-version`의 `corretto-17`과 배포사를 요구한 toolchain(Amazon으로 뜬다), Gradle 6.9·7.6·8.14, 묻기에 답하지 않는 Gradle(기본 JDK로 배포된다)이 들어 있다. 이 가운데 Gradle 6.9와 7.6은 처음에 이 PC의 문제로 실패해(`~/.docker/contexts`가 Windows 드라이브의 링크라 커널이 메모리를 얻지 못함) Docker 설정 폴더를 리눅스 디스크에 두고 다시 돌렸다.
- 1(JDK 표기): `TestAutoBuildGradleAnswers` PASS. 표기 11가지를 모듈마다 다른 버전으로 적고 실제 Gradle의 답과 맞춘다. Maven의 표기와 답을 얻지 못한 경우는 `TestJavaScript`가 본다.
- 6, 8(JDK): `TestStartJDK`, `TestBuildRecordsRuntimeJDK`, `TestJavaScriptChecksClasses` PASS. 9(JDK 목록): `TestJDKDownloadFailures` PASS.
- 14(이어 쓰는 JDK): JDK 25를 요구하는 앱의 첫 이미지는 1.44GB, 그 버전으로 시작한 두 번째 이미지는 873MB이고 JDK가 하나만 든다(Gradle 8.14, Maven). 17을 이어 쓰던 앱이 21을 요구하면 21로 빌드되고 뜬다.
- 묻는 시간(내려받는 시간 제외): Maven은 약 2.4초 는다. Gradle은 묻는 데 5.1초가 들지만 그만큼 이어지는 빌드가 빨라져 합해서 약 1.8초 는다.
- 호환: `build_packages`에 적는 값은 전과 같은 버전 문자열이라 이전 서버와 에이전트도 그대로 읽는다.
- 망가뜨려 보기 2건: 더 새 JDK로 빌드하기 빼기 → `TestJavaScript` FAIL, JDK 목록을 받지 못한 것을 가르기 빼기 → `TestJDKDownloadFailures` FAIL.
- 전체: `bash scripts/check.sh` 모든 검사 통과, `make lint` 0 issues, `make test` 모두 ok, `make e2e` 51건 PASS(31분), `LIFTOFF_E2E_ALL_LANGUAGES=1 … RUN='^TestAutoBuild(Languages|Rails)$'` 모두 PASS.
- 남은 것: 위 "남은 것"과 같다. 실제 CodeBuild에서 JDK를 고르는 것은 운영 자원을 켤 때 본다.

새 리뷰의 지적을 고친 뒤, 2026-12-26.
- 1(Java): `LIFTOFF_E2E_ALL_LANGUAGES=1 … RUN='^TestAutoBuildJavaProjects$'`의 22개 예제 PASS. 새로 더한 것은 Gradle 8.4와 `options.release` 21(Java 21로 뜬다), Gradle 9.1의 Groovy 스크립트와 `.java-version` 26(Gradle은 21, 앱은 26), 두 번 배포해도 Java 17로 뜨는 Gradle 7.6(요구 8)이다. `TestAutoBuildGradleAnswers` PASS.
- 1, 2, 8(로그), 15(`.git`): `TestAutoBuildLanguages` 11개, `TestAutoBuildRails` PASS. 로그의 언어 이름·버전과 실제로 띄우는 JDK를 이미지와 맞춘다.
- 요구 2(버전 파일): `TestFindJDK`, `TestStartJDK`, `TestJavaScript` PASS. 요구 8(이어 쓰기): `TestSameSourceKeepsJDK`, `TestBuildReplacesUninstallableVersion` PASS. 문구는 없는 버전을 실제로 설치해 얻었다.
- 6(큐의 대기 사유): `TestEnvDeployWithoutBuildStopsWaitingForSlot` PASS. 9(저장소가 정한 이미지): `TestImagesOfRepositoryConfig` PASS.
- 두 빌더: `TestBuildScriptAutomaticFailures`(커밋 SHA와 빈 이미지), `TestBuildScriptAutomaticLinks`, `TestBuildScriptAutomaticFailureHidesCutLogin`, `TestRemoveIntermediateImagesContinues` PASS.
- 11(브라우저 코드): `TestAutoBuildViteVariable` PASS. 7: `TestFailureKeepsCurrentVersion` PASS(자동 감지만 15분, 나머지는 90초).
- 3, 4, 6, 7, 8, 10~12, 15, 16: `TestAutoBuildEnv`, `TestAutoBuildFollowsCommit`, `TestAutoBuildFailures`, `TestAutoBuildIsolation` PASS.
- 처음에 실패한 e2e 둘과 원인: Windows의 C:가 가득 차 Docker 디스크가 읽기 전용이 되어 DB 연결이 끊겼다(비운 뒤 한 묶음씩 다시 돌림). `Quarkus`는 본 빌드의 Maven이 Maven Central에서 플러그인 하나를 받다 연결이 끊겨 실패했고(요구 7대로 빌드 실패), 다시 돌려 PASS.
- 끊긴 내려받기가 다음 배포까지 막지는 않는다(실측): 같은 버전의 Maven(3.10.2)과 Gradle에서 연결을 끊어 실패시킨 뒤 네트워크만 되돌리면 다음 실행이 성공한다. Maven이 남기는 `*.lastUpdated`는 그 실행 안에서만 다시 받기를 막고, Railpack의 Maven 캐시(`/app/.m2/repository`)는 Maven이 쓰는 `/root/.m2`가 아니어서 남지도 않는다.
- Java 예제가 22개가 되어 이 PC에서 45분을 거의 다 쓴다. 정리하다 제한에 걸려 `GradleAnswers`는 따로 돌렸고, `docs/operations.md`의 명령을 둘로 나누고 `Makefile`의 제한을 60분으로 늘렸다(멈춘 시험을 끊는 용도다).
- 망가뜨려 보기 2건: 고른 JDK 기록 빼기 → `TestSameSourceKeepsJDK` FAIL, 잘린 줄 버리기 빼기 → `TestBuildScriptAutomaticFailureHidesCutLogin` FAIL.
- 전체: `bash scripts/check.sh` 모든 검사 통과, `make lint` 0 issues, `make test` 모두 ok. 바꾼 코드를 지나지 않는 다른 e2e는 다시 돌리지 않았다.
- 남은 것: 위 "남은 것"과 같다. Zig의 없는 버전 문구는 확인하지 못했다.

바뀐 부분만 다시 리뷰받아 고친 뒤, 2026-12-26.
- 8, 9: `TestBuildReplacesUninstallableVersion`(앱의 패키지가 없는 실패), `TestBuildKeepsVersionWhenImageIsDenied`, `TestImagesOfRepositoryConfig`(저장소 안팎을 가리키는 링크, 명령에 나온 이미지 이름) PASS.
- 1, 2, 8(로그), 15(`.git`): `TestAutoBuildLanguages` 11개, `TestAutoBuildJavaProjects`의 5개(다중 모듈, 배포사를 적은 버전 파일, toolchain보다 오래된 버전 파일, foojay, 오래된 Gradle) PASS. 저장된 언어 버전이 비었거나 띄우는 JDK와 주 버전이 다르면 실패하게 했다.
- 전체: `bash scripts/check.sh` 모든 검사 통과, `make lint` 0 issues, `make test` 모두 ok.

화면, 2026-12-26.
- 7, 19: `make web-check` 통과(실패 안내, 전에 "Dockerfile 없음"으로 실패한 기록, 환경 변수 도움말, 첫 화면, 앱 만들기). 데스크톱 라이트·다크와 휴대폰 390px 그림으로 확인했다.
- 11, 12(화면): 주 버튼 옆에 어느 쪽으로 배포하는지 보이고 메뉴에서 고른 `rebuild`를 보낸다(`env.test.tsx`). `env_needs_build`, `rebuild`, 새 사유 두 가지의 이름을 머지된 서버 코드와 맞춰 봤다.
- 남은 것: 운영에서의 CodeBuild와 실제 휴대폰 확인.
