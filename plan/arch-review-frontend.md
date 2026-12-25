# arch-review-frontend

2026-12-19 구조 검토의 프런트엔드 지적(F1~F11)을 `web/`에서 고친다. Go 코드는 바꾸지 않는다. 작업 지시서·PR의 W1~W11은 F1~F11과 같은 번호다(W = F).

## 바뀌는 파일
- `web/src/api.ts`(앱 한 개 읽기 `getApp`, `Retry-After` 날짜 형식)
- `web/src/queries.ts`(내 정보가 바뀌면 개인 데이터 비우기, 내 정보 확인의 자기 무효화 제외, 쓰기 요청 `networkMode`, 목록 폴링 늦추기, GitHub 읽기 신선도 공유)
- `web/src/githubSource.ts`(화면 코드 import 제거, 미리 읽기 시작 콜백)
- `web/src/App.tsx`
- `web/src/screens/loaders.ts`(NewApp 화면의 지연 로더 하나)
- `web/src/screens/newAppQueries.ts`(가져오기 화면에서만 쓰는 쿼리: 브랜치 읽기, 앱 만들기, 만들기 확인)
- `web/src/screens/usersQueries.ts`(사용자 화면에서만 쓰는 쿼리)
- `web/src/screens/Root.tsx`, `web/src/screens/Home.tsx`, `web/src/screens/NewApp.tsx`, `web/src/screens/Users.tsx`
- `web/src/screens/Home.module.css`, `web/src/screens/Users.module.css`
- `web/src/test/server.ts`(AbortSignal 처리, 요청 매개변수 읽기, `GET /api/apps/{name}`)
- `web/src/test/setup.ts`(가짜 시계를 testing-library가 알아보게 함)
- `web/src/App.test.tsx`
- `plan/arch-review-frontend.md`

## 작업 순서
- [x] 1. 시험 기반: 가짜 fetch가 `AbortSignal`을 따르고, 요청 매개변수를 순서와 무관하게 읽고, `GET /api/apps/{name}`을 답한다. 가짜 시계 설정을 둔다. 파일: `web/src/test/server.ts`, `web/src/test/setup.ts`. 확인: `cd web && npx vitest run` 기존 시험 통과.
- [x] 2. F2·F1·F3: 내 정보 확인의 403·401이 스스로를 다시 부르지 않고, 내 정보의 로그인 이름이 바뀌거나 로그아웃되면 개인 데이터를 취소·비우고 화면 상태를 새로 시작하며, 쓰기 요청은 오프라인에서도 바로 시도해 실패를 보인다. 파일: `web/src/queries.ts`, `web/src/screens/Root.tsx`, `web/src/screens/NewApp.tsx`, `web/src/screens/Users.tsx`, `web/src/App.test.tsx`. 확인: 403 한 번만 확인, A→B·A→로그아웃→B, 오프라인→재연결 시험.
- [x] 3. F4: 앱 목록·사용자 목록을 새로 읽지 못하면 보던 내용에 "새로 읽지 못함"과 다시 시도를 보이고, 처리한 사용자 줄은 그동안 막으며, 폴링은 `Retry-After`까지 멈추고 실패가 이어지면 간격을 늘린다. 파일: `web/src/api.ts`, `web/src/queries.ts`, `web/src/screens/Home.tsx`, `web/src/screens/Users.tsx`, `web/src/App.test.tsx`. 확인: 가짜 시계로 429·5xx 폴링 간격, 목록 실패 안내 시험.
- [x] 4. F5: 만들기 응답을 받지 못하면 "만들어졌는지 모른다"고 알리고, 확인하기가 `GET /api/apps/{이름}`으로 결과를 가려 만들어졌으면 처음 화면으로, 없으면 다시 시도하게 한다. 파일: `web/src/api.ts`, `web/src/screens/newAppQueries.ts`, `web/src/screens/NewApp.tsx`, `web/src/App.test.tsx`. 확인: 서버는 만들었는데 응답이 끊긴 경우·만들지 못한 경우·확인도 실패한 경우 시험.
- [x] 5. F6·F11·F8: GitHub 읽기가 미리 읽기와 화면에서 같은 신선도를 쓰고(창 복귀는 그대로 다시 읽음), 화면 로더를 라우트와 버튼이 같이 쓰고, 배포 버튼 옆에 고른 저장소를 보인다. 파일: `web/src/queries.ts`, `web/src/githubSource.ts`, `web/src/App.tsx`, `web/src/screens/loaders.ts`, `web/src/screens/newAppQueries.ts`, `web/src/screens/usersQueries.ts`, `web/src/screens/Users.tsx`, `web/src/screens/Home.tsx`, `web/src/screens/NewApp.tsx`, `web/src/App.test.tsx`. 확인: 미리 읽은 뒤 들어가면 요청이 늘지 않는 시험, 검색으로 가려진 저장소가 버튼 옆에 보이는 시험.
- [x] 6. F7: 실제 시간 대기(`setTimeout` 50·200ms)로 하던 부정 확인을 가짜 시계·잡았다 놓기로 바꾸고, 폴링 시험의 자동 시계 진행을 없앤다. 파일: `web/src/App.test.tsx`. 확인: 바뀐 시험 5회 반복.
- [x] 7. F9·F10: 내부 표현에 기대던 시험을 공개 동작으로 바꾸고, 좁은 화면에서도 표 머리글과 가입일 이름이 보조 기술에 남게 한다. 파일: `web/src/App.test.tsx`, `web/src/screens/Users.tsx`, `web/src/screens/Users.module.css`, `web/src/screens/NewApp.tsx`(`toAppName` export 제거). 확인: `make web-check`.

## 테스트
| 완료 기준 | 확인 |
|---|---|
| 형식·타입·시험·빌드 통과, 첫 묶음 경고 기준(1100kB) 이내 | `make web-check` |
| 시간에 기대는 시험이 흔들리지 않는다 | 전체 시험 5회 반복(`cd web && npx vitest run` 5번) |

## 결정·메모
- F2: `QueryCache.onError`의 두 번째 인자(query)로 내 정보 확인 자신의 401·403은 다시 부르지 않게 했다. 다른 요청의 401·403은 그대로 내 정보를 다시 확인한다.
- F1: 키에 사용자를 넣는 대신, 내 정보의 로그인 이름이 바뀌거나 로그아웃되면 `me` 밖의 모든 조회를 지우고(진행 중인 읽기도 함께 취소됨) Home·Source·Users를 로그인 이름 key로 새로 시작한다. 근거 출처의 "로그인·로그아웃 때 캐시 초기화"(Apollo 등) 방식이다. GitHub 계정 ID만 담긴 `sessionStorage` 값(`liftoff-github-accounts`)은 건드리지 않는다(`githubSource.ts`와 `queries.ts`가 서로 import하게 되고, 개인 정보 없이 설치 ID만 있다).
- F3: 근거 4곳(PARTIAL)이라 `networkMode: 'always'`만 쓴다. 브라우저의 온라인 표시는 참고만 하므로 오프라인 제출을 막는 화면은 더하지 않는다. 재연결 때 몰래 실행되지 않고, 보낸 요청이 실패하면 기존 오류 안내가 보인다.
- F4: 연속 실패 횟수는 Query 상태에 없어 `QueryCache`의 `onError`·`onSuccess`로 조회별로 센다. `Retry-After`는 폴링뿐 아니라 창 복귀·재연결 때 다시 읽기도 그 시각까지 막는다(근거 노트). 사용자 목록은 줄 전체를 막지 않고, 처리한 줄만 새 목록을 읽을 때까지 막는다.
- F5(근거 없음 → 다수 방식): 목록의 이름·소스 일치를 판정 규칙으로 쓰지 않는다. 서버에 이미 있는 `GET /api/apps/{name}`(본인 앱만, 없으면 404)로 확인한다. 저장소·브랜치·포트·준비 확인 경로가 모두 같은 앱이 있으면 만들어진 것으로 보고(같은 내용이면 같은 요청이라는 멱등 키 규칙), 하나라도 다르면 이름이 이미 쓰이는 것으로 안내한다. `GET /api/apps/{name}`이 포트와 경로를 돌려주므로 응답을 놓친 경우만 확인하는 방식으로 줄이지 않았다. 404는 서버가 아직 처리 중일 수 있어 "아직 찾지 못했습니다"로만 알리고 모름 상태를 유지하며(다시 확인하기·다시 만들기를 고를 수 있다), 확인이 실패해도 모름 상태를 유지한다. 다시 만들었을 때 이름이 이미 쓰이면(`name_taken`, 응답을 놓친 요청이 뒤늦게 저장된 경우 포함) 같은 확인을 써서 같은 앱이면 그 앱의 첫 배포(응답을 놓친 적이 없거나 그 뒤에 다른 배포가 있었으면 첫 화면)로 보내 새 이름으로 또 만들지 않게 한다. 결과를 모르는 오류는 응답을 받지 못했거나(전송 실패·시간 초과) 서버 코드 없이 5xx가 온 경우다. 서버 멱등 키는 이 브랜치의 범위 밖이다. 자동 재전송은 하지 않는다. 확인이 끝나기 전에는 폼을 막는다.
- F6: 신선도 30초를 GitHub 조회 옵션 한 곳에 두고 미리 읽기와 화면이 같이 쓴다. 창으로 돌아오면 `'always'`로 다시 읽어 GitHub에서 권한을 바꾸고 돌아온 경우가 바로 보인다.
- F7: 가짜 시계 시험이 `findBy`·`waitFor`를 쓸 수 있도록 `setup.ts`에서 testing-library가 vitest의 가짜 시계를 알아보게 한다. 부정 확인은 조건이 일어나는 동기 시점에 보거나, 응답을 잡았다 놓은 뒤 화면 결과를 기다리거나, 가짜 시계로 모든 대기 작업을 흘려 보낸 뒤에 한다.
- F8: 검색으로 목록에서 가려져도 제출은 막지 않고(근거 노트), 고른 저장소를 접힌 목록 자리에 항상 보인다.
- F9: 이름 규칙(`toAppName`)은 화면에서 저장소를 골라 앱 이름 칸으로 확인하고 export를 없앴다. 가짜 fetch의 입력 형태(문자열 경로) 가정은 화면 코드가 문자열만 쓰므로 그대로 둔다.
- F10: 좁은 화면에서 머리글을 `display: none` 대신 화면에만 숨기고, 가입일 칸에 좁은 화면에서만 읽히는 이름을 붙인다. jsdom은 CSS를 쓰지 않으므로 이름은 DOM으로, 좁은 화면 배치는 CSS 검토로만 확인했다(브라우저 접근성 트리는 확인하지 못함).
- F11: `screens/loaders.ts`의 `loadNewApp`을 라우트와 가져오기 버튼이 같이 쓴다. `githubSource.ts`는 화면을 import하지 않고, 버튼이 넘긴 콜백만 부른다.
- 시험 정리: `Date.now` 등 스파이 복원, 창 복귀 리스너 해제, 온라인 표시 복원은 `setup.ts`의 `afterEach`가 하므로 시험이 중간에 실패해도 다음 시험에 남지 않는다.
- 번들: 새 코드로 첫 묶음이 1,100kB 경고 기준을 넘어(1,100.94kB) 가져오기 화면·사용자 화면에서만 쓰는 쿼리(`branchesQuery`, 앱 만들기·확인, `usersQuery`, `useChangeStatus`)를 `queries.ts`에서 각 화면 옆 파일로 옮겼다. 결과는 1,099.97kB로 기준 안이다(여유가 30바이트 정도라, 첫 묶음에 코드를 더할 때는 다시 재야 한다). 지시서의 "만들기 확인을 `queries.ts`에"와 달라진 점이다. 내 정보 확인은 `onSuccess`에서 로그인 이름을 비교한다(`setQueryData`로 넣는 값은 로그아웃이 직접 비운다).
