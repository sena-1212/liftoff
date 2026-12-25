#!/usr/bin/env bash
# 실패를 GitHub 이슈로 알린다. 같은 제목의 이슈가 열려 있으면 새로 열지 않고 댓글을 단다.
#
# 사용법: notify-failure.sh <제목> <본문>       본문 뒤에 실행 주소를 붙인다.
#         notify-failure.sh release <이름>     이 실행이 남긴 Deployment에서 출시의 결과를 읽어 알린다. 이름은 server, agent, web이다.
# 필요한 환경 변수: GH_TOKEN, GH_REPO, RUN_ID, SERVER_URL. release는 COMMIT과 release-lib.sh의 것도 필요하다.
set -euo pipefail

: "${GH_REPO:?}" "${RUN_ID:?}" "${SERVER_URL:?}"
title=${1:?} body=${2:?}

if [ "$title" = release ]; then
  case $body in
    server) title="서버 출시 실패" ;;
    agent) title="에이전트 출시 실패" ;;
    web) title="화면 출시 실패" ;;
    *) echo "::error::모르는 구성 요소다." && exit 1 ;;
  esac
  environment=production-$body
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
body+=$'\n'"- 실행: $SERVER_URL/$GH_REPO/actions/runs/$RUN_ID"

notify() {
  local issues number
  issues=$(gh api "repos/$GH_REPO/issues?state=open&per_page=100") || return 1
  number=$(jq -r --arg title "$title" '[.[] | select(.title == $title and .pull_request == null)][0].number // empty' <<<"$issues") || return 1
  if [ -n "$number" ]; then
    jq -n --arg body "$body" '{body: $body}' | gh api -X POST "repos/$GH_REPO/issues/$number/comments" --input - >/dev/null
  else
    jq -n --arg title "$title" --arg body "$body" '{title: $title, body: $body}' | gh api -X POST "repos/$GH_REPO/issues" --input - >/dev/null
  fi
}

for n in 3 6 0; do
  if notify; then exit 0; fi
  sleep "$n"
done
echo "::error::실패를 이슈로 알리지 못했다."
exit 1
