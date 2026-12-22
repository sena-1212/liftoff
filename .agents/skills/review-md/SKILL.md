---
name: review-md
description: "저장소의 리뷰 규칙 파일 REVIEW.md(심각도 기준, 보고하지 않을 것, 규칙, 검사)를 만들고, 머지된 PR·revert·장애 기록·사람 리뷰 코멘트로 갱신하고, 20 KB 안으로 응축한다. PR 이력 파일과 리뷰어 평가 세트도 다룬다. 'REVIEW.md 만들어', '리뷰 규칙 갱신', '리뷰 규칙 정리'에 쓴다."
license: MIT
compatibility: "Python 3.11+, git. PR 이력과 코멘트를 읽을 때는 로그인된 gh."
---

# REVIEW.md

## 언제 쓰나

- 쓴다: REVIEW.md를 처음 만들 때, 장애나 롤백이 있은 뒤, 같은 리뷰 코멘트가 반복될 때, 파일이 커졌을 때, 리뷰 규칙·프롬프트·모델을 바꾼 뒤 리뷰어를 다시 확인할 때.
- 쓰지 않는다: PR 리뷰 자체(`pr-review`).

`<skill>`은 이 SKILL.md가 있는 폴더다. REVIEW.md는 리뷰 에이전트만 읽는 파일이다. 구현 에이전트가 읽는 CLAUDE.md·AGENTS.md에 리뷰 규칙을 넣지 않는다.

## 순서

**1. 만들거나 다시 만든다.**
```bash
python3 -I <skill>/kit/learn.py build --repo OWNER/REPO --days 30 --git REPO_DIR \
  --incidents REPO_DIR/.github/pr-review/incidents.jsonl --out REPO_DIR/REVIEW.md
```
파일 두 개를 쓴다. `REVIEW.md`에는 **심각도**, **보고하지 않을 것**, **규칙**, **검사** 네 칸만 있고, 다시 실행해도 손으로 쓴 내용이 그대로 남는다. `.github/pr-review/history.md`에는 **위험 경로**와 **있었던 일**(PR, revert, 장애)이 들어간다. 리뷰 에이전트는 이력 파일을 읽지 않고 위험 점수 계산만 읽는다. 장애나 revert가 있었던 경로는 그 날짜부터 90일 동안 HIGH다(`config.json`의 `incident_days`).
기존 REVIEW.md에 `## 규칙 / Rules` 칸이 없거나 네 칸에 들지 않는 손으로 쓴 칸이 있으면 멈춘다. 내용을 옮긴 뒤 다시 돌리고, 버려도 되면 `--force`를 붙인다.
완료: `WRITE` 줄 두 개와 REVIEW.md 바이트 수.

**2. 네 칸을 채운다.** 저장소의 CI 설정, 테스트, 민감한 코드를 읽고 적는다.
- 심각도: 이 저장소에서 무엇이 실패인지 한두 줄로 적는다(예: "다른 사용자의 데이터가 보이면 blocking"). 아무리 커도 minor인 것도 적는다. "심각한 것만 보고하라"처럼 찾는 것 자체를 줄이는 말은 쓰지 않는다. 리뷰어가 그대로 따라 진짜 문제까지 빠뜨린다.
- 보고하지 않을 것: CI가 이미 막는 것, 생성 파일, 일부러 그렇게 둔 코드. 보안 문제와 데이터 손실은 여기에 적어도 숨겨지지 않는다.
- 규칙 한 줄: `- **R-01** · \`경로\` · 지킬 것 · 확인 방법 · 근거`. 근거는 PR 번호, 장애 기록, 파일·명령 가운데 하나다.
- 코드를 봐도 알 수 없는 것만 적는다: 이 파일을 고쳤을 때 있었던 문제, 꼭 돌려야 하는 확인, 건드리면 안 되는 동작.
- 린트·포맷·타입처럼 CI가 이미 막는 것은 적지 않는다.
- 검사 칸에는 실제로 실행되는 명령만 적는다.

완료: 네 칸이 찼고, 규칙마다 근거가 있고, 검사 명령을 한 번씩 실행해 봤다.

**3. 사람의 리뷰에서 규칙 후보를 뽑는다.**
```bash
python3 -I <skill>/kit/learn.py feedback --repo OWNER/REPO --days 14
```
REVIEW.md를 처음 만들 때는 `--days 365`로 길게 읽는다. PR마다 API를 여러 번 부르므로 PR이 많으면 기간을 줄인다. 길게 읽는 것은 후보를 찾기 위해서다. 오래된 코멘트는 지금 코드에도 맞는지 확인하고, 규칙 수는 늘리지 않는다.
사람이 남긴 글이 `kind`와 함께 나온다: 줄 코멘트(`inline`), AI 지적에 단 답글(`reply_to_bot`), 👎를 받은 AI 지적(`thumbs_down`), 리뷰 본문(`review`), PR 대화(`conversation`). 
- 같은 내용이 두 번 이상 나왔으면 규칙 후보다.
- `reply_to_bot`과 `thumbs_down`은 AI 지적이 틀렸다는 신호다. 그 지적을 낳은 규칙을 고치거나 지울 후보로 본다.
- 후보마다 먼저 린트 규칙이나 테스트로 막을 수 있는지 본다. 막을 수 있으면 그 검사를 추가하자고 제안하고 REVIEW.md에는 넣지 않는다. 판단이 필요한 것만 규칙으로 쓴다.

완료: 후보마다 "검사로 옮김 / 규칙으로 추가 / 넣지 않음"과 이유.

**4. 장애, 롤백, 뒤따른 수정을 반영한다.** 처음 만들 때는 지난 1년의 revert와, 최근 변경을 고친 것으로 보이는 수정(fix-forward)을 뽑는다. 전체 이력이 있는 클론이 필요하다.
```bash
python3 -I <skill>/kit/learn.py outcomes --git REPO_DIR --days 365
```
`fix_forward`는 제목이 수정이고 30일 안에 쓴 줄을 바꾼 변경이라 후보일 뿐이다. `repaired`의 커밋이 정말 문제를 냈는지 diff를 열어 확인한 것만 쓴다. 그런 다음 `incidents.jsonl`의 기록마다 "어느 단계가 잡았어야 했나"를 `missed_by`에 채우고, 재발을 막을 규칙이나 검사를 2~3단계처럼 정한다. 문제를 낸 PR(확인한 fix-forward라면 고친 PR이 아니라 `repaired`의 PR)은 6단계의 평가 사례로 넣는다.
완료: 기록마다 `missed_by`와 후속 조치가 있고, `outcomes` 후보마다 확인됨 / 아님이 있다.

**5. 응축한다.**
```bash
python3 -I <skill>/kit/learn.py condense REPO_DIR/REVIEW.md --root REPO_DIR --repo OWNER/REPO --days 60
```
리뷰 에이전트는 루트 REVIEW.md의 앞 20 KB만 읽고, 넘으면 종료 코드 3이 나온다. 8 KB를 넘으면 응축을 검토하라고 알린다. 삭제 후보(없어진 경로, 60일 동안 인용되지 않은 규칙, 내용이 거의 같은 규칙)를 보고 지우거나 합친다. 그래도 크면 한 폴더에만 해당하는 규칙을 그 폴더의 `REVIEW.md`로 옮긴다. 리뷰 에이전트는 바뀐 파일의 상위 폴더에 있는 `REVIEW.md`도 읽는다. 검사로 옮긴 규칙은 지운다.
완료: 바이트 수가 상한 아래이고, 지운 규칙마다 이유를 적었다.

**6. 리뷰어를 확인한다.** revert, 장애, 뒤따른 수정을 부른 PR과 문제없는 PR을 `.github/pr-review/evals/`에 사례로 둔다([examples/eval-case.json](examples/eval-case.json)). 규칙·프롬프트·모델을 바꿨으면 다시 돌린다.
```bash
python3 -I <skill>/kit/learn.py eval REPO_DIR/.github/pr-review/evals --rules REPO_DIR/REVIEW.md
```
모델 키가 없으면 `pr-review` 3단계 방식으로 사례별 리뷰 JSON을 만들어 `--review-dir`로 채점한다. 이때 리뷰어에게는 기본 브랜치의 REVIEW.md가 아니라 확인하려는(응축하거나 고친) REVIEW.md를 준다. 예전에 저장한 리뷰 JSON을 다시 채점하기만 하면 REVIEW.md를 바꾼 영향은 드러나지 않는다.
완료: `N/N 통과`. 실패가 있으면 어느 사례를 놓쳤는지 보인다.

**7. PR로 올린다.** REVIEW.md 변경은 PR로 올려 사람이 승인한다. 리뷰는 기본 브랜치의 REVIEW.md만 읽으므로 머지된 뒤에 적용된다. REVIEW.md를 바꾸는 PR은 HIGH라서 자동 머지되지 않는다.
완료: PR 링크, 또는 사용자가 직접 올리기로 했다는 확인.

**8. 자동 머지가 안전한지 본다.**
```bash
python3 -I <skill>/kit/learn.py metrics --git REPO_DIR --days 30 --baseline 0.02 --repo OWNER/REPO
```
revert 비율이 기준선의 3배를 넘으면 종료 코드 3과 함께 자동 머지를 끄라고 안내한다. 끄는 것은 사용자가 한다(저장소 변수 `PR_REVIEW_AUTO_MERGE=off`).
`--repo`를 주면 머지된 PR의 리뷰 지적 가운데 코드가 바뀐 지적의 비율과 👎를 받은 지적 수도 등급별로 나온다. 줄이 다른 이유로 바뀐 경우도 세므로 조금 높게 나온다. REVIEW.md를 고친 뒤 이 비율이 떨어지면 쓸모없는 지적이 늘었다는 뜻이니, 6단계 평가 세트로 원인을 찾는다.
완료: revert 비율, 지적 처리 비율, 그리고 3배를 넘었다면 사용자에게 알렸다는 확인.

## 근거

- 각 단계 명령의 출력: 바이트 수, 삭제 후보, `N/N 통과`, revert 비율, 지적 처리 비율.
- 규칙마다 근거(PR 번호, 장애 기록, 파일·명령).

## 하지 말 것

- 규칙을 근거 없이 쓰지 않는다. 일반적인 코딩 조언을 규칙으로 넣지 않는다.
- 네 칸을 스크립트로 덮어쓰지 않는다. `build`는 네 칸을 보존한다.
- REVIEW.md에 PR 이력, 날짜가 붙은 사건 기록, 표를 넣지 않는다. 과거 문제는 규칙 문장으로 바꿔 적고 사건 자체는 이력 파일에 둔다.
- `history.md`를 손으로 고치지 않는다. `build`가 다시 만든다.
- 기본 브랜치의 REVIEW.md를 PR 없이 바로 바꾸지 않는다.
- 삭제 후보를 묻지 않고 한꺼번에 지우지 않는다. 지울 규칙과 이유를 먼저 보인다.
- 평가 사례에 비밀 값이나 고객 자료가 든 diff를 넣지 않는다.
