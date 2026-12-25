#!/usr/bin/env bash
# 실패를 GitHub 이슈로 알리고(open), 다시 성공하면 닫는다(close). 같은 제목의 이슈가 열려 있으면 새로 열지 않고 댓글을 단다.
# failure-issue.sh open <제목> <본문> | close <제목> | open release <server|agent|web> | close release <server|agent|web>
set -euo pipefail

: "${GH_REPO:?}" "${RUN_ID:?}" "${SERVER_URL:?}"
action=${1:?} title=${2:?} body=${3:-}

if [ "$title" = release ]; then
  component=$body
  case $component in
    server) title="서버 출시 실패" ;;
    agent) title="에이전트 출시 실패" ;;
    web) title="화면 출시 실패" ;;
    *) echo "::error::모르는 구성 요소다." && exit 1 ;;
  esac
fi

# 이 실행이 남긴 Deployment에서 출시의 결과를 읽어 본문을 쓴다.
if [ "$action $2" = "open release" ]; then
  environment=production-$component
  # shellcheck source=release-lib.sh
  source "$(dirname "${BASH_SOURCE[0]}")/release-lib.sh"
  result="Deployment 기록을 읽지 못했다. 운영 상태를 직접 확인한다."
  if find_deployment; then
    case $deployment_state in
      '') result="운영을 바꾸기 전에 실패했다." ;;
      queued | in_progress) result="출시가 끊겼고 되돌리기도 끝내지 못했다. 운영 상태를 직접 확인한다." ;;
      *) result=$deployment_description ;;
    esac
  fi
  body="- 커밋: ${COMMIT:?}"$'\n'"- 결과: $result"
fi
run="- 실행: $SERVER_URL/$GH_REPO/actions/runs/$RUN_ID"

# 이 제목으로 열린 이슈의 번호를 새 것부터 낸다.
open_issues() {
  gh api "repos/$GH_REPO/issues?state=open&per_page=100" |
    jq -r --arg title "$title" '.[] | select(.title == $title and .pull_request == null) | .number'
}

comment() { # <이슈 번호> <내용>
  jq -n --arg body "$2" '{body: $body}' | gh api -X POST "repos/$GH_REPO/issues/$1/comments" --input - >/dev/null
}

open_issue() {
  local numbers
  numbers=$(open_issues) || return 1
  if [ -n "$numbers" ]; then
    comment "${numbers%%$'\n'*}" "$body"$'\n'"$run"
  else
    jq -n --arg title "$title" --arg body "$body"$'\n'"$run" '{title: $title, body: $body}' |
      gh api -X POST "repos/$GH_REPO/issues" --input - >/dev/null
  fi
}

close_issue() {
  local numbers number
  numbers=$(open_issues) || return 1
  for number in $numbers; do
    # 먼저 닫아야 다시 시도할 때 같은 댓글이 또 달리지 않는다.
    jq -n '{state: "closed", state_reason: "completed"}' | gh api -X PATCH "repos/$GH_REPO/issues/$number" --input - >/dev/null || return 1
    comment "$number" "다시 성공해 닫는다."$'\n'"$run" || echo "::warning::닫은 이슈 #$number에 실행 주소를 남기지 못했다."
  done
}

case $action in
  open | close) ;;
  *) echo "::error::open 또는 close를 넣는다." && exit 1 ;;
esac
for n in 3 6 0; do
  if "${action}_issue"; then exit 0; fi
  sleep "$n"
done
echo "::error::실패 이슈를 처리하지 못했다($action)."
exit 1
