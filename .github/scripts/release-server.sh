#!/usr/bin/env bash
# release.sh가 서버를 출시할 때 source로 읽는다. 레지스트리는 Artifact Registry, 버전 값은 Parameter Manager, VM은 GCP다.
# shellcheck disable=SC2154 # digest, mode, work는 release.sh가 정한다.

SERVER_PARAMETER=liftoff-server-image
SERVER_BACKEND=liftoff-server # 로드 밸런서의 백엔드 서비스. liftoff-infra와 같은 이름을 쓴다.

# 태그가 가리키는 다이제스트를 stdout에 낸다. 태그가 없으면 빈 값, 다른 오류는 실패.
# 인증·네트워크 오류를 "없음"으로 보면 production 태그 기록이 어긋난다.
tag_digest() { # <태그>
  local out
  if out=$(gcloud artifacts docker images describe "$REPOSITORY:$1" --format='value(image_summary.digest)' 2>"$work/err"); then
    echo "$out"
  elif grep -qiE 'not.?found|NOT_FOUND' "$work/err"; then
    return 0
  else
    cat "$work/err" >&2
    return 1
  fi
}

# gcloud의 tags add는 이미 있는 태그를 지우고 다시 만들어 tags.delete 권한이 필요하다. 출시 계정은 writer(tags.update)이므로
# 없는 태그는 tags add로 만들고, 있는 태그는 API로 가리키는 버전만 바꾼다.
# https://cloud.google.com/artifact-registry/docs/reference/rest/v1/projects.locations.repositories.packages.tags/patch
set_tag() { # <태그> <다이제스트>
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

server_project=
vms=() # "<이름> <존> <그룹>". 그룹은 로드 밸런서에 연결된 "<존>/<그룹 이름>"이고, 로드 밸런서에 들지 않은 VM은 "-"다.
server_groups= # 로드 밸런서에 연결된 그룹("<존>/<그룹 이름>")의 JSON 배열. 로드 밸런서가 없으면 빈 값이다.

# gcloud는 일부 그룹만 읽고 실패해도 읽은 만큼 출력한다. 다시 시도한 결과와 섞이지 않게 모두 읽었을 때만 낸다.
server_lb_health() {
  local out
  out=$(gcloud compute backend-services get-health "$SERVER_BACKEND" --project "$server_project" --global --format=json) || return 1
  printf '%s\n' "$out"
}

find_vms() {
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
  vms=()
  [ -z "$out" ] || mapfile -t vms <<<"$out"
}

# 러너마다 새 키가 서비스 계정의 OS Login 프로필에 등록된다. 만료가 없으면 쌓여서 한도에 닿으면 접속하지 못한다.
server_ssh() { # <VM 줄> <원격 명령>
  local name zone
  read -r name zone _ <<<"$1"
  gcloud compute ssh "$name" --project "$server_project" --zone "$zone" --tunnel-through-iap \
    --ssh-key-expire-after=1h --quiet --strict-host-key-checking=no --command "$2"
}

pull_image() { # <VM 줄>...
  local vm
  for vm in "$@"; do
    log "받기: ${vm%% *}"
    server_ssh "$vm" "sudo /etc/liftoff/restart-server.sh --pull-only $digest"
  done
}

set_value() {
  # 버전 ID는 영문 소문자로 시작하고 중복되지 않아야 한다.
  gcloud parametermanager parameters versions create "r$(date -u +%Y%m%d%H%M%S)-${COMMIT:0:12}-$mode" \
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

# 켜진 서버가 한 대뿐인데 정상이고, 있어야 할 서버는 더 많으면 재시작할 수 없다. 값을 바꾸기 전에 실패한다.
check_spare() {
  local vm status=0 balanced=()
  [ -n "$server_groups" ] && [ "$(jq length <<<"$server_groups")" -gt 1 ] || return 0
  for vm in "${vms[@]}"; do [[ $vm == *" -" ]] || balanced+=("$vm"); done
  [ ${#balanced[@]} -eq 1 ] || return 0
  retry server_healthy "${balanced[0]}" || status=$?
  case $status in
    0) echo "::error::${balanced[0]%% *} 말고 켜진 서버가 없어 출시하지 않는다." ;;
    2) echo "::error::로드 밸런서의 상태를 읽지 못해 출시하지 않는다." ;;
    *) return 0 ;;
  esac
  return 1
}

# 로드 밸런서에 든 서버부터 바꾼다. 한쪽 VM이 꺼졌거나 만들어지는 중이어도 남은 서버를 한 대뿐인 것으로 보지 않게, 있어야 할 서버 수는
# 연결된 그룹 수로 센다. 로드 밸런서에 들지 않은 VM은 서로 대신할 수 없으므로 한 대뿐인 서버처럼 바꾼다.
restart_vms() {
  if [ -z "$server_groups" ]; then
    server_replace "${#vms[@]}" "${vms[@]}"
    return
  fi
  local vm balanced=() others=()
  for vm in "${vms[@]}"; do
    if [[ $vm == *" -" ]]; then others+=("$vm"); else balanced+=("$vm"); fi
  done
  server_replace "$(jq length <<<"$server_groups")" "${balanced[@]}"
  for vm in "${others[@]}"; do server_replace 1 "$vm"; done
}
