# config.json

대상 저장소의 `.github/pr-review/config.json`에 있는 값이다. 적지 않은 값은 기본값을 쓴다. 자동 머지 등급은 워크플로도 함께 바뀌어야 하므로 파일을 고치지 말고 `setup.py --apply --update --auto-merge ...`로 바꾼다.

| 값 | 기본 | 뜻 |
|---|---|---|
| `auto_merge` | `"off"` | 사람 없이 머지할 가장 높은 등급. `off` / `low` / `medium` |
| `provider` | `"auto"` | 리뷰 모델 제공사. `auto`는 PR을 쓴 쪽과 다른 회사를 고른다. `openai` / `anthropic`으로 고정할 수 있다 |
| `model` | `""` | 제공사가 하나로 정해졌을 때의 모델 이름 |
| `openai_model` | `""` | OpenAI 모델 이름. 비우면 기본 모델을 쓴다 |
| `anthropic_model` | `""` | Anthropic 모델 이름. 없으면 Anthropic을 쓰지 않는다 |
| `language` | `"Korean"` | 리뷰 글의 언어 |
| `sensitive_paths` | `[]` | 항상 HIGH로 볼 경로 glob |
| `skip_paths` | `[]` | 모델 리뷰에서 뺄 경로 glob. lock 파일, 생성 코드, 바이너리는 적지 않아도 빠진다 |
| `skip_bots` | `true` | 봇 계정이 올린 PR은 리뷰도 자동 머지도 하지 않는다. 에이전트가 봇 계정으로 PR을 올리면 `false`로 둔다 |
| `skip_labels` | `[]` | 이 라벨이 붙은 PR은 건너뛴다 |
| `skip_title_keywords` | `[]` | 제목에 이 단어가 있는 PR은 건너뛴다 |
| `max_rounds` | `3` | PR 하나에 모델 리뷰를 몇 번까지 하고 사람에게 넘길지 |
| `incident_days` | `30` | 장애나 revert가 있었던 경로를 HIGH로 두는 기간(일). 배포가 드물거나 장애의 피해가 큰 저장소는 늘린다 |
| `split_lines` | `200` | 이 줄 수를 넘으면 PR을 나눌 수 있는지 묻는다 |
| `split_files` | `10` | 이 파일 수를 넘으면 PR을 나눌 수 있는지 묻는다 |
| `max_model_kb` | `100` | 모델에 주는 입력 한도(KB). 넘는 PR은 모델 리뷰 없이 사람에게 간다. 올리면 그만큼 큰 PR도 자동 머지 대상이 된다 |
| `max_output_tokens` | `16000` | 모델 응답 상한. 사고에 쓴 토큰도 든다 |
| `model_timeout_sec` | `180` | 모델 호출 한 번의 제한 시간(초) |
| `verify_blocking` | `true` | 막는 지적을 파일 전체와 대조해 한 번 더 확인한다. 막는 지적이 있는 PR에서만 호출이 늘어난다 |

## 모델 리뷰가 끝나지 않을 때

워크플로 로그의 `Model review failed:` 줄을 본다.

- `cut off`: `max_output_tokens`를 올린다.
- `timed out`: `model_timeout_sec`를 올린다. 리뷰 하나에 모델을 많으면 네 번 부르므로(리뷰와 확인, 각각 한 번씩 재시도), 네 배 한 시간이 워크플로의 `timeout-minutes`를 넘지 않게 한다. 자동 머지를 켰으면 CI를 기다리는 20분도 그 안에 든다.
- `model input limit`: PR을 나누거나 `max_model_kb`를 올린다.
