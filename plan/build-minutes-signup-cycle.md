# build-minutes-signup-cycle

## 결정·메모
- 간격은 30일 고정이 아니라 매달 같은 날이다 — 사용자가 일반적인 방식으로 하라고 했고, Netlify·Supabase·Stripe가 이 방식이다 — 틀렸을 때 비용: `usageSQL`의 간격만 바꾼다.
- 주기는 저장하지 않고 `users.created_at`에서 계산한다 — 마이그레이션이 없고 기존 사용자에게 바로 적용된다 — 틀렸을 때 비용: 주기를 사용자별로 바꿔야 하면(요금제 등) 시작일 열을 더한다.
- 시작일은 늘 가입한 날에서 달 수를 더해 구한다 — 앞 주기의 시작에서 한 달씩 더하면 31일 가입자가 2월 뒤로 28일에 머문다.
- 가입 시각(`created_at`)도 시험 시계를 따르게 했다. 운영에서는 시계를 설정하지 않아 그대로 DB의 `now()`다.
- 출시 즉시 기존 사용자의 지난달 말 빌드가 지금 주기에 들어올 수 있다. 출시 전에 `docs/operations.md`의 SQL로 새로 소진되는 사용자가 있는지 본다.

완료 기준 확인(2026-12-23):
- 1~4: `make test PKG=./internal/store/ RUN='BuildUsage'`, `make test PKG=./internal/queue/ RUN='BuildMinutes'` → `ok`. 가입일과 현재 시각 236,800쌍에서 계산식과 하나씩 더해 찾은 주기 시작이 모두 같았다.
- 5: `make test PKG=./internal/api/ RUN='FailureAndUsage|AdminBuildLimit'`, `make test PKG=./internal/queue/ RUN='BuildExhaustion'` → `ok`
- 6: `make test PKG=./internal/queue/ RUN='BuildExhaustion'`, `make test PKG=./internal/remote/ RUN='Exhausted'` → `ok`
- 7: `make web-check` → 시험 444개 통과, 빌드 성공
- 8: 운영에 출시한 뒤 확인한다.
