#!/usr/bin/env bash
# release.sh가 부르는 클라우드 명령을 흉내 낸다. 부른 이름으로 어느 명령인지 정하고, 상태는 $FAKE_STATE의 파일에 둔다.
#   vms                 켜진 VM(줄마다 "<이름> <존>")
#   vm/<이름>/version   VM이 돌리는 다이제스트
#   vm/<이름>/health    ok면 healthz가 200이다
#   vm/<이름>/broken    있으면 어떤 버전으로 재시작해도 정상이 되지 않는다
#   vm/<이름>/flaps     있으면 재시작은 성공하지만 그 뒤 다시 비정상이 된다
#   bad-digest          이 다이제스트로 재시작하면 정상이 되지 않는다
#   tag/<태그>, value   레지스트리의 태그와 저장소 값
#   log                 한 일의 순서
set -euo pipefail
state=$FAKE_STATE
log() { echo "$*" >>"$state/log"; }

restart() { # <VM> <다이제스트>
  log "restart $1"
  echo "$2" >"$state/vm/$1/version"
  if [ -e "$state/vm/$1/broken" ] || [ "$2" = "$(cat "$state/bad-digest" 2>/dev/null)" ]; then
    echo bad >"$state/vm/$1/health"
    return 1
  fi
  echo ok >"$state/vm/$1/health"
  [ ! -e "$state/vm/$1/flaps" ] || echo bad >"$state/vm/$1/health"
}

fake_gcloud() {
  case "$*" in
    "compute instances list "*) cat "$state/vms" ;;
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
