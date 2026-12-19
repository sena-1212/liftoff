#!/usr/bin/env bash
# 바뀐 파일로 어떤 검사·게시 묶음을 돌릴지 정해 GITHUB_OUTPUT에 go·web·docker·image를 true/false로 쓴다.
# 확실하지 않으면(기준이 없거나 조상이 아니거나 git·gh가 실패하면) 모두 true로 둔다.
# 환경 변수: GITHUB_EVENT_NAME, SELECTIVE(main-ci dispatch 입력), GH_TOKEN(main 기준 조회).
set -euo pipefail

go=true web=true docker=true image=true

write_outputs() {
  {
    echo "go=$go"
    echo "web=$web"
    echo "docker=$docker"
    echo "image=$image"
  } | tee -a "${GITHUB_OUTPUT:-/dev/null}"
}

base=""
case "${GITHUB_EVENT_NAME:-}" in
  pull_request)
    # PR의 checkout은 base와 합친 커밋이라, 첫 번째 부모와의 차이가 PR이 바꾸는 파일이다.
    base=$(git rev-parse --verify --quiet 'HEAD^1^{commit}') || base=""
    ;;
  push | workflow_dispatch)
    if [ "${GITHUB_EVENT_NAME}" = push ] || [ "${SELECTIVE:-}" = true ]; then
      # 마지막으로 성공한 main-ci의 커밋부터 본다. 앞 실행이 실패했으면 그 변경도 다시 검사·게시한다.
      # schedule 실행은 게시하지 않으므로 기준에서 뺀다(빼지 않으면 게시가 실패한 변경을 건너뛸 수 있다).
      base=$(gh run list --workflow main-ci.yml --branch main --status success --limit 20 \
        --json headSha,event --jq 'map(select(.event != "schedule"))[0].headSha // empty') || base=""
    fi
    ;;
esac
# merge_group·schedule·손으로 실행한 dispatch는 base가 비어 모두 true다.

if [ -z "$base" ]; then
  echo "비교 기준이 없어 모두 검사한다."
  write_outputs
  exit 0
fi
echo "비교 기준: $base"
if ! git merge-base --is-ancestor "$base" HEAD 2>/dev/null; then
  echo "비교 기준이 HEAD의 조상이 아니거나 확인할 수 없어 모두 검사한다."
  write_outputs
  exit 0
fi

list=$(mktemp)
trap 'rm -f "$list"' EXIT
# 이름 바꾸기는 삭제와 추가로 보아, 코드 파일을 .md로 바꿔도 옛 경로의 묶음이 돈다.
if ! git diff --name-only --no-renames -z "$base" HEAD >"$list"; then
  echo "git diff가 실패해 모두 검사한다."
  write_outputs
  exit 0
fi

go=false web=false docker=false image=false
# 파일 이름은 로그에 찍지 않는다(이름이 ::로 시작하면 Actions 명령으로 해석된다).
while IFS= read -r -d '' f; do
  case "$f" in
    # test/ 아래 md는 시험이 읽고(test/cloudverify), web/ 아래 md는 빌드 결과에 복사돼 게시될 수 있어 입력으로 센다.
    test/* | web/*) ;;
    # 그 밖의 문서는 어떤 검사도 읽지 않는다.
    *.md) continue ;;
    # CI 설정이 바뀌면 바뀐 설정으로 모두 돌려 본다.
    .github/workflows/* | .github/actions/* | .github/scripts/* | .gitattributes)
      go=true web=true docker=true image=true
      break
      ;;
  esac
  case "$f" in
    # go.work·go.work.sum은 go 명령이 저장소 루트에서 자동으로 읽는다(이미지 빌드에는 복사하지 않는다).
    *.go | go.mod | go.sum | go.work | go.work.sum | .golangci.yml | cmd/* | internal/* | test/*) go=true ;;
  esac
  case "$f" in
    # make는 GNUmakefile, makefile, Makefile 순으로 찾는다.
    web/* | Makefile | GNUmakefile | makefile) web=true ;;
  esac
  case "$f" in
    # hadolint는 저장소 루트의 .hadolint.yaml을 설정으로 읽는다.
    Dockerfile | .hadolint.yaml) docker=true ;;
  esac
  # 이미지에 들어가는 파일만 본다. 시험·문서 제외는 .dockerignore와 같게 맞춘다.
  # BuildKit은 Dockerfile.dockerignore가 있으면 .dockerignore 대신 읽는다.
  case "$f" in
    *.md | *_test.go | testdata/* | */testdata/* | internal/store/storetest/*) ;;
    Dockerfile | .dockerignore | Dockerfile.dockerignore | .trivyignore.yaml | go.mod | go.sum | cmd/* | internal/*) image=true ;;
  esac
done <"$list"

write_outputs
