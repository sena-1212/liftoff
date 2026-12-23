#!/usr/bin/env bash
# 이미지 하나를 태그 하나로 게시하고, 게시된 다이제스트만 stdout에 낸다.
# 사용법: publish-image.sh <docker save 파일 또는 OCI 레이아웃 폴더> <저장소:태그>
# OCI 폴더는 다시 압축하지 않고 올려 다이제스트가 폴더의 것과 같다.
# 레지스트리 로그인은 호출하는 쪽이 먼저 한다(skopeo가 REGISTRY_AUTH_FILE을 읽는다).
set -euo pipefail

if [ $# -ne 2 ]; then
  echo "사용법: $0 <이미지 파일 또는 폴더> <저장소:태그>" >&2
  exit 2
fi
source=docker-archive:$1
copy=(skopeo copy)
if [ -d "$1" ]; then
  source=oci:$1
  copy+=(--preserve-digests)
fi
target=docker://$2

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# --raw는 매니페스트만 읽어, 게시 자격 증명에 레이어를 받을 권한이 없어도 된다.
if skopeo inspect --raw "$target" >"$work/published" 2>"$work/error"; then
  echo "이미 게시된 태그라 올리지 않는다." >&2
  skopeo manifest-digest "$work/published"
  exit 0
fi
# 태그가 없다는 응답일 때만 올린다. 인증·네트워크 오류를 "없음"으로 보면 게시한 태그를 덮어쓸 수 있다.
if ! grep -q 'manifest unknown' "$work/error"; then
  cat "$work/error" >&2
  echo "태그가 있는지 확인하지 못해 게시하지 않는다." >&2
  exit 1
fi

# docker save 파일은 레이어를 다시 압축해 매니페스트 다이제스트가 달라지므로, 이미지 내용을 가리키는 config 다이제스트로 비교한다.
want=$(skopeo inspect --raw "$source" | jq -er .config.digest)
"${copy[@]}" "$source" "$target" >&2
skopeo inspect --raw "$target" >"$work/published"
got=$(jq -er .config.digest "$work/published")
if [ "$got" != "$want" ]; then
  echo "게시된 이미지가 파일과 다르다(config: 파일 $want, 게시 $got)." >&2
  exit 1
fi
skopeo manifest-digest "$work/published"
