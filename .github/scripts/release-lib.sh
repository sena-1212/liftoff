#!/usr/bin/env bash
# release.sh와 release-web.sh가 함께 쓰는 GitHub Deployment 기록과 재시도. source로 읽는다.
# Deployment의 상태가 출시가 어디까지 갔는지 알려 준다: queued는 아직 운영을 바꾸지 않음, in_progress는 바꾸기 시작함.
# 부르는 쪽이 environment(Deployment의 환경 이름)를 먼저 정한다.
# 필요한 환경 변수: COMMIT, GH_TOKEN, GH_REPO, RUN_ID, RUN_ATTEMPT, SERVER_URL, ACTOR(실행한 사람), AUTO(true면 자동 출시)

: "${environment:?}"
deployment_id=
run_url="${SERVER_URL:?}/${GH_REPO:?}/actions/runs/${RUN_ID:?}/attempts/${RUN_ATTEMPT:?}"
if [ "${AUTO:-false}" = true ]; then started_by="자동 출시"; else started_by="실행: ${ACTOR:?}"; fi

log() { echo "== $*"; }

summary() { echo "- $*" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"; }

# <이름> <값>을 다음 job이 읽을 출력으로 낸다.
output() { echo "$1=$2" >>"${GITHUB_OUTPUT:-/dev/null}"; }

# 일시 오류를 세 번까지 다시 시도하고, 모두 실패하면 마지막 종료 코드를 돌려준다.
retry() {
  local n status
  for n in 1 2 3; do
    "$@" && return 0 || status=$?
    [ "$n" -eq 3 ] || sleep $((n * 3))
  done
  return "$status"
}

set_status() { # <state> <설명>
  jq -n --arg state "$1" --arg desc "$2" --arg url "$run_url" --arg env "$environment" \
    '{state: $state, description: $desc[:140], log_url: $url, environment: $env, auto_inactive: true}' |
    gh api -X POST "repos/$GH_REPO/deployments/$deployment_id/statuses" --input - >/dev/null
}

# 아직 운영을 바꾸지 않은 Deployment를 만든다.
create_deployment() { # <payload JSON>
  deployment_id=$(jq -n --arg ref "$COMMIT" --arg env "$environment" --arg desc "$started_by" --argjson payload "$1" \
    '{ref: $ref, environment: $env, description: $desc[:140], auto_merge: false, required_contexts: [], production_environment: true, payload: $payload}' |
    gh api -X POST "repos/$GH_REPO/deployments" --input - --jq .id)
  set_status queued "$started_by"
}

# 이 커밋으로 운영을 바꾸기 시작한 적이 있으면 0, 없으면 1. 읽지 못하면 스크립트를 끝낸다.
attempted() {
  local ids id states
  ids=$(gh api "repos/$GH_REPO/deployments?environment=$environment&sha=$COMMIT&per_page=100" --jq '.[].id') || exit 1
  for id in $ids; do
    states=$(gh api "repos/$GH_REPO/deployments/$id/statuses?per_page=100" --jq '[.[].state] | join(" ")') || exit 1
    [[ " $states " != *" in_progress "* ]] || return 0
  done
  return 1
}

# 이 시도가 만든 Deployment를 찾아 deployment_id, deployment_state, deployment_description을 정한다. 없으면 빈 값, 읽지 못하면 실패다.
# 같은 실행의 앞 시도가 끝맺지 못한 것도 이 시도의 것으로 본다.
find_deployment() {
  local id latest state url
  # shellcheck disable=SC2034 # 부르는 쪽이 쓴다.
  deployment_state='' deployment_description=''
  id=$(gh api "repos/$GH_REPO/deployments?environment=$environment&per_page=1" --jq '.[0].id // empty') || return 1
  [ -n "$id" ] || return 0
  latest=$(gh api "repos/$GH_REPO/deployments/$id/statuses?per_page=1" --jq '.[0] // empty') || return 1
  state=$(jq -r .state <<<"$latest")
  url=$(jq -r .log_url <<<"$latest")
  [ "$url" = "$run_url" ] || [[ "$url $state" == "${run_url%/*}/"*" "@(queued|in_progress) ]] || return 0
  deployment_id=$id
  # shellcheck disable=SC2034 # 부르는 쪽이 쓴다.
  deployment_state=$state
  # shellcheck disable=SC2034 # 부르는 쪽이 쓴다.
  deployment_description=$(jq -r .description <<<"$latest")
}
