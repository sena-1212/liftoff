# landing-page

공개 주소를 열면 바로 로그인 화면이라, 처음 온 사람은 무엇을 하는 곳인지 알 수 없다. 소개용 메인 화면을 만들고 로그인 화면은 `/login`으로 옮긴다.
화면(`web/`)만 바꾸고 서버 API, DB, 인프라는 그대로 둔다. 사용자가 intent와 spec 없이 이 plan만 쓰기로 했다.
하지 않을 것: 가입 화면과 가입 버튼(처음 로그인하면 가입된다), 보여 줄 실제 값이 없는 고객 로고·후기·요금·수치, 아직 화면에서 할 수 없는 되돌리기 소개, 운영 공개.

| 상태 | `/` | `/login` |
|---|---|---|
| 처음 확인하는 중 | 로딩 | 로딩 |
| 로그인 안 함 | 메인 화면 | 로그인 화면 |
| 로그인함 | 지금처럼 앱, 승인 대기, 승인 취소 화면 | `/`로 이동 |
| 서버에 연결할 수 없음 | 메인 화면(안내 없음, 버튼을 누르면 `/login`에서 알림) | 지금의 연결 오류 화면 |

- 연결에 실패한 뒤 다시 확인하는 동안에는 보던 화면을 그대로 둔다. 창으로 돌아오거나 인터넷이 다시 연결되면 저절로 다시 확인한다. `다시 시도` 버튼은 `/login`에만 있다.
- `/admin/users`를 로그인 없이 열거나 그 화면에서 세션이 끝나면 `/login`으로 보낸다. 로그아웃하면 어느 화면에서든 `/`로 간다.

## 바뀌는 파일
- `web/src/App.tsx`, `web/src/screens/Root.tsx`, `web/src/screens/Users.tsx` — `/login` 경로, 상태별로 보일 화면
- `web/src/screens/Landing.tsx`, `web/src/screens/Landing.module.css`(새 파일) — 메인 화면
- `web/src/screens/Login.tsx`, `web/src/screens/Login.module.css` — 상태별로 보일 화면, 로고에서 메인 화면으로 가는 링크, 간결한 오류 문구
- `web/src/components/SiteHeader.tsx`, `web/src/components/SiteHeader.module.css`(새 파일) — 메인 화면과 로그인 화면이 함께 쓰는 위 막대
- `web/src/components/AppFrame.tsx` — 로그아웃하면 `/`로 바로 옮긴다
- `web/src/components/EntryPage.tsx` — 쓰는 곳이 없어진 `titleRef`를 뺀다
- `web/src/components/AppExample.tsx`(새 파일), `web/src/screens/Home.tsx`, `web/src/screens/Home.module.css` — 앱 구성 예시 그림을 옮겨 두 화면이 함께 쓴다. 앱 화면에서 준비 중이라는 문장과 시계 아이콘을 뺀다
- `web/src/components/StatusText.tsx`, `web/src/components/StatusText.module.css` — 배포 실패에 쓰는 색
- `web/src/theme.ts` — 라이트 모드의 회색 톤, 파랑을 쓰는 곳을 적은 주석
- `web/src/styles.css`, `web/src/components/EntryPage.module.css` — 바탕의 점무늬를 없애고 라이트 모드의 바탕과 선 색을 바꾼다
- `web/index.html` — `description`, `og:title`, `og:description`. 미리보기 이미지는 넣지 않는다
- `web/src/App.test.tsx`
- `intent/user-onboarding.md` — 3단위에서 할 일이 있는 곳
- `plan/landing-page.md`

## 작업 순서
- [x] 1. **주소 나누기.** 위 표대로 한다. 메인 화면은 제목, `Sign in`, 연결 안내만 먼저 만든다. GitHub 로그인이 실패하면 서버는 지금처럼 `/?login_error=`로 보내고, 화면이 그 값을 유지한 채 바로 `/login`으로 옮겨(`replace`) 이유를 보인다.
  - 파일: `web/src/App.tsx`, `web/src/screens/Root.tsx`, `web/src/screens/Users.tsx`, `web/src/screens/Login.tsx`, `web/src/screens/Login.module.css`, `web/src/screens/Landing.tsx`, `web/src/screens/Landing.module.css`, `web/src/components/SiteHeader.tsx`, `web/src/components/SiteHeader.module.css`, `web/src/components/AppFrame.tsx`, `web/src/components/EntryPage.tsx`, `web/src/App.test.tsx`
  - 확인: `web/src/App.test.tsx`에서 표의 칸마다 한 번씩, 로그인 오류, `/`와 `/admin/users`에서 로그아웃과 세션 종료, 연결 실패 뒤 다시 시도하는 동안과 창에 돌아왔을 때 화면이 남아 있는지. 기존 로그인 화면 시험은 `/login`으로 옮긴다
- [x] 2. **메인 화면과 오류 문구.** 버튼은 모두 `/login`으로 간다. 예시 그림은 스크린 리더에만 예시라고 알린다. 위에서부터:
  1. 위 막대: 로고, `Sign in`
  2. "GitHub에 푸시하면 배포까지 끝나요": 설명, `시작하기`
  3. 앱 구성 그림: Source → App → Network
  4. "이렇게 배포해요": 저장소 연결(Dockerfile이 있는 저장소), 코드 푸시(명령과 배포 진행 목록), 앱 접속
  5. "배포하는 동안에도 앱은 계속 열려 있어요": 새 버전이 정상일 때, 문제가 있을 때
  6. "GitHub 계정만 있으면 가입할 수 있어요": `시작하기`

  로그인 오류(취소, 만료, GitHub 연결 실패, 그 밖)와 서버 연결 실패는 이유를 구분해 짧게 알린다.
  - 파일: `web/src/screens/Landing.tsx`, `web/src/screens/Landing.module.css`, `web/src/screens/Root.tsx`, `web/src/screens/Login.tsx`, `web/src/screens/Login.module.css`, `web/src/components/AppExample.tsx`, `web/src/screens/Home.tsx`, `web/src/screens/Home.module.css`, `web/src/components/StatusText.tsx`, `web/src/components/StatusText.module.css`, `web/src/theme.ts`, `web/index.html`, `web/src/App.test.tsx`
  - 확인: `web/src/App.test.tsx`에서 버튼의 주소, 그림의 이름, 오류마다 문구, 다시 연결됐을 때의 화면. 1440px·390px·320px에서 라이트와 다크 캡처
- [x] 3. **확인과 리뷰.** 화면을 본 사용자의 지적대로 점무늬와 라이트 모드 색을 고친다. 새 세션의 코드 리뷰를 받는다.
  - 파일: `web/src/styles.css`, `web/src/theme.ts`, `web/src/components/EntryPage.module.css`, `web/src/screens/Landing.module.css`, `web/src/screens/Home.module.css`, `web/src/App.test.tsx`, `intent/user-onboarding.md`, `plan/landing-page.md`
  - 확인: `make web-check`, 아래의 브라우저 확인

## 테스트
- `make web-check`(형식, 타입, 시험, 빌드). Go 시험과 e2e는 지나는 코드가 없어 돌리지 않는다.
- 빌드한 화면과 흉내 낸 API 응답으로 메인 화면 → `Sign in` → 로그인 화면, 로그인한 화면 → 로그아웃, 로그인 오류, 연결 실패와 복귀를 브라우저로 확인한다. 실제 GitHub 로그인은 2단위에서 운영 주소로 확인했고, GitHub로 보내는 주소와 서버 처리가 그대로라 다시 하지 않는다.

## 결정·메모
- `/`는 지금처럼 `/api/me`의 답을 기다렸다가 화면을 정한다. 로그인한 사용자에게 메인 화면이 잠깐 비치지 않는다. 서버가 꺼져 있으면 Cloudflare가 바로 오류로 답한다. 오류 없이 응답만 늦으면 기존 제한 시간(15초, 한 번 다시 시도)까지 로딩이 보인다.
- 로그인 실패를 서버가 바로 `/login`으로 보내게 하지 않은 것은 서버와 화면의 공개 순서를 맞출 필요가 없게 하려는 것이다.
- `/login`으로 가는 버튼에만 `as={Link}`를 쓴다. 앱 전체를 astryx의 `LinkProvider`로 감싸면 `GitHub로 로그인`까지 화면 안의 이동이 되어 로그인이 깨진다.
- 로그아웃은 `flushSync`로 `/`에 먼저 옮긴다. 빼면 `/admin/users`가 로그아웃을 먼저 알고 `/login`으로 보낸다. 실제 브라우저에서는 8번 모두 `/login`으로 갔고, 시험에서는 가끔 통과하기도 한다.
- React Query는 다시 확인하는 동안 `isError`를 푼다. 보던 화면을 지키려고 실패한 적이 있는지(`errorUpdatedAt`)로 판단한다.
- 메인 화면에는 준비 중, 관리자 승인 안내와 눈에 보이는 `예시` 표시를 두지 않는다(사용자 결정). 이 화면은 저장소 연결과 앱 만들기까지 되는 서비스를 소개하고, 승인 안내는 로그인 화면에 있다. 앱 화면의 준비 중 문장도 같은 이유로 뺐다.
- 메인 화면의 연결 안내에는 `다시 시도` 버튼을 두지 않는다(사용자 지적). 소개는 연결 없이도 읽을 수 있고, `시작하기`를 누르면 `/login`에서 다시 시도할 수 있다.
- 바탕에 점무늬를 두지 않는다(사용자 결정). 라이트 모드에서만 눈에 띄어서 빼기로 했고, 다크 모드에도 옅게 있던 것을 함께 뺐다.
- 메인 화면은 해요체, 로그인 화면과 앱 화면은 합니다체다.
- 2026-12-18 3단위와 함께 운영에 공개했다. `/login`을 직접 열면 화면이 나오고 CSP 위반이 없다.
