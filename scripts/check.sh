#!/usr/bin/env bash
# scripts/check.sh — PR 전에 통과해야 하는 빠른 검사 묶음. Stop 훅(.claude/hooks/on-stop.sh)이 이 파일을 실행한다. CI에서도 같은 파일을 쓰면 된다.
# checks에 이 repo의 테스트·빌드·린트 명령을 한 줄에 하나씩 적는다. 바뀐 것이 있는 턴마다 돌므로 오래 걸리는 검사(약 2분 이상)는 CI에만 둔다.
# 검사를 모두 돌린 뒤 실패한 것을 목록으로 보여 주고, 하나라도 실패하면 1로 끝난다. 실패가 모두 '명령 없음'이면 127로 끝난다.
# 비어 있을 때만 install.sh --project --check '<명령>'으로 채울 수 있다. 그 뒤에는 사람이 직접 고친다(Claude의 수정은 deny로 막는다).
set -u
cd "$(dirname "$0")/.." || exit 1
checks=(
  'go vet -tags liftoff_test ./...'
  'npm --prefix web run lint'
  'npm --prefix web run typecheck'
)
if [ ${#checks[@]} -eq 0 ]; then echo "scripts/check.sh: 아직 검사 명령이 없다."; exit 0; fi
failed=(); real=0
for c in "${checks[@]}"; do
  echo "== $c"
  bash -c "$c"; rc=$?
  [ "$rc" = 0 ] && continue
  failed+=("$c"); [ "$rc" = 127 ] || real=1
done
if [ ${#failed[@]} -eq 0 ]; then echo "모든 검사 통과"; exit 0; fi
echo "실패한 검사:"; printf -- '- %s\n' "${failed[@]}"
[ "$real" = 1 ] && exit 1
exit 127
