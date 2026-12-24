#!/usr/bin/env bash
# release.sh가 부르는 클라우드 명령을 흉내 낸다. 부른 이름으로 어느 명령인지 정하고, 상태는 $FAKE_STATE의 파일에 둔다.
#   vms                 켜진 VM(줄마다 "<이름> <존>")
#   vm/<이름>/version   VM이 돌리는 다이제스트
#   vm/<이름>/health    ok면 healthz가 200이다
#   vm/<이름>/broken    있으면 어떤 버전으로 재시작해도 정상이 되지 않는다
#   vm/<이름>/flaps     있으면 재시작은 성공하지만 그 뒤 다시 비정상이 된다
#   vm/<이름>/group     VM을 만든 그룹("<존>/<그룹 이름>"). 없으면 그룹 밖의 VM이다
#   vm/<이름>/lb-slow   재시작한 뒤 로드 밸런서가 이 횟수만큼 비정상으로 답한 다음 정상으로 본다
#   vm/<이름>/lb-out    있으면 재시작할 때까지 로드 밸런서가 비정상으로 본다
#   lb                  로드 밸런서에 연결된 그룹(줄마다 하나). 없으면 로드 밸런서가 없다
#   lb-unreadable       있으면 로드 밸런서의 상태를 읽을 수 없다
#   lb-lost-from        이 번째 조회부터 로드 밸런서의 상태를 읽을 수 없다
#   lb-partial-at       이 번째 조회는 첫 그룹만 출력하고 실패한다
#   lb-lost-after       이 VM을 재시작한 뒤부터 로드 밸런서의 상태를 읽을 수 없다
#   bad-digest          이 다이제스트로 재시작하면 정상이 되지 않는다
#   tag/<태그>, value   레지스트리의 태그와 저장소 값
#   log                 한 일의 순서
set -euo pipefail
state=$FAKE_STATE
log() { echo "$*" >>"$state/log"; }

restart() { # <VM> <다이제스트>
  log "restart $1"
  if [ "$(cat "$state/lb-lost-after" 2>/dev/null)" = "$1" ]; then touch "$state/lb-unreadable"; fi
  rm -f "$state/vm/$1/lb-out"
  if [ -e "$state/vm/$1/lb-slow" ]; then cp "$state/vm/$1/lb-slow" "$state/vm/$1/lb-left"; fi
  echo "$2" >"$state/vm/$1/version"
  if [ -e "$state/vm/$1/broken" ] || [ "$2" = "$(cat "$state/bad-digest" 2>/dev/null)" ]; then
    echo bad >"$state/vm/$1/health"
    return 1
  fi
  echo ok >"$state/vm/$1/health"
  [ ! -e "$state/vm/$1/flaps" ] || echo bad >"$state/vm/$1/health"
}

list_vms() {
  local name zone group
  while read -r name zone; do
    group=$(cat "$state/vm/$name/group" 2>/dev/null || true)
    jq -n --arg name "$name" --arg zone "$zone" --arg group "$group" '
      {name: $name, zone: "https://compute.example/projects/p/zones/\($zone)", metadata: {items: (
        [{key: "user-data", value: "#cloud-config"}] +
        if $group == "" then [] else [{key: "created-by", value: ($group | split("/") | "projects/1/zones/\(.[0])/instanceGroupManagers/\(.[1])")}] end)}}'
  done <"$state/vms" | jq -s .
}

lb_state() { # <VM>
  local left
  left=$(cat "$state/vm/$1/lb-left" 2>/dev/null || echo 0)
  if [ "$left" -gt 0 ]; then
    echo $((left - 1)) >"$state/vm/$1/lb-left"
    echo UNHEALTHY
  elif [ "$(cat "$state/vm/$1/health")" = ok ] && [ ! -e "$state/vm/$1/lb-out" ]; then
    echo HEALTHY
  else
    echo UNHEALTHY
  fi
}

# 켜진 VM이 없는 그룹에는 healthStatus가 없다.
lb_health() {
  local group name zone status calls groups
  calls=$(($(cat "$state/lb-calls" 2>/dev/null || echo 0) + 1))
  echo "$calls" >"$state/lb-calls"
  if [ -e "$state/lb-unreadable" ] || [ "$calls" -ge "$(cat "$state/lb-lost-from" 2>/dev/null || echo 1000000)" ]; then
    echo "permission denied" >&2
    return 1
  fi
  groups=$(cat "$state/lb")
  if [ "$calls" = "$(cat "$state/lb-partial-at" 2>/dev/null)" ]; then groups=${groups%%$'\n'*}; fi
  while read -r group; do
    while read -r name zone; do
      [ "$(cat "$state/vm/$name/group" 2>/dev/null)" = "$group" ] || continue
      status=$(lb_state "$name")
      log "lb $name $status"
      jq -n --arg name "$name" --arg zone "$zone" --arg status "$status" \
        '{instance: "https://compute.example/projects/p/zones/\($zone)/instances/\($name)", healthState: $status}'
    done <"$state/vms" | jq -s --arg group "$group" '{backend: ($group | split("/") | "https://compute.example/projects/p/zones/\(.[0])/instanceGroups/\(.[1])"),
      status: (if length == 0 then {} else {healthStatus: .} end)}'
  done <<<"$groups" | jq -s .
  [ "$calls" != "$(cat "$state/lb-partial-at" 2>/dev/null)" ]
}

fake_gcloud() {
  case "$*" in
    "compute instances list "*) list_vms ;;
    "compute backend-services list "*) [ ! -e "$state/lb" ] || echo liftoff-server ;;
    "compute backend-services get-health liftoff-server "*) lb_health ;;
    "compute ssh "*)
      local vm=$3 command=${!#}
      case $command in
        "sudo /etc/liftoff/restart-server.sh --pull-only sha256:"*) log "pull $vm" ;;
        "sudo /etc/liftoff/restart-server.sh sha256:"*) restart "$vm" "${command##* }" ;;
        *) FAKE_VM=$vm bash -c "$command" ;; # 정상 확인은 VM 안에서처럼 아래의 가짜 sudo·docker·curl로 돌린다
      esac
      ;;
    "artifacts docker images describe "*)
      if ! cat "$state/tag/${5##*:}" 2>/dev/null; then
        echo NOT_FOUND >&2
        return 1
      fi
      ;;
    "artifacts docker tags add "*) echo "${5##*@}" >"$state/tag/${6##*:}" ;;
    "auth print-access-token"*) echo token ;;
    "parametermanager parameters versions create "*)
      local arg
      for arg in "$@"; do
        case $arg in --payload-data=*) echo "${arg#*=}" >"$state/value" ;; esac
      done
      log value
      ;;
    *) echo "unexpected gcloud $*" >&2 && return 1 ;;
  esac
}

fake_gh() {
  case "$*" in
    *"/approvals "*) echo approver ;;
    *"/statuses "*) jq -r '"status " + .state' >>"$state/log" ;;
    *"/deployments "*) cat >/dev/null && echo 1 ;;
    *) echo "unexpected gh $*" >&2 && return 1 ;;
  esac
}

fake_curl() {
  local url
  for url in "$@"; do
    case $url in
      "http://10.0.0.1:8080/healthz")
        log "check $FAKE_VM"
        [ "$(cat "$state/vm/$FAKE_VM/health")" = ok ]
        return
        ;;
      "https://artifactregistry.googleapis.com/v1/"*)
        url=${url%%\?*}
        cat >/dev/null # 인증 헤더
        jq -r '.version | split("/") | last' "$(printf '%s\n' "$@" | sed -n 's/^@\(.*tag\.json\)$/\1/p')" >"$state/tag/${url##*/}"
        log "tag ${url##*/}"
        return
        ;;
    esac
  done
  echo "unexpected curl $*" >&2 && return 1
}

fake_sudo() { "$@"; }

fake_docker() {
  [[ "$*" == "container inspect --format "*" liftoff-server" ]] || { echo "unexpected docker $*" >&2 && return 1; }
  echo 10.0.0.1
}

fake_sleep() { :; }

"fake_$(basename "$0")" "$@"
