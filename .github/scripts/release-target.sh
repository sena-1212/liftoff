#!/usr/bin/env bash
# 자동 출시할 이미지 커밋과 화면 커밋을 고른다. main-ci는 검사와 게시에 성공했을 때만 publish-record 아티팩트를 올리므로,
# 그 가운데 main에서 가장 뒤 커밋의 것(같은 커밋이면 나중 것)을 쓴다. 앞 커밋의 main-ci를 나중에 다시 돌려도 그 커밋으로 돌아가지 않는다.
# main의 최신 커밋을 전체 기록과 함께 checkout한 곳에서 부른다. 필요한 환경 변수: GH_TOKEN, GH_REPO
# 출력(GITHUB_OUTPUT): image_commit, web_commit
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
