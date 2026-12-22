---
name: post-deploy-watch
description: "배포 직후 서비스를 설정한 임계값으로 지켜보고, 같은 이상이 연속으로 확인되면 이전 버전으로 되돌린다. 장애를 기록해 REVIEW.md 갱신으로 넘긴다. '배포 후 확인', '카나리 확인', 'post-deploy watch'에 쓴다."
license: MIT
compatibility: "Python 3.11+. 배포한 서비스에 닿는 네트워크."
---

# Post-deploy Watch

## 언제 쓰나

- 쓴다: 머지된 변경이 배포된 직후, 특히 사람 리뷰 없이 자동 머지된 변경이 나간 뒤.
- 쓰지 않는다: 배포 전 리뷰(`pr-review`), 원인 분석이 끝난 뒤의 규칙 정리(`review-md`).

`<skill>`은 이 SKILL.md가 있는 폴더다. 특정 배포 플랫폼에 묶여 있지 않다. 무엇을 볼지와 어떻게 되돌릴지는 대상 저장소의 `.github/pr-review/watch.json`에 적는다. 배포가 끝날 때마다 자동으로 돌리려면 [examples/post-deploy-watch.yml](examples/post-deploy-watch.yml)을 저장소의 배포 방식에 맞게 고쳐 쓴다.

## 순서

**1. 설정을 확인한다.** `watch.json`이 없으면 [examples/watch.json](examples/watch.json)을 바탕으로 사용자와 함께 만든다. 정할 것:
- `checks`: 헬스 체크 주소(`url`, `expect_status`, `max_latency_ms`)나 숫자 하나를 출력하는 명령(`command`, `max`). 임계값은 사용자가 정한 절대값만 쓴다. 명령 체크에는 `max`가 꼭 있어야 한다. 주소가 응답하지 않으면(연결 거부, 시간 초과) 이상으로 세고, 명령이 실패하거나 숫자를 내지 않으면 판정 불확실로 둔다.
- `rollback_command`: 이전 버전으로 되돌리는 명령 하나. 배포 플랫폼의 롤백 명령, 이전 버전 재배포, revert 커밋 푸시 가운데 저장소에 맞는 것.
- `rollback_mode`: `auto`(기본. 이상이 확인되면 바로 되돌림) / `approve`(되돌리기를 준비하고 사람 승인).
- `confirm`: 같은 이상이 몇 번 연속 확인돼야 경보로 볼지(기본 3).

완료: 사용자가 임계값, `rollback_command`, `rollback_mode`를 직접 확인했다. 추측한 값이나 명령을 넣지 않는다.

**2. 배포 전에 기준값을 잡는다.**
```bash
python3 -I <skill>/scripts/watch.py baseline --config REPO/.github/pr-review/watch.json --out /tmp/baseline.json
```
완료: 체크마다 `ok`가 나왔다. 배포 전부터 `bad`인 체크는 관찰에서 빠지므로 사용자에게 알린다.

**3. 배포 뒤 지켜본다.**
```bash
python3 -I <skill>/scripts/watch.py watch --config REPO/.github/pr-review/watch.json --baseline /tmp/baseline.json \
  --sha DEPLOYED_SHA --prs 12,13 --paths src/a.py,src/b.py --execute \
  --incidents REPO/.github/pr-review/incidents.jsonl
```
`--execute`는 사용자가 1단계에서 자동 되돌리기를 승인한 저장소에서만 붙인다. 결과는 종료 코드로 나온다.

| 종료 코드 | 뜻 | 다음에 할 일 |
|---|---|---|
| 0 | 이상 없음 | 끝. 관찰한 체크와 횟수를 보고한다 |
| 10 | 이상 확인, 되돌림 | 2단계 체크를 다시 돌려 회복을 확인한다 |
| 11 | 이상 확인, 되돌리지 않음 | `approve` 모드이거나 `--execute`가 없거나 되돌리기 명령이 실패했다. 증상과, 실패했다면 출력의 `rollback_error`를 보이고 사용자의 답을 기다린다 |
| 12 | 판정 불확실 | 관찰이 끝날 때 정상으로 확인되지 않은 체크(신호를 못 읽었거나, 이상이 보였지만 연속 횟수에 못 미침)를 알리고 사용자가 직접 확인하게 한다. 되돌리지 않는다 |

완료: 종료 코드와 출력 JSON을 보였다.

**4. 되돌린 뒤 회복을 확인한다.** 2단계 명령을 다시 돌려 체크가 `ok`로 돌아왔는지 본다. 돌아오지 않으면 되돌리기로 풀리지 않는 문제다. 바로 사용자에게 알린다. 자동으로 되돌려도 안전하다는 전제는 스키마와 데이터 포맷 변경이 두 단계로 나뉘어 머지됐다는 것이고, 그 확인은 PR 리뷰가 한다.
완료: 되돌린 뒤의 체크 결과.

**5. 기록을 먼저 넘긴다.** `incidents.jsonl`에 추가된 줄의 `missed_by`(어느 단계가 잡았어야 했나)를 채우고, `paths`가 비어 있으면 원인 경로를 적는다. 그런 뒤 `review-md` 스킬로 `history.md`와 REVIEW.md에 반영하고 그 PR을 리뷰어 평가 사례로 넣는다. 변경은 PR로 올린다. 이 PR이 기본 브랜치에 머지돼야 장애 경로가 HIGH가 된다.
완료: 기록 한 줄과 `review-md`로 넘겼다는 확인.

**6. 원인을 고친다.** 수정은 PR로 만들고 `pr-review`와 머지 게이트를 그대로 거친다. 5단계의 기록 PR이 머지되기 전에는 그 경로가 아직 HIGH가 아니므로, 그 전에 올린 수정 PR은 자동 머지에 맡기지 말고 사람이 머지한다. 서둘러 프로덕션에 직접 고치지 않는다.
완료: 수정 PR 링크나 수정하지 않기로 한 이유.

## 근거

- 2~4단계 명령의 출력과 종료 코드.
- 되돌린 뒤 다시 돌린 체크 결과.

## 하지 말 것

- `rollback_command`와 임계값을 추측하거나 지어내지 않는다. 사용자가 확인한 값만 쓴다.
- 이상이 한 번 보였다고 되돌리지 않는다. 연속 확인은 스크립트가 센다.
- 판정이 불확실할 때 "이상 없음"이라고 보고하지 않는다.
- 되돌려도 회복되지 않는데 되돌리기를 반복하지 않는다.
- 체크 주소나 명령에 든 토큰·비밀 값을 출력하지 않는다. 스크립트도 되돌리기 명령을 출력하지 않는다.
