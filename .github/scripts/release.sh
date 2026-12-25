#!/usr/bin/env bash
# 커밋 태그 이미지를 서버나 에이전트의 운영 버전으로 올리고 켜진 VM에 반영한다. release-component.yml이 클라우드에 로그인한 뒤 부른다.
# release.sh [recover | rollback]: 인자가 없으면 출시, recover는 끊긴 출시 정리, rollback은 production 태그의 버전으로 되돌리기다.
set -euo pipefail
shopt -s inherit_errexit

: "${COMPONENT:?}" "${COMMIT:?}" "${REPOSITORY:?}"
mode=${1:-release}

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

environment=production-$COMPONENT
# shellcheck source=release-lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/release-lib.sh"
# 구성 요소마다 다른 일(tag_digest, set_tag, find_vms, pull_image, check_spare, set_value, restart_vms)은 여기서 읽는다.
# shellcheck source=release-server.sh
source "$(dirname "${BASH_SOURCE[0]}")/release-$COMPONENT.sh"

finished=false
interrupted=false
changed=false  # 운영 버전 값을 바꾸기 시작했다. 여기서 실패하면 되돌린다.
verified=false # 모든 VM이 새 버전으로 정상이다. 여기서부터는 실패해도 되돌리지 않는다.
verified_note="모든 VM이 새 버전으로 정상." # 이 문구로 시작하는 상태 설명은 recover에도 그것을 알린다.
# 실패 때 Deployment 설명에 남길, 지금까지 바뀐 것.
fail_note="저장소 값·태그 그대로."
work=$(mktemp -d)

# <새 목록(줄 단위)> <기존 목록(줄 단위)>에 없는 줄만 낸다.
added_lines() {
  comm -13 <(sort <<<"$2" | sed '/^$/d') <(sort <<<"$1" | sed '/^$/d')
}

# 되돌리고 결과를 fail_note에 남긴다. set -e가 살아 있는 새 프로세스로 돌려 중간 실패를 놓치지 않는다.
roll_back() {
  local status=0
  bash "${BASH_SOURCE[0]}" rollback || status=$?
  case $status in
    0) fail_note="이전 버전으로 되돌림." ;;
    3) fail_note="되돌릴 이전 버전이 없음. 저장소 값은 이 커밋의 버전." ;;
    *) fail_note="되돌리기도 실패. VM 상태를 직접 확인한다." ;;
  esac
  log "$fail_note"
}

# 어느 단계에서 실패하든 만들어 둔 Deployment에는 실패가 남는다. 신호로 끊기면 남은 시간이 짧아 recover에 맡긴다.
on_exit() {
  status=$?
  trap - EXIT
  if [ "$mode" = release ] && [ -n "$deployment_id" ] && [ "$finished" != true ] && [ "$interrupted" != true ]; then
    if [ "$changed" = true ] && [ "$verified" != true ]; then roll_back; fi
    retry set_status failure "출시 실패. $fail_note" || echo "::warning::Deployment 상태를 실패로 두지 못했다."
  fi
  rm -rf "$work"
  exit "$status"
}
trap on_exit EXIT
trap 'interrupted=true; exit 143' INT TERM HUP

# --- 되돌리기 ------------------------------------------------------------------------------------

# 되돌릴 버전이 없으면 3으로 끝난다.
if [ "$mode" = rollback ]; then
  digest=$(retry tag_digest production)
  failed=$(retry tag_digest "$COMMIT")
  if [ -z "$digest" ] || [ "$digest" = "$failed" ]; then exit 3; fi
  log "되돌리기: $digest"
  retry set_value
  find_vms
  restart_vms
  exit 0
fi

# 출시한 실행이 상태를 끝맺지 못했을 때만 일한다.
if [ "$mode" = recover ]; then
  find_deployment
  case $deployment_state in
    queued) ;;
    in_progress)
      # shellcheck disable=SC2154 # find_deployment가 정한다.
      if [[ $deployment_description == "$verified_note"* ]]; then
        retry set_status failure "출시가 끊김. $verified_note 태그는 확인하지 못함. 같은 커밋으로 다시 실행하면 맞춰진다."
        exit 0
      fi
      current=$(retry tag_digest production)
      digest=$(retry tag_digest "$COMMIT")
      if [ "$current" = "$digest" ]; then
        fail_note="production 태그가 이미 이 버전이라 되돌리지 않음."
      else
        roll_back
      fi
      ;;
    *) exit 0 ;;
  esac
  retry set_status failure "출시가 끊김. $fail_note"
  exit 0
fi

# --- 출시 ---------------------------------------------------------------------------------------

# 1. 커밋 태그 이미지의 다이제스트. 없으면 아무것도 바꾸지 않고 실패한다.
digest=$(tag_digest "$COMMIT")
if [[ ! $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "::error::커밋 $COMMIT 태그 이미지가 레지스트리에 없다."
  exit 1
fi
log "다이제스트: $digest"
summary "구성 요소: \`$COMPONENT\`"
summary "커밋: \`$COMMIT\`"
summary "다이제스트: \`$digest\`"

old_production=$(tag_digest production)
old_previous=$(tag_digest previous)

skip() { # <outcome> <까닭>
  log "$2"
  summary "출시하지 않음: $2"
  output outcome "$1"
  exit 0
}

# 2. 자동 출시는 할 일이 있고 해도 되는지 먼저 본다.
if [ "${AUTO:-false}" = true ]; then
  [ "$old_production" != "$digest" ] || skip current "이미 운영 중인 버전이다."
  if attempted; then skip attempted "한 번 시도한 버전이라 자동으로 다시 출시하지 않는다. 손으로 출시하거나 고친 커밋을 머지한다."; fi
  find_vms
  [ ${#vms[@]} -gt 0 ] || skip off "켜진 VM이 없다. 켠 뒤 auto-release를 손으로 실행한다."
fi

# 3. Deployment를 만든다. 이 뒤의 모든 실패는 Deployment에 실패로 남는다.
# 옮기기 전 태그 값을 로그·요약에 남긴다. 일부만 옮겨진 채 실패해도 운영팀이 원래 값으로 되돌릴 수 있다.
create_deployment "$(jq -n --arg digest "$digest" --arg component "$COMPONENT" '{component: $component, digest: $digest}')"
log "태그 지금 값: production=${old_production:-없음} previous=${old_previous:-없음}"
summary "옮기기 전 태그: production \`${old_production:-없음}\`, previous \`${old_previous:-없음}\`"

# 4. 켜진 VM을 찾고 모두에서 이미지를 먼저 받는다. 하나라도 실패하면 아무것도 바꾸지 않는다.
# 손으로 실행한 출시는 대상이 0대여도 실패가 아니다. 저장소 값만 바꾸면 꺼진 VM은 켜질 때 새 버전으로 뜬다.
find_vms
check_spare
if [ ${#vms[@]} -gt 0 ]; then pull_image "${vms[@]}"; fi
log "대상 VM ${#vms[@]}대"

# 5. 이 이미지에 바뀌지 않는 release 태그를 더한다. production·previous는 위치 표시라 옮겨지므로, 지난 출시는
# 이 태그로 보존한다(레지스트리 정리 규칙이 release- 태그 이미지를 모두 남긴다). 실패하면 운영을 바꾸기 전에 실패한다.
release_tag=release-$(date -u +%Y%m%dT%H%M%SZ)
log "보존 태그: $release_tag"
retry set_tag "$release_tag" "$digest"
summary "보존 태그: \`$release_tag\`"

# 6. 저장소 값을 바꾼다. 그 전에 시작을 기록해, 끊겨도 recover와 다음 자동 출시가 안다.
retry set_status in_progress "태그 전 production=${old_production:7:12} previous=${old_previous:7:12} | $started_by"
log "저장소 값 변경"
changed=true
set_value

# 7. 값을 바꾼 뒤 한 번 더 조회해, 처음 조회 뒤 새로 켜진 VM도 받기·재시작·확인 대상에 넣는다.
before=$(printf '%s\n' "${vms[@]}")
find_vms
mapfile -t added < <(added_lines "$(printf '%s\n' "${vms[@]}")" "$before")
if [ ${#added[@]} -gt 0 ]; then pull_image "${added[@]}"; fi
restart_vms
verified=true
retry set_status in_progress "$verified_note 태그를 옮기는 중 | $started_by" || true

# 8. 성공했을 때만 태그를 옮긴다. previous = 지금 production이 가리키는 이미지(새 다이제스트와 다를 때만), production = 새 다이제스트.
# 일부만 옮겨지면 Deployment 설명에 그 사실과 원래 값을 남긴다.
fail_note="VM과 저장소 값은 새 버전, 태그 그대로. 같은 커밋으로 다시 실행하면 맞춰진다."
if [ -n "$old_production" ] && [ "$old_production" != "$digest" ]; then
  retry set_tag previous "$old_production"
  fail_note="VM과 저장소 값은 새 버전, previous 태그만 옮겨짐(원래 ${old_previous:7:12}), production은 그대로. 같은 커밋으로 다시 실행하면 맞춰진다."
fi
retry set_tag production "$digest"

# 9. 성공을 기록한다. 기록만 실패하면 실행을 실패로 끝내고 반영은 끝났음을 남긴다.
fail_note="반영 완료·기록 미확정. VM·저장소 값·태그는 새 다이제스트. 같은 커밋으로 다시 실행하면 기록이 맞춰진다."
if retry set_status success "$started_by"; then
  finished=true
  output outcome released
  log "출시 완료"
  exit 0
fi
echo "::error::$fail_note"
exit 1
