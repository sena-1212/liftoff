#!/usr/bin/env bash
# 커밋 태그 이미지의 다이제스트를 운영 버전으로 올리고 켜진 VM에 반영한다. release.yml이 부른다.
# 이전 커밋으로 실행하면 롤백이다. 클라우드 로그인은 호출하는 쪽이 먼저 한다.
#
# 필수 환경 변수:
#   COMPONENT   server | agent
#   COMMIT      커밋 SHA 40자리
#   REPOSITORY  서버: <호스트>/<프로젝트>/<저장소>/<이미지>(Artifact Registry), 에이전트: <호스트>/<저장소>(ECR)
#   GH_TOKEN, GH_REPO, RUN_ID, SERVER_URL  GitHub Deployment 기록용
# 에이전트는 AWS_REGION도 필요하다.
set -euo pipefail
shopt -s inherit_errexit

: "${COMPONENT:?}" "${COMMIT:?}" "${REPOSITORY:?}" "${GH_REPO:?}" "${RUN_ID:?}"

if [[ ! $COMMIT =~ ^[0-9a-f]{40}$ ]]; then
  echo "::error::커밋 SHA 40자리를 넣는다."
  exit 1
fi
case $COMPONENT in
  server | agent) ;;
  *)
    echo "::error::component는 server 또는 agent다."
    exit 1
    ;;
esac
if [[ ! $REPOSITORY =~ ^[a-z0-9.-]+(/[a-z0-9._-]+)+$ ]]; then
  echo "::error::레지스트리 경로 형식이 다르다."
  exit 1
fi

AGENT_PARAMETER=/liftoff/agent/image-digest
SERVER_PARAMETER=liftoff-server-image
environment=production-$COMPONENT
deployment_id=
finished=false
# 실패 때 Deployment 설명에 남길, 지금까지 바뀐 것.
fail_note="저장소 값·태그 그대로."
work=$(mktemp -d)

log() { echo "== $*"; }

# --- GitHub Deployment ---------------------------------------------------------------------------

set_status() { # <state> <설명>
  jq -n --arg state "$1" --arg desc "$2" --arg url "$SERVER_URL/$GH_REPO/actions/runs/$RUN_ID" \
    --arg env "$environment" \
    '{state: $state, description: $desc[:140], log_url: $url, environment: $env, auto_inactive: true}' |
    gh api -X POST "repos/$GH_REPO/deployments/$deployment_id/statuses" --input - >/dev/null
}

# 어느 단계에서 실패하든 만들어 둔 Deployment에는 실패가 남는다.
on_exit() {
  status=$?
  trap - EXIT
  if [ -n "$deployment_id" ] && [ "$finished" != true ]; then
    set_status failure "출시 실패. $fail_note" || echo "::warning::Deployment 상태를 실패로 두지 못했다."
  fi
  rm -rf "$work"
  exit "$status"
}
trap on_exit EXIT

approvers=

create_deployment() {
  # approvals API는 실행의 모든 시도를 합쳐 주고 시도별 조회가 없다. 다시 실행(run_attempt > 1)이면 앞 시도의 승인을
  # 구분할 수 없으므로 거절하고 새로 실행하게 한다.
  if [ "${RUN_ATTEMPT:-1}" != 1 ]; then
    echo "::error::다시 실행한 시도는 앞 시도의 승인을 구분할 수 없어 출시하지 않는다. 새로 실행한다."
    return 1
  fi
  approvers=$(gh api "repos/$GH_REPO/actions/runs/$RUN_ID/approvals" --jq \
    '[.[] | select(.state == "approved" and any(.environments[]; .name == "production")) | .user.login] | unique | join(", ")')
  if [ -z "$approvers" ]; then
    echo "::error::production 승인 기록이 없다. 운영을 바꾸지 않고 실패한다."
    return 1
  fi
  deployment_id=$(jq -n --arg ref "$COMMIT" --arg env "$environment" --arg desc "승인: $approvers" \
    --arg digest "$digest" --arg component "$COMPONENT" \
    '{ref: $ref, environment: $env, description: $desc[:140], auto_merge: false, required_contexts: [], production_environment: true,
      payload: {component: $component, digest: $digest}}' |
    gh api -X POST "repos/$GH_REPO/deployments" --input - --jq .id)
  set_status in_progress "승인: $approvers"
}

# --- 레지스트리 ----------------------------------------------------------------------------------

# 태그가 가리키는 다이제스트를 stdout에 낸다. 태그가 없으면 빈 값, 다른 오류는 실패.
# 인증·네트워크 오류를 "없음"으로 보면 production 태그 기록이 어긋난다.
tag_digest() { # <태그>
  local out
  if [ "$COMPONENT" = server ]; then
    if out=$(gcloud artifacts docker images describe "$REPOSITORY:$1" --format='value(image_summary.digest)' 2>"$work/err"); then
      echo "$out"
    elif grep -qiE 'not.?found|NOT_FOUND' "$work/err"; then
      return 0
    else
      cat "$work/err" >&2
      return 1
    fi
  else
    if out=$(aws ecr describe-images --repository-name "${REPOSITORY#*/}" --image-ids "imageTag=$1" \
      --query 'imageDetails[0].imageDigest' --output text 2>"$work/err"); then
      echo "$out"
    elif grep -q ImageNotFoundException "$work/err"; then
      return 0
    else
      cat "$work/err" >&2
      return 1
    fi
  fi
}

set_tag() { # <태그> <다이제스트>
  if [ "$COMPONENT" = server ]; then
    gcloud artifacts docker tags add "$REPOSITORY@$2" "$REPOSITORY:$1" --quiet
  else
    local repo=${REPOSITORY#*/} manifest
    manifest=$(aws ecr batch-get-image --repository-name "$repo" --image-ids "imageDigest=$2" \
      --query 'images[0].imageManifest' --output text)
    # 같은 태그가 이미 같은 manifest를 가리키면(다시 출시) 성공이다.
    if ! aws ecr put-image --repository-name "$repo" --image-tag "$1" --image-manifest "$manifest" \
      --image-manifest-media-type "$(jq -er .mediaType <<<"$manifest")" >/dev/null 2>"$work/err"; then
      grep -q ImageAlreadyExistsException "$work/err" || { cat "$work/err" >&2; return 1; }
    fi
  fi
}

# 이 출시 전 마지막으로 성공한 Deployment의 다이제스트를 낸다. 없으면 빈 값.
# 새 다이제스트와 같은 기록은 건너뛴다(같은 버전을 다시 실행해도 previous가 같은 값이 되게).
# auto_inactive로 앞 성공 기록은 inactive가 되므로 success와 inactive를 성공으로 본다.
previous_from_record() {
  local id d state
  while IFS=$'\t' read -r id d; do
    [ -n "$d" ] && [ "$d" != "$digest" ] || continue
    state=$(gh api "repos/$GH_REPO/deployments/$id/statuses?per_page=1" --jq '.[0].state // ""')
    case $state in
      success | inactive)
        echo "$d"
        return 0
        ;;
    esac
  done < <(gh api "repos/$GH_REPO/deployments?environment=$environment&per_page=30" \
    --jq ".[] | select(.id != $deployment_id) | [.id, (.payload.digest // \"\")] | @tsv")
}

# --- 서버 ---------------------------------------------------------------------------------------

server_project=
server_vms=() # "<이름> <존>"

server_find_vms() {
  server_project=${REPOSITORY#*/}
  server_project=${server_project%%/*}
  # 조회가 실패하면(set -e) 여기서 실패한다. 성공한 빈 결과만 대상 0대다.
  local out
  out=$(gcloud compute instances list --project "$server_project" \
    --filter='labels.liftoff-role=server AND status=RUNNING' --format='value(name,zone.basename())')
  server_vms=()
  [ -z "$out" ] || mapfile -t server_vms <<<"$out"
}

server_ssh() { # <VM 줄> <원격 명령>
  local name zone
  read -r name zone <<<"$1"
  gcloud compute ssh "$name" --project "$server_project" --zone "$zone" --tunnel-through-iap \
    --quiet --strict-host-key-checking=no --command "$2"
}

server_pull() {
  local vm
  for vm in "${server_vms[@]}"; do
    log "받기: ${vm%% *}"
    server_ssh "$vm" "sudo /etc/liftoff/restart-server.sh --pull-only $digest"
  done
}

server_set_value() {
  # 버전 ID는 영문 소문자로 시작하고 중복되지 않아야 한다.
  gcloud parametermanager parameters versions create "r$(date -u +%Y%m%d%H%M%S)-${COMMIT:0:12}" \
    --parameter="$SERVER_PARAMETER" --location=global --project "$server_project" \
    --payload-data="$digest" >/dev/null
}

server_restart() {
  local vm
  for vm in "${server_vms[@]}"; do
    log "재시작: ${vm%% *}"
    server_ssh "$vm" "sudo /etc/liftoff/restart-server.sh $digest"
  done
}

# --- 에이전트 ------------------------------------------------------------------------------------

agent_ids=()

agent_find_vms() {
  local out
  out=$(aws ec2 describe-instances \
    --filters Name=tag:liftoff-role,Values=apps Name=instance-state-name,Values=running \
    --query 'Reservations[].Instances[].InstanceId' --output text)
  agent_ids=()
  [ -z "$out" ] || mapfile -t agent_ids < <(tr '\t' '\n' <<<"$out" | sed '/^$/d')
}

# 모든 대상 VM에서 같은 셸 스크립트를 실행하고 VM마다 결과를 확인한다. 하나라도 실패면 실패.
agent_run() { # <설명> <스크립트>
  local command_id id status failed=0 waited
  command_id=$(jq -n --arg s "$2" '{commands: [$s]}' >"$work/params.json" &&
    aws ssm send-command --document-name AWS-RunShellScript --comment "$1" \
      --instance-ids "${agent_ids[@]}" --parameters "file://$work/params.json" \
      --timeout-seconds 600 --query Command.CommandId --output text)
  for id in "${agent_ids[@]}"; do
    waited=0
    while :; do
      status=$(aws ssm get-command-invocation --command-id "$command_id" --instance-id "$id" \
        --query Status --output text 2>/dev/null || echo Pending)
      case $status in
        Success) break ;;
        Pending | InProgress | Delayed) ;;
        *)
          failed=1
          break
          ;;
      esac
      if [ $waited -ge 660 ]; then
        status=Timeout
        failed=1
        break
      fi
      sleep 5
      waited=$((waited + 5))
    done
    log "$1: $id $status"
    if [ "$status" != Success ]; then
      aws ssm get-command-invocation --command-id "$command_id" --instance-id "$id" \
        --query StandardErrorContent --output text >&2 || true
    fi
  done
  return $failed
}

agent_pull_script() {
  cat <<EOF
set -euo pipefail
shopt -s inherit_errexit
export HOME=/root
d=\$(mktemp -d)
trap 'rm -rf "\$d"' EXIT
aws ecr get-login-password --region $AWS_REGION | DOCKER_CONFIG=\$d docker login --username AWS --password-stdin ${REPOSITORY%%/*} >/dev/null
DOCKER_CONFIG=\$d docker pull --quiet $REPOSITORY@$digest >/dev/null
EOF
}

agent_restart_script() {
  cat <<EOF
set -euo pipefail
shopt -s inherit_errexit
systemctl restart liftoff-agent
for _ in \$(seq 60); do
  id=\$(docker inspect -f '{{if .State.Running}}{{.Image}}{{end}}' liftoff-agent 2>/dev/null || true)
  if [ -n "\$id" ] && docker image inspect -f '{{range .RepoDigests}}{{println .}}{{end}}' "\$id" | grep -qxF '$REPOSITORY@$digest'; then
    exit 0
  fi
  sleep 2
done
echo '실행 중인 에이전트의 다이제스트가 다르다.' >&2
exit 1
EOF
}

# --- 흐름 ---------------------------------------------------------------------------------------

# 1. 커밋 태그 이미지의 다이제스트. 없으면 아무것도 바꾸지 않고 실패한다.
digest=$(tag_digest "$COMMIT")
if [[ ! $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "::error::커밋 $COMMIT 태그 이미지가 레지스트리에 없다."
  exit 1
fi
log "다이제스트: $digest"
{
  echo "- 구성 요소: \`$COMPONENT\`"
  echo "- 커밋: \`$COMMIT\`"
  echo "- 다이제스트: \`$digest\`"
} >>"${GITHUB_STEP_SUMMARY:-/dev/null}"

# 2. Deployment를 만들고 진행 중으로 둔다.
create_deployment

# 직전 production 태그를 먼저 읽어 둔다. 이 값이 성공했을 때 previous가 된다.
old_production=$(tag_digest production)

# 3. 켜진 VM을 찾고 모두에서 이미지를 먼저 받는다. 하나라도 실패하면 아무것도 바꾸지 않는다.
# 대상이 0대여도 실패가 아니다. 저장소 값만 바꾸면 꺼진 VM은 켜질 때 새 버전으로 뜬다.
if [ "$COMPONENT" = server ]; then
  server_find_vms
  [ ${#server_vms[@]} -gt 0 ] && server_pull
else
  agent_find_vms
  [ ${#agent_ids[@]} -gt 0 ] && agent_run "받기" "$(agent_pull_script)"
fi
targets=$((${#server_vms[@]} + ${#agent_ids[@]}))
log "대상 VM $targets대"

# 4. 저장소 값을 바꾼다.
log "저장소 값 변경"
fail_note="저장소 값은 새 다이제스트로 바뀜. 태그 그대로. 이전 커밋으로 다시 실행하면 되돌린다."
if [ "$COMPONENT" = server ]; then
  server_set_value
else
  aws ssm put-parameter --name "$AGENT_PARAMETER" --type String --overwrite --value "$digest" >/dev/null
fi

# 5. 재시작과 확인.
if [ "$targets" -eq 0 ]; then
  log "대상 VM이 0대라 재시작하지 않는다. 켜지는 VM은 새 값으로 뜬다."
elif [ "$COMPONENT" = server ]; then
  server_restart
else
  agent_run "재시작" "$(agent_restart_script)"
fi

# 6. 성공했을 때만 태그를 옮긴다. 값은 현재 태그가 아니라 기록에서 정해, 중간에 실패해도 다시 실행하면 같은 결과가 된다.
# previous = 이 출시 전 마지막 성공 Deployment의 다이제스트(기록이 없으면 지금 production 태그), production = 새 다이제스트.
# 일부만 옮겨지면 Deployment 설명에 그 사실을 남긴다.
previous=$(previous_from_record)
if [ -z "$previous" ] && [ "$old_production" != "$digest" ]; then
  previous=$old_production
fi
log "previous: ${previous:-없음}"
if [ -n "$previous" ]; then
  set_tag previous "$previous"
  fail_note="previous 태그만 옮겨지고 production 태그는 그대로. 저장소 값은 새 다이제스트. 같은 커밋으로 다시 실행하면 맞춰진다."
fi
set_tag production "$digest"
# 여기부터는 실제 결과가 성공이므로 상태 기록이 실패해도 failure로 덮지 않는다.
finished=true
for attempt in 1 2 3; do
  if set_status success "승인: $approvers"; then
    log "출시 완료"
    exit 0
  fi
  sleep $((attempt * 2))
done
echo "::error::출시는 성공했지만 Deployment를 성공으로 기록하지 못했다. 이미지·태그는 새 커밋 기준이다."
exit 1
