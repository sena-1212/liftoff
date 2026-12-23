#!/usr/bin/env bash
# 빌드 로그 처리기 이미지를 다이제스트의 64자를 태그로 게시하고, 게시된 다이제스트만 stdout에 낸다.
# 서버 이미지에 든 다이제스트와 다르면 실패한다. 부르는 쪽은 그 서버 이미지를 게시하지 않는다.
# 사용법: publish-helper.sh <처리기 OCI 레이아웃 폴더> <서버 이미지 파일(docker save)> <저장소>
set -euo pipefail

if [ $# -ne 3 ]; then
  echo "사용법: $0 <처리기 폴더> <서버 이미지 파일> <저장소>" >&2
  exit 2
fi

want=$(skopeo inspect --config "docker-archive:$2" |
  jq -er '.config.Env[] | select(startswith("LIFTOFF_BUILD_LOG_HELPER_DIGEST=")) | ltrimstr("LIFTOFF_BUILD_LOG_HELPER_DIGEST=")')
if ! [[ "$want" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "서버 이미지에 처리기 이미지의 다이제스트가 없다." >&2
  exit 1
fi
# 태그를 바꿀 수 없는 저장소라, 다르면 올리기 전에 멈춘다.
got=$(jq -er '.manifests | select(length == 1) | .[0].digest' "$1/index.json")
if [ "$got" = "$want" ]; then
  # 태그가 없는 이미지는 처리기 저장소가 7일 뒤 지운다.
  got=$("${BASH_SOURCE[0]%/*}/publish-image.sh" "$1" "$3:${want#sha256:}")
fi
if [ "$got" != "$want" ]; then
  echo "처리기 이미지가 서버 이미지가 가리키는 것과 다르다(서버 $want, 처리기 $got)." >&2
  exit 1
fi
echo "$got"
