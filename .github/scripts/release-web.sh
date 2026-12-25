#!/usr/bin/env bash
# main-ci가 버킷의 releases/<커밋>/에 올려 둔 화면을 공개한다. 이전 커밋으로 실행하면 되돌리기다. web-release-run.yml이 부른다.
#
# 사용법: release-web.sh           공개한다. 복사를 시작한 뒤 실패하면 공개 전의 화면으로 되돌린다.
#         release-web.sh recover   공개가 중간에 끊겼으면 되돌린다. 스스로 끝낸 공개에는 아무것도 하지 않는다.
#
# 필수 환경 변수: COMMIT, BUCKET, WEB_URL, 그리고 release-lib.sh의 것. gcloud 인증은 호출하는 쪽이 먼저 한다.
# 출력(GITHUB_OUTPUT): outcome=released|current|attempted. AUTO=true일 때만 뒤의 둘이 나오고, 그때는 아무것도 바꾸지 않았다.
set -euo pipefail
shopt -s inherit_errexit

: "${COMMIT:?}" "${BUCKET:?}" "${WEB_URL:?}"
mode=${1:-release}
if [[ ! $COMMIT =~ ^[0-9a-f]{40}$ ]]; then
  echo "::error::커밋 SHA 40자리를 넣는다."
  exit 1
fi

environment=production-web
# shellcheck source=release-lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/release-lib.sh"

previous=
finished=false
interrupted=false
changed=false # 공개할 파일을 복사하기 시작했다. 여기서 실패하면 되돌린다.
fail_note="공개 중인 화면 그대로."

# Cloudflare가 HTML에 방문 통계 스크립트를 넣을 수 있어 화면 대신 커밋만 본다.
published() { curl -fsS --retry 3 --max-time 30 "$WEB_URL/version.txt"; }

# version.txt를 마지막에 올려, 그 값이 모두 공개된 커밋을 가리키게 한다. 스스로 끝내지 않고 실패를 돌려준다.
publish() { # <커밋>
  local release="gs://$BUCKET/releases/$1" files now
  files=$(gcloud storage ls "$release/") || return 1
  grep -vE '/(index\.html|version\.txt)$' <<<"$files" | gcloud storage cp --read-paths-from-stdin "gs://$BUCKET/" || return 1
  gcloud storage cp "$release/index.html" "gs://$BUCKET/" || return 1
  gcloud storage cp "$release/version.txt" "gs://$BUCKET/" || return 1
  now=$(published) || return 1
  [ "$now" = "$1" ] || { echo "::error::공개된 커밋이 $1이 아니다."; return 1; }
}

roll_back() {
  if [[ ! $previous =~ ^[0-9a-f]{40}$ ]] || [ "$previous" = "$COMMIT" ]; then
    fail_note="되돌릴 이전 화면이 없음."
  elif publish "$previous"; then
    fail_note="이전 화면(${previous:0:12})으로 되돌림."
  else
    fail_note="되돌리기도 실패. 이전 화면은 ${previous:0:12}."
  fi
  log "$fail_note"
}

# 만들어 둔 Deployment에는 실패가 남는다. 신호로 끊기면 남은 시간이 짧아 recover에 맡긴다.
on_exit() {
  status=$?
  trap - EXIT
  if [ "$mode" = release ] && [ -n "$deployment_id" ] && [ "$finished" != true ] && [ "$interrupted" != true ]; then
    if [ "$changed" = true ]; then roll_back; fi
    retry set_status failure "출시 실패. $fail_note" || echo "::warning::Deployment 상태를 실패로 두지 못했다."
  fi
  exit "$status"
}
trap on_exit EXIT
trap 'interrupted=true; exit 143' INT TERM HUP

if [ "$mode" = recover ]; then
  find_deployment
  case $deployment_state in
    queued) ;;
    in_progress)
      previous=$(gh api "repos/$GH_REPO/deployments/$deployment_id" --jq '.payload.previous // empty')
      now=$(published)
      if [ "$now" = "$COMMIT" ]; then fail_note="이 커밋이 모두 공개돼 되돌리지 않음."; else roll_back; fi
      ;;
    *) exit 0 ;;
  esac
  retry set_status failure "출시가 끊김. $fail_note"
  exit 0
fi

previous=$(published)
summary "구성 요소: \`web\`"
summary "커밋: \`$COMMIT\`"
summary "공개 전 커밋: \`$previous\`"

skip() { # <outcome> <까닭>
  log "$2"
  summary "출시하지 않음: $2"
  output outcome "$1"
  exit 0
}

if [ "${AUTO:-false}" = true ]; then
  [ "$previous" != "$COMMIT" ] || skip current "이미 공개 중인 화면이다."
  if attempted; then skip attempted "한 번 시도한 화면이라 자동으로 다시 공개하지 않는다. 손으로 공개하거나 고친 커밋을 머지한다."; fi
fi

create_deployment "$(jq -n --arg previous "$previous" '{component: "web", previous: $previous}')"
# 올라가지 않은 커밋이면 여기서 실패하고 공개 중인 화면은 그대로다.
gcloud storage ls "gs://$BUCKET/releases/$COMMIT/index.html" >/dev/null
retry set_status in_progress "$started_by"
changed=true
publish "$COMMIT"
changed=false
fail_note="공개 완료·기록 미확정. 같은 커밋으로 다시 실행하면 기록이 맞춰진다."
retry set_status success "$started_by"
finished=true
output outcome released
log "공개 완료"
