#!/usr/bin/env bash
# 바뀐 파일로 어떤 검사·게시 묶음을 돌릴지 정해 GITHUB_OUTPUT에 쓴다.
#   go·web·docker: 검사 묶음. web은 화면을 게시해야 할 때도 true다(게시가 web-check의 결과물을 쓴다).
#   image·publish_web: 이미지·화면을 새로 빌드·게시할지. image_source·web_source: 이 커밋에 쓸 이미지·화면의 커밋.
#   입력이 안 바뀌면 기준 실행(마지막 성공한 main-ci)의 publish-record가 적은 커밋을 이어받는다.
# 확실하지 않으면(기준·기록이 없거나 깨졌거나, 조상이 아니거나 git·gh가 실패하면) 모두 true로 둔다.
# 기록 아티팩트는 저장소 기본 보관 기간이 지나면 사라지고, 그러면 한 번 전부 게시한다(게시 쪽으로만 기운다).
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
      # cmd/·internal/ 아래 md는 .dockerignore의 *.md(루트에만 적용)에 안 걸려 이미지 빌드 컨텍스트에 들어간다.
      test/* | web/* | cmd/*.md | internal/*.md) ;;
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
      internal/store/storetest/*) ;;
      cmd/*.md | internal/*.md) c_image=true ;;
      *.md | *_test.go | testdata/* | */testdata/*) ;;
      # Trivy는 저장소 루트의 trivy.yaml을 설정으로 자동으로 읽는다.
      Dockerfile | .dockerignore | Dockerfile.dockerignore | .trivyignore.yaml | trivy.yaml | trivy.yml | go.mod | go.sum | cmd/* | internal/*) c_image=true ;;
    esac
  done <"$list"
  rm -f "$list"
}

# 기준 실행 $1의 publish-record 아티팩트에서 이미지·화면 커밋을 읽어 rec_image·rec_web에 둔다.
# 아티팩트가 없거나(보관 기간 만료 포함) 읽기에 실패하거나, 값이 40자리 16진수가 아니거나 저장소에 없는 커밋이면 1을 돌려준다.
# 그러면 호출한 쪽이 모두 검사·게시한다. 기준을 모를 때 게시를 건너뛰는 경로는 없다.
read_record() {
  local dir
  dir=$(mktemp -d)
  if ! gh run download "$1" -n publish-record -D "$dir" >/dev/null 2>&1; then
    rm -rf "$dir"
    return 1
  fi
  rec_image=$(jq -er '.image_source' "$dir/publish-record.json" 2>/dev/null) || rec_image=""
  rec_web=$(jq -er '.web_source' "$dir/publish-record.json" 2>/dev/null) || rec_web=""
  rm -rf "$dir"
  local s
  for s in "$rec_image" "$rec_web"; do
    [[ "$s" =~ ^[0-9a-f]{40}$ ]] || return 1
    git cat-file -e "$s^{commit}" 2>/dev/null || return 1
  done
}

base="" base_run="" need_record=false
case "${GITHUB_EVENT_NAME:-}" in
  pull_request)
    # PR의 checkout은 base와 합친 커밋이라, 첫 번째 부모와의 차이가 PR이 바꾸는 파일이다.
    base=$(git rev-parse --verify --quiet 'HEAD^1^{commit}') || base=""
    ;;
  push | workflow_dispatch)
    if [ "${GITHUB_EVENT_NAME}" = push ] || [ "${SELECTIVE:-}" = true ]; then
      need_record=true
      # 검사 묶음과 게시 판단 모두 마지막으로 성공한 main-ci 실행 R 하나를 기준으로 한다.
      # 앞 실행이 실패했으면 그 변경도 다시 검사·게시한다. schedule 실행은 게시하지 않으므로 기준에서 뺀다.
      read -r base_run base < <(gh run list --workflow main-ci.yml --branch main --status success --limit 20 \
        --json databaseId,headSha,event \
        --jq '(map(select(.event != "schedule"))[0] // empty) | "\(.databaseId) \(.headSha)"') || base=""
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
elif [ "$need_record" = true ] && ! read_record "$base_run"; then
  echo "기준 실행의 게시 기록을 읽을 수 없어 모두 검사·게시한다."
else
  echo "비교 기준: $base"
  go=$c_go web=$c_web docker=$c_docker image=$c_image publish_web=$c_web
  # 입력이 바뀌지 않은 산출물은 기준 실행이 기록한 커밋을 이어받는다.
  if [ "$need_record" = true ]; then
    [ "$c_image" = false ] && image_source=$rec_image
    [ "$c_web" = false ] && web_source=$rec_web
  fi
fi

write_outputs
