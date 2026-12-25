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
SERVER_BACKEND=liftoff-server # 로드 밸런서의 백엔드 서비스. liftoff-infra와 같은 이름을 쓴다.
environment=production-$COMPONENT
deployment_id=
finished=false
# 실패 때 Deployment 설명에 남길, 지금까지 바뀐 것.
fail_note="저장소 값·태그 그대로."
work=$(mktemp -d)

log() { echo "== $*"; }

# 일시 오류를 세 번까지 다시 시도하고, 모두 실패하면 마지막 종료 코드를 돌려준다.
retry() {
  local n status
  for n in 1 2 3; do
    "$@" && return 0 || status=$?
    [ "$n" -eq 3 ] || sleep $((n * 3))
  done
  return "$status"
}

# <새 목록(줄 단위)> <기존 목록(줄 단위)>에 없는 줄만 낸다.
added_lines() {
  comm -13 <(sort <<<"$2" | sed '/^$/d') <(sort <<<"$1" | sed '/^$/d')
}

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
    server_set_tag "$1" "$2"
  else
    local repo=${REPOSITORY#*/} manifest media
    manifest=$(aws ecr batch-get-image --repository-name "$repo" --image-ids "imageDigest=$2" \
      --query 'images[0].imageManifest' --output text)
    media=$(jq -er .mediaType <<<"$manifest")
    # 같은 태그가 이미 같은 manifest를 가리키면(다시 출시) 성공이다.
    if ! aws ecr put-image --repository-name "$repo" --image-tag "$1" --image-manifest "$manifest" \
      --image-manifest-media-type "$media" >/dev/null 2>"$work/err"; then
      grep -q ImageAlreadyExistsException "$work/err" || { cat "$work/err" >&2; return 1; }
    fi
  fi
}

# gcloud의 tags add는 이미 있는 태그를 지우고 다시 만들어 tags.delete 권한이 필요하다. 출시 계정은 writer(tags.update)이므로
# 없는 태그는 tags add로 만들고, 있는 태그는 API로 가리키는 버전만 바꾼다.
# https://cloud.google.com/artifact-registry/docs/reference/rest/v1/projects.locations.repositories.packages.tags/patch
server_set_tag() { # <태그> <다이제스트>
  local current host path project repo package name
  # retry가 && 안에서 부르므로 set -e가 꺼져 있다. 조회 실패는 직접 돌려줘 retry가 조회부터 다시 하게 한다.
  current=$(tag_digest "$1") || return 1
  if [ -z "$current" ]; then
    gcloud artifacts docker tags add "$REPOSITORY@$2" "$REPOSITORY:$1" --quiet
    return
  fi
  [ "$current" != "$2" ] || return 0
  host=${REPOSITORY%%/*}
  path=${REPOSITORY#*/}
  project=${path%%/*}
  path=${path#*/}
  repo=${path%%/*}
  package=${path#*/}
  name="projects/$project/locations/${host%-docker.pkg.dev}/repositories/$repo/packages/${package//\//%2F}"
  jq -n --arg name "$name/tags/$1" --arg version "$name/versions/$2" '{name: $name, version: $version}' >"$work/tag.json"
  printf 'Authorization: Bearer %s\n' "$(gcloud auth print-access-token)" |
    curl -fsS --max-time 30 -H @- -H 'Content-Type: application/json' -X PATCH \
      "https://artifactregistry.googleapis.com/v1/$name/tags/$1?updateMask=version" --data @"$work/tag.json" >/dev/null
}

# --- 서버 ---------------------------------------------------------------------------------------

server_project=
server_vms=() # "<이름> <존> <그룹>". 그룹은 로드 밸런서에 연결된 "<존>/<그룹 이름>"이고, 로드 밸런서에 들지 않은 VM은 "-"다.
server_groups= # 로드 밸런서에 연결된 그룹("<존>/<그룹 이름>")의 JSON 배열. 로드 밸런서가 없으면 빈 값이다.

# gcloud는 일부 그룹만 읽고 실패해도 읽은 만큼 출력한다. 다시 시도한 결과와 섞이지 않게 모두 읽었을 때만 낸다.
server_lb_health() {
  local out
  out=$(gcloud compute backend-services get-health "$SERVER_BACKEND" --project "$server_project" --global --format=json) || return 1
  printf '%s\n' "$out"
}

server_find_vms() {
  server_project=${REPOSITORY#*/}
  server_project=${server_project%%/*}
  # 조회가 실패하면(set -e) 여기서 실패한다. 성공한 빈 결과만 대상 0대이거나 로드 밸런서가 없는 것이다.
  local out backend health
  backend=$(gcloud compute backend-services list --project "$server_project" --global \
    --filter="name=$SERVER_BACKEND" --format='value(name)')
  server_groups=
  if [ -n "$backend" ]; then
    health=$(retry server_lb_health)
    server_groups=$(jq -ce '[.[].backend | split("/") | .[-3] + "/" + .[-1]]' <<<"$health")
  fi
  # 그룹이 만든 VM에는 GCP가 created-by(projects/<번호>/zones/<존>/instanceGroupManagers/<그룹 이름>)를 붙인다.
  out=$(gcloud compute instances list --project "$server_project" \
    --filter='labels.liftoff-role=server AND status=RUNNING' --format='json(name,zone,metadata.items)')
  out=$(jq -r --argjson groups "${server_groups:-[]}" '.[]
    | ([.metadata.items[]? | select(.key == "created-by") | .value | split("/") | .[-3] + "/" + .[-1]] | first // "-") as $group
    | "\(.name) \(.zone | split("/") | last) \(if any($groups[]; . == $group) then $group else "-" end)"' <<<"$out")
  server_vms=()
  [ -z "$out" ] || mapfile -t server_vms <<<"$out"
}

server_ssh() { # <VM 줄> <원격 명령>
  local name zone
  read -r name zone _ <<<"$1"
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

# 로드 밸런서가 이 VM을 정상으로 보는지 본다. 비정상이거나 목록에 없으면 1, 상태를 읽지 못하면 2다.
server_lb_healthy() { # <VM 줄>
  local name zone health
  read -r name zone _ <<<"$1"
  health=$(server_lb_health) || return 2
  jq -e --arg vm "/zones/$zone/instances/$name" \
    '[.[].status.healthStatus[]? | select(.instance | endswith($vm)) | .healthState] | length > 0 and all(. == "HEALTHY")' <<<"$health" >/dev/null || return 1
}

# 서버 컨테이너가 떠 있고 healthz가 200인지 VM 안에서 보고, 로드 밸런서에 든 VM이면 로드 밸런서의 상태도 본다. 컨테이너는 Docker 네트워크
# 주소로 부른다. 확인하지 못해도 비정상이므로, SSH가 잠깐 끊긴 것을 비정상으로 보지 않게 retry로 부른다. 로드 밸런서의 상태를 읽지 못하면 2다.
server_healthy() { # <VM 줄>
  # shellcheck disable=SC2016 # VM의 셸이 푼다.
  server_ssh "$1" 'ip=$(sudo docker container inspect --format "{{if .State.Running}}{{with index .NetworkSettings.Networks \"liftoff\"}}{{.IPAddress}}{{end}}{{end}}" liftoff-server) &&
    [ -n "$ip" ] && curl -fsS -o /dev/null --max-time 5 --retry 2 --retry-connrefused "http://$ip:8080/healthz"' </dev/null || return 1
  [[ $1 == *" -" ]] || server_lb_healthy "$1"
}

# 재시작한 서버를 로드 밸런서가 다시 정상으로 볼 때까지 2분 기다린다.
server_wait_lb() { # <VM 줄>
  local n status
  for ((n = 0; n < 24; n++)); do
    server_lb_healthy "$1" && return 0 || status=$?
    sleep 5
  done
  if [ "$status" -eq 2 ]; then
    echo "::error::${1%% *}을 재시작한 뒤 로드 밸런서의 상태를 읽지 못했다."
  else
    echo "::error::${1%% *}이 로드 밸런서에서 정상이 되지 않았다."
  fi
  return 1
}

# 비정상인 서버부터 한 대씩 바꾼다. 있어야 할 서버가 두 대 이상이면 정상인 서버는 다른 정상 서버가 있을 때만 바꾼다.
server_replace() { # <있어야 할 서버 수> <VM 줄>...
  local count=$1 vm other healthy=() unhealthy=() spare status
  shift
  local vms=("$@")
  if [ "$count" -gt 1 ]; then
    for vm in "${vms[@]}"; do
      if retry server_healthy "$vm"; then healthy+=("$vm"); else unhealthy+=("$vm"); fi
    done
    log "정상 ${#healthy[@]}대, 비정상 ${#unhealthy[@]}대"
    vms=("${unhealthy[@]}" "${healthy[@]}")
  fi
  for vm in "${vms[@]}"; do
    status=1
    if [ "$count" -gt 1 ]; then
      status=0
      retry server_healthy "$vm" || status=$?
    fi
    if [ "$status" -eq 2 ]; then
      echo "::error::로드 밸런서의 상태를 읽지 못해 ${vm%% *}을 재시작하지 않는다."
      return 1
    fi
    if [ "$status" -eq 0 ]; then
      spare=
      for other in "${vms[@]}"; do
        if [ "$other" != "$vm" ] && retry server_healthy "$other"; then
          spare=$other
          break
        fi
      done
      if [ -z "$spare" ]; then
        echo "::error::${vm%% *} 말고 정상인 서버가 없어 재시작하지 않는다."
        return 1
      fi
    fi
    log "재시작: ${vm%% *}"
    server_ssh "$vm" "sudo /etc/liftoff/restart-server.sh $digest"
    [[ $vm == *" -" ]] || server_wait_lb "$vm"
  done
}

# 로드 밸런서에 든 서버부터 바꾼다. 한쪽 VM이 꺼졌거나 만들어지는 중이어도 남은 서버를 한 대뿐인 것으로 보지 않게, 있어야 할 서버 수는
# 연결된 그룹 수로 센다. 로드 밸런서에 들지 않은 VM은 서로 대신할 수 없으므로 한 대뿐인 서버처럼 바꾼다.
server_restart() {
  if [ -z "$server_groups" ]; then
    server_replace "${#server_vms[@]}" "${server_vms[@]}"
    return
  fi
  local vm balanced=() others=()
  for vm in "${server_vms[@]}"; do
    if [[ $vm == *" -" ]]; then others+=("$vm"); else balanced+=("$vm"); fi
  done
  server_replace "$(jq length <<<"$server_groups")" "${balanced[@]}"
  for vm in "${others[@]}"; do server_replace 1 "$vm"; done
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

# VM들에서 같은 셸 스크립트를 함께 실행하고 VM마다 결과를 확인한다. 하나라도 실패면 실패.
agent_run() { # <설명> <스크립트> <VM>...
  local comment=$1 script=$2 command_id id status failed=0 waited
  shift 2
  # agent_restart가 if 안에서 불러 set -e가 꺼져 있다. 보내지 못한 것은 직접 실패로 돌려준다.
  command_id=$(jq -n --arg s "$script" '{commands: [$s]}' >"$work/params.json" &&
    aws ssm send-command --document-name AWS-RunShellScript --comment "$comment" \
      --instance-ids "$@" --parameters "file://$work/params.json" \
      --timeout-seconds 600 --query Command.CommandId --output text) || return 1
  for id in "$@"; do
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
    log "$comment: $id $status"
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

# 새 이미지의 컨테이너가 뜨기를 2분까지 기다리고, 그 컨테이너가 15초 동안 그대로 떠 있는지 본다. 죽은 에이전트는 systemd가 새 컨테이너로,
# Docker 재시작 정책이라면 같은 컨테이너로 다시 띄우므로 ID와 재시작 횟수를 함께 본다.
agent_restart_script() {
  cat <<EOF
set -euo pipefail
shopt -s inherit_errexit
running() { docker inspect -f '{{if .State.Running}}{{.Id}} {{.RestartCount}} {{.Image}}{{end}}' liftoff-agent 2>/dev/null || true; }
systemctl restart liftoff-agent
for _ in \$(seq 60); do
  started=\$(running)
  if [ -n "\$started" ] && docker image inspect -f '{{range .RepoDigests}}{{println .}}{{end}}' "\${started##* }" | grep -qxF '$REPOSITORY@$digest'; then
    for _ in \$(seq 15); do
      sleep 1
      if [ "\$(running)" != "\$started" ]; then
        echo '새 에이전트가 뜬 뒤 15초 안에 죽거나 다시 시작했다.' >&2
        exit 1
      fi
    done
    exit 0
  fi
  sleep 2
done
echo '새 다이제스트의 에이전트가 뜨지 않았다.' >&2
exit 1
EOF
}

# 한 대씩 바꾸고, 한 대가 실패하면 나머지는 그대로 둔다.
agent_restart() {
  local id
  for id in "${agent_ids[@]}"; do
    if ! agent_run "재시작" "$(agent_restart_script)" "$id"; then
      echo "::error::${id}의 에이전트가 새 버전으로 떠 있지 못해 나머지 VM은 재시작하지 않는다."
      return 1
    fi
  done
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

# 2. Deployment를 만들고 진행 중으로 둔다. 이 뒤의 모든 실패는 Deployment에 실패로 남는다.
create_deployment

# 옮기기 전 태그 값을 상태 설명·로그·요약에 남긴다. 일부만 옮겨진 채 실패해도 운영팀이 원래 값으로 되돌릴 수 있다.
old_production=$(tag_digest production)
old_previous=$(tag_digest previous)
log "태그 지금 값: production=${old_production:-없음} previous=${old_previous:-없음}"
echo "- 옮기기 전 태그: production \`${old_production:-없음}\`, previous \`${old_previous:-없음}\`" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"
set_status in_progress "태그 전 production=${old_production:7:12} previous=${old_previous:7:12} | 승인: $approvers"

# 3. 켜진 VM을 찾고 모두에서 이미지를 먼저 받는다. 하나라도 실패하면 아무것도 바꾸지 않는다.
# 대상이 0대여도 실패가 아니다. 저장소 값만 바꾸면 꺼진 VM은 켜질 때 새 버전으로 뜬다.
if [ "$COMPONENT" = server ]; then
  server_find_vms
  if [ ${#server_vms[@]} -gt 0 ]; then server_pull; fi
else
  agent_find_vms
  if [ ${#agent_ids[@]} -gt 0 ]; then agent_run "받기" "$(agent_pull_script)" "${agent_ids[@]}"; fi
fi
log "대상 VM $((${#server_vms[@]} + ${#agent_ids[@]}))대"

# 4. 이 이미지에 바뀌지 않는 release 태그를 더한다. production·previous는 위치 표시라 옮겨지므로, 지난 출시는
# 이 태그로 보존한다(레지스트리 정리 규칙이 release- 태그 이미지를 모두 남긴다). 실패하면 운영을 바꾸기 전에 실패한다.
release_tag=release-$(date -u +%Y%m%dT%H%M%SZ)
log "보존 태그: $release_tag"
retry set_tag "$release_tag" "$digest"
echo "- 보존 태그: \`$release_tag\`" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"

# 5. 저장소 값을 바꾼다.
log "저장소 값 변경"
fail_note="저장소 값은 새 다이제스트로 바뀜. 태그 그대로. 이전 커밋으로 다시 실행하면 되돌린다."
if [ "$COMPONENT" = server ]; then
  server_set_value
else
  aws ssm put-parameter --name "$AGENT_PARAMETER" --type String --overwrite --value "$digest" >/dev/null
fi

# 6. 값을 바꾼 뒤 한 번 더 조회해, 처음 조회 뒤 새로 켜진 VM도 받기·재시작·확인 대상에 넣는다.
if [ "$COMPONENT" = server ]; then
  before=$(printf '%s\n' "${server_vms[@]}")
  server_find_vms
  mapfile -t added < <(added_lines "$(printf '%s\n' "${server_vms[@]}")" "$before")
  if [ ${#added[@]} -gt 0 ]; then
    all=("${server_vms[@]}")
    server_vms=("${added[@]}")
    server_pull
    server_vms=("${all[@]}")
  fi
  if [ ${#server_vms[@]} -gt 0 ]; then server_restart; fi
else
  before=$(printf '%s\n' "${agent_ids[@]}")
  agent_find_vms
  mapfile -t added < <(added_lines "$(printf '%s\n' "${agent_ids[@]}")" "$before")
  if [ ${#added[@]} -gt 0 ]; then agent_run "받기(새 VM)" "$(agent_pull_script)" "${added[@]}"; fi
  agent_restart
fi

# 7. 성공했을 때만 태그를 옮긴다. previous = 지금 production이 가리키는 이미지(새 다이제스트와 다를 때만), production = 새 다이제스트.
# 일부만 옮겨지면 Deployment 설명에 그 사실과 원래 값을 남긴다.
if [ -n "$old_production" ] && [ "$old_production" != "$digest" ]; then
  retry set_tag previous "$old_production"
  fail_note="previous 태그만 옮겨짐(원래 ${old_previous:0:19}). production은 그대로. 같은 커밋으로 다시 실행하면 맞춰진다."
fi
retry set_tag production "$digest"

# 8. 성공을 기록한다. 기록만 실패하면 실행을 실패로 끝내고 반영은 끝났음을 남긴다.
fail_note="반영 완료·기록 미확정. VM·저장소 값·태그는 새 다이제스트. 같은 커밋으로 새로 승인받아 실행하면 기록이 맞춰진다."
if retry set_status success "승인: $approvers"; then
  finished=true
  log "출시 완료"
  exit 0
fi
echo "::error::$fail_note"
exit 1
