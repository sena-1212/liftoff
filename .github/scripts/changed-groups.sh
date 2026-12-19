#!/usr/bin/env bash
# 바뀐 파일로 어떤 검사·게시 묶음을 돌릴지 정해 GITHUB_OUTPUT에 쓴다.
#   go·web·docker: 검사 묶음. web은 화면을 게시해야 할 때도 true다(게시가 web-check의 결과물을 쓴다).
#   image·publish_web: 이미지·화면을 새로 빌드·게시할지. image_source·web_source: 이 커밋에 쓸 이미지·화면의 커밋.
# 확실하지 않으면(기준이 없거나 조상이 아니거나 git·gh가 실패하면) 모두 true로 둔다.
# 환경 변수: GITHUB_EVENT_NAME, SELECTIVE(main-ci dispatch 입력), GH_TOKEN(main 실행 조회).
set -euo pipefail

head=$(git rev-parse HEAD)
go=true web=true docker=true image=true publish_web=true
image_source=$head web_source=$head

write_outputs() {
  {
    echo "go=$go"
    echo "web=$web"
    echo "docker=$docker"
    echo "image=$image"
    echo "publish_web=$publish_web"
    echo "image_source=$image_source"
    echo "web_source=$web_source"
  } | tee -a "${GITHUB_OUTPUT:-/dev/null}"
}

# $1부터 HEAD까지 바뀐 파일로 c_go·c_web·c_docker·c_image를 정한다. git이 실패하면 1을 돌려준다.
classify() {
  local list f
  list=$(mktemp)
  # 이름 바꾸기는 삭제와 추가로 보아, 코드 파일을 .md로 바꿔도 옛 경로의 묶음이 돈다.
  if ! git diff --name-only --no-renames -z "$1" HEAD >"$list" 2>/dev/null; then
    rm -f "$list"
    return 1
  fi
  c_go=false c_web=false c_docker=false c_image=false
  # 파일 이름은 로그에 찍지 않는다(이름이 ::로 시작하면 Actions 명령으로 해석된다).
  while IFS= read -r -d '' f; do
    case "$f" in
      # test/ 아래 md는 시험이 읽고(test/cloudverify), web/ 아래 md는 빌드 결과에 복사돼 게시될 수 있어 입력으로 센다.
      test/* | web/*) ;;
      # 그 밖의 문서는 어떤 검사도 읽지 않는다.
      *.md) continue ;;
      # CI 설정이 바뀌면 바뀐 설정으로 모두 돌려 본다.
      .github/workflows/* | .github/actions/* | .github/scripts/* | .gitattributes)
        c_go=true c_web=true c_docker=true c_image=true
        break
        ;;
    esac
    case "$f" in
      # go.work·go.work.sum은 go 명령이 저장소 루트에서 자동으로 읽는다(이미지 빌드에는 복사하지 않는다).
      *.go | go.mod | go.sum | go.work | go.work.sum | .golangci.yml | cmd/* | internal/* | test/*) c_go=true ;;
    esac
    case "$f" in
      # make는 GNUmakefile, makefile, Makefile 순으로 찾는다.
      web/* | Makefile | GNUmakefile | makefile) c_web=true ;;
    esac
    case "$f" in
      # hadolint는 저장소 루트의 .hadolint.yaml을 설정으로 읽는다.
      Dockerfile | .hadolint.yaml) c_docker=true ;;
    esac
    # 이미지에 들어가는 파일만 본다. 시험·문서 제외는 .dockerignore와 같게 맞춘다.
    # BuildKit은 Dockerfile.dockerignore가 있으면 .dockerignore 대신 읽는다.
    case "$f" in
      *.md | *_test.go | testdata/* | */testdata/* | internal/store/storetest/*) ;;
      Dockerfile | .dockerignore | Dockerfile.dockerignore | .trivyignore.yaml | go.mod | go.sum | cmd/* | internal/*) c_image=true ;;
    esac
  done <"$list"
  rm -f "$list"
}

# 최근 main-ci 실행(schedule 제외, 최신순)에서 $1(성공한 job 이름 목록에 대한 jq 조건)을 만족하는
# 가장 최근 실행 하나의 커밋을 출력한다. 없으면 빈 값, API가 실패하면 1을 돌려준다.
# 가장 최근 게시 하나만 본다. 보관 규칙이 최근 10개와 production·previous만 남겨 오래된 게시는 지워질 수 있다.
latest_published() {
  local runs id sha names
  runs=$(gh run list --workflow main-ci.yml --branch main --limit 20 --json databaseId,headSha,event \
    --jq '.[] | select(.event != "schedule") | "\(.databaseId) \(.headSha)"') || return 1
  while read -r id sha; do
    [ -n "$id" ] || continue
    # 다시 실행한 실행은 마지막 시도의 job만 나온다.
    names=$(gh api "repos/{owner}/{repo}/actions/runs/$id/jobs?per_page=100" \
      --jq '[.jobs[] | select(.conclusion == "success") | .name]') || return 1
    if jq -e "$1" <<<"$names" >/dev/null; then
      echo "$sha"
      return 0
    fi
  done <<<"$runs"
}

# 입력이 같은 게시가 이미 있으면 그 커밋을, 아니면 빈 값을 출력한다(산출물 재사용).
# $1: 게시 job 조건(jq), $2: 비교할 묶음 변수 이름(c_web·c_image).
reusable_source() {
  local p
  p=$(latest_published "$1") || return 0
  [ -n "$p" ] || return 0
  classify "$p" || return 0
  if [ "${!2}" = false ]; then
    echo "$p"
  fi
}

base=""
publish_check=false
case "${GITHUB_EVENT_NAME:-}" in
  pull_request)
    # PR의 checkout은 base와 합친 커밋이라, 첫 번째 부모와의 차이가 PR이 바꾸는 파일이다.
    base=$(git rev-parse --verify --quiet 'HEAD^1^{commit}') || base=""
    ;;
  push | workflow_dispatch)
    if [ "${GITHUB_EVENT_NAME}" = push ] || [ "${SELECTIVE:-}" = true ]; then
      publish_check=true
      # 검사는 마지막으로 성공한 main-ci의 커밋부터 본다. 앞 실행이 실패했으면 그 변경도 다시 검사한다.
      # schedule 실행은 게시하지 않으므로 기준에서 뺀다.
      base=$(gh run list --workflow main-ci.yml --branch main --status success --limit 20 \
        --json headSha,event --jq 'map(select(.event != "schedule"))[0].headSha // empty') || base=""
    fi
    ;;
esac
# merge_group·schedule·손으로 실행한 dispatch는 base가 비어 모두 true다.

if [ -z "$base" ]; then
  echo "비교 기준이 없어 모두 검사한다."
elif ! git merge-base --is-ancestor "$base" HEAD 2>/dev/null; then
  echo "비교 기준이 HEAD의 조상이 아니거나 확인할 수 없어 모두 검사한다."
elif ! classify "$base"; then
  echo "git diff가 실패해 모두 검사한다."
else
  echo "비교 기준: $base"
  go=$c_go web=$c_web docker=$c_docker image=$c_image publish_web=$c_web
fi

# 게시는 검사 기준과 따로, 입력이 같은 가장 최근 게시가 있을 때만 건너뛴다.
# 마지막 전체 성공과 비교하면, 실패한 실행이 게시한 화면을 되돌린 커밋이 게시를 건너뛸 수 있다.
if [ "$publish_check" = true ]; then
  p=$(reusable_source 'index("publish-web") != null' c_web)
  if [ -n "$p" ]; then
    publish_web=false web_source=$p
  else
    publish_web=true web=true
  fi
  p=$(reusable_source 'index("publish (server)") != null and index("publish (agent)") != null' c_image)
  if [ -n "$p" ]; then
    image=false image_source=$p
  else
    image=true
  fi
fi

write_outputs
