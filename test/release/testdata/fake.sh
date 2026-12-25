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
#   clock               가짜 sleep이 더한 초
#   vm/<이름>/started   에이전트를 재시작한 때의 clock
#   vm/<이름>/lives     에이전트 컨테이너가 이만큼(초) 떠 있다가 죽고, systemd가 5초 뒤 새 컨테이너로 다시 띄운다. 없으면 죽지 않는다
#   vm/<이름>/same-id   있으면 다시 떠도 컨테이너 ID는 같고 재시작 횟수만 오른다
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

clock() { cat "$state/clock" 2>/dev/null || echo 0; }

# 앱 VM의 서비스는 시작할 때마다 저장소 값의 이미지로 뜬다.
fake_systemctl() {
  [ "$*" = "restart liftoff-agent" ] || { echo "unexpected systemctl $*" >&2 && return 1; }
  log "restart $FAKE_VM"
  cp "$state/value" "$state/vm/$FAKE_VM/version"
  clock >"$state/vm/$FAKE_VM/started"
}

# 지금 떠 있는 에이전트 컨테이너로 docker inspect의 형식 문자열을 채운다. 떠 있지 않으면 컨테이너가 없다(docker run --rm).
agent_inspect() { # <형식>
  local vm=$state/vm/$FAKE_VM out=$1 started lives age count=0 id
  started=$(cat "$vm/started")
  if [ -e "$vm/lives" ]; then
    lives=$(cat "$vm/lives")
    age=$(($(clock) - started))
    count=$((age / (lives + 5)))
    if [ $((age % (lives + 5))) -ge "$lives" ]; then
      echo "No such object: liftoff-agent" >&2
      return 1
    fi
  fi
  id=container-$started-$count
  if [ -e "$vm/same-id" ]; then id=container-$started; else count=0; fi
  out=${out//'{{if .State.Running}}'/}
  out=${out//'{{end}}'/}
  out=${out//'{{.Id}}'/$id}
  out=${out//'{{.RestartCount}}'/$count}
  out=${out//'{{.Image}}'/image-$(cat "$vm/version")}
  echo "$out"
}

fake_docker() {
  case "$*" in
    "container inspect --format "*" liftoff-server") echo 10.0.0.1 ;;
    "login "*) cat >/dev/null ;;
    "pull --quiet "*) log "pull $FAKE_VM" ;;
    "inspect -f "*" liftoff-agent") agent_inspect "$3" ;;
    "image inspect -f "*" image-sha256:"*) echo "$REPOSITORY@${5#image-}" ;;
    *) echo "unexpected docker $*" >&2 && return 1 ;;
  esac
}

# 옵션 뒤의 값을 낸다.
option() { # <옵션> <인자>...
  local name=$1
  shift
  while [ $# -gt 1 ]; do
    if [ "$1" = "$name" ]; then echo "$2" && return; fi
    shift
  done
  return 1
}

fake_aws() {
  local id image
  case "$*" in
    "ec2 describe-instances "*) cut -d' ' -f1 "$state/vms" | paste -s - ;;
    "ecr get-login-password "*) echo password ;;
    "ecr describe-images "*)
      image=$(option --image-ids "$@")
      if ! cat "$state/tag/${image#imageTag=}" 2>/dev/null; then
        echo ImageNotFoundException >&2
        return 1
      fi
      ;;
    "ecr batch-get-image "*)
      image=$(option --image-ids "$@")
      jq -n --arg digest "${image#imageDigest=}" '{mediaType: "manifest", digest: $digest}'
      ;;
    "ecr put-image "*) option --image-manifest "$@" | jq -r .digest >"$state/tag/$(option --image-tag "$@")" ;;
    "ssm put-parameter "*)
      option --value "$@" >"$state/value"
      log value
      ;;
    "ssm send-command "*) # 받은 VM 모두에서 스크립트를 돌린다
      image=$(option --parameters "$@")
      jq -r '.commands[]' "${image#file://}" >"$state/script"
      shift 2
      while [ "$1" != --instance-ids ]; do shift; done
      shift
      while [[ $1 != --* ]]; do
        if FAKE_VM=$1 bash "$state/script" >/dev/null 2>"$state/vm/$1/stderr"; then echo Success; else echo Failed; fi >"$state/vm/$1/command"
        shift
      done
      echo command
      ;;
    "ssm get-command-invocation "*)
      id=$(option --instance-id "$@")
      if [ "$(option --query "$@")" = Status ]; then cat "$state/vm/$id/command"; else cat "$state/vm/$id/stderr"; fi
      ;;
    *) echo "unexpected aws $*" >&2 && return 1 ;;
  esac
}

fake_sleep() { echo $(($(clock) + $1)) >"$state/clock"; }

"fake_$(basename "$0")" "$@"
