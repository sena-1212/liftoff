#!/usr/bin/env bash
# 자동 출시할 이미지·화면 커밋을 고른다. publish-record 아티팩트가 있는(main-ci가 성공한) 커밋 가운데 main에서 가장 뒤의 것을 쓴다.
# main을 전체 기록과 함께 checkout한 곳에서 부른다. 출력(GITHUB_OUTPUT): image_commit, web_commit
set -euo pipefail
shopt -s inherit_errexit

records=$(gh api "repos/$GH_REPO/actions/artifacts?name=publish-record&per_page=100" --jq \
  '[.artifacts[] | select((.expired | not) and .workflow_run.head_branch == "main")] | sort_by(.created_at) | reverse
    | .[] | "\(.workflow_run.head_sha) \(.workflow_run.id)"')
run='' head=''
# 새 커밋부터 낸 목록에서 기록이 있는 첫 커밋을 찾는다.
read -r head run < <(awk 'NR == FNR { if (!($1 in run)) run[$1] = $2; next } $1 in run { print $1, run[$1]; exit }' \
  <(printf '%s\n' "$records") <(git rev-list --topo-order HEAD)) || true
if [ -z "$run" ]; then
  echo "::error::main-ci의 게시 기록이 없다. main-ci를 다시 실행한다."
  exit 1
fi

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
gh run download "$run" -n publish-record -D "$dir"
image=$(jq -er .image_source "$dir/publish-record.json")
web=$(jq -er .web_source "$dir/publish-record.json")
for commit in "$image" "$web"; do
  if [[ ! $commit =~ ^[0-9a-f]{40}$ ]]; then
    echo "::error::main-ci $run의 게시 기록이 커밋이 아니다."
    exit 1
  fi
done
{
  echo "image_commit=$image"
  echo "web_commit=$web"
} | tee -a "${GITHUB_OUTPUT:-/dev/null}"
{
  echo "- main 커밋: \`$head\` (main-ci $run)"
  echo "- 이미지 커밋: \`$image\`"
  echo "- 화면 커밋: \`$web\`"
} >>"${GITHUB_STEP_SUMMARY:-/dev/null}"
