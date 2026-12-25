#!/usr/bin/env bash
# release.sh가 에이전트를 출시할 때 source로 읽는다. 레지스트리는 ECR, 버전 값은 SSM Parameter Store, VM은 AWS다.
# shellcheck disable=SC2154 # digest, mode, work는 release.sh가 정한다.

: "${AWS_REGION:?}"
AGENT_PARAMETER=/liftoff/agent/image-digest

# 태그가 가리키는 다이제스트를 stdout에 낸다. 태그가 없으면 빈 값, 다른 오류는 실패.
# 인증·네트워크 오류를 "없음"으로 보면 production 태그 기록이 어긋난다.
tag_digest() { # <태그>
  local out
  if out=$(aws ecr describe-images --repository-name "${REPOSITORY#*/}" --image-ids "imageTag=$1" \
    --query 'imageDetails[0].imageDigest' --output text 2>"$work/err"); then
    echo "$out"
  elif grep -q ImageNotFoundException "$work/err"; then
    return 0
  else
    cat "$work/err" >&2
    return 1
  fi
}

set_tag() { # <태그> <다이제스트>
  local repo=${REPOSITORY#*/} manifest media
  manifest=$(aws ecr batch-get-image --repository-name "$repo" --image-ids "imageDigest=$2" \
    --query 'images[0].imageManifest' --output text)
  media=$(jq -er .mediaType <<<"$manifest")
  # 같은 태그가 이미 같은 manifest를 가리키면(다시 출시) 성공이다.
  if ! aws ecr put-image --repository-name "$repo" --image-tag "$1" --image-manifest "$manifest" \
    --image-manifest-media-type "$media" >/dev/null 2>"$work/err"; then
    grep -q ImageAlreadyExistsException "$work/err" || { cat "$work/err" >&2; return 1; }
  fi
}

vms=() # 인스턴스 ID

find_vms() {
  local out
  out=$(aws ec2 describe-instances \
    --filters Name=tag:liftoff-role,Values=apps Name=instance-state-name,Values=running \
    --query 'Reservations[].Instances[].InstanceId' --output text)
  vms=()
  [ -z "$out" ] || mapfile -t vms < <(tr '\t' '\n' <<<"$out" | sed '/^$/d')
}

# VM들에서 같은 셸 스크립트를 함께 실행하고 VM마다 결과를 확인한다. 하나라도 실패면 실패.
agent_run() { # <설명> <스크립트> <VM>...
  local comment=$1 script=$2 command_id id status failed=0 waited
  shift 2
  # restart_vms가 if 안에서 불러 set -e가 꺼져 있다. 보내지 못한 것은 직접 실패로 돌려준다.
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
# Docker 재시작 정책이라면 같은 컨테이너로 다시 띄우므로 ID와 재시작 횟수를 함께 본다. 출시할 때는 그 뒤 1분 안에 에이전트가 서버의
# 응답을 받았다는 로그("connected to server", internal/agent)를 남기는지도 본다. 되돌릴 때는 이 로그가 없는 버전일 수 있어 보지 않는다.
agent_restart_script() {
  local connected='exit 0'
  if [ "$mode" = release ]; then
    # shellcheck disable=SC2016 # VM의 셸이 푼다.
    connected='for _ in $(seq 30); do
      logs=$(docker logs liftoff-agent 2>&1 || true)
      if [[ $logs == *"connected to server"* ]] && [ "$(running)" = "$started" ]; then exit 0; fi
      sleep 2
    done
    echo "새 에이전트가 서버의 응답을 받지 못했다." >&2
    exit 1'
  fi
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
    $connected
  fi
  sleep 2
done
echo '새 다이제스트의 에이전트가 뜨지 않았다.' >&2
exit 1
EOF
}

# 한 대씩 바꾸고, 한 대가 실패하면 나머지는 그대로 둔다.
restart_vms() {
  local id
  for id in "${vms[@]}"; do
    if ! agent_run "재시작" "$(agent_restart_script)" "$id"; then
      echo "::error::${id}의 에이전트가 새 버전으로 떠 있지 못해 나머지 VM은 재시작하지 않는다."
      return 1
    fi
  done
}

pull_image() { # <VM>...
  agent_run "받기" "$(agent_pull_script)" "$@"
}

set_value() {
  aws ssm put-parameter --name "$AGENT_PARAMETER" --type String --overwrite --value "$digest" >/dev/null
}

# 앱 VM은 서로 대신하지 않으므로 값을 바꾸기 전에 더 볼 것이 없다.
check_spare() { :; }
