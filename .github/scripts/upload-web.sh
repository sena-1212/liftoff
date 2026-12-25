#!/usr/bin/env bash
# 빌드한 화면을 버킷에 올린다. 공개 중인 화면은 바꾸지 않는다(공개는 release-web.sh가 한다).
# 사용법: upload-web.sh <dist> <버킷> <커밋>
# gcloud 인증은 호출하는 쪽이 먼저 한다.
set -euo pipefail
shopt -s extglob

if [ $# -ne 3 ]; then
  echo "사용법: $0 <dist> <버킷> <커밋>" >&2
  exit 2
fi
dist=$1
bucket=gs://$2
release=$bucket/releases/$3

# 이름에 해시가 들어 있어 모든 커밋이 함께 쓴다. 열린 탭이 이전 파일을 계속 읽으므로 지우지 않는다.
gcloud storage cp --no-clobber --cache-control='public, max-age=31536000, immutable' \
  "$dist"/assets/* "$bucket/assets/"

echo "$3" >"$dist/version.txt"
gcloud storage cp --cache-control=no-cache "$dist"/!(assets|index.html) "$release/"
# release-web.sh는 index.html이 있으면 이 커밋이 모두 올라갔다고 본다. 그래서 마지막에 올린다.
gcloud storage cp --cache-control=no-cache "$dist/index.html" "$release/"
