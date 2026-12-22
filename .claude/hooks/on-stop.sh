#!/usr/bin/env bash
# .claude/hooks/on-stop.sh — Claude가 멈추려 할 때 scripts/check.sh를 돌린다. 실패하면 종료 코드 2로 되돌려 보내고, 세 번 되돌려 보낸 뒤에도 실패하면 멈추게 둔다.
# sstack이 관리하는 파일이다. install.sh --project를 다시 실행하면 템플릿으로 덮어쓰므로 고치지 않는다. 검사 내용은 scripts/check.sh에서 바꾼다.
# 종료 코드 1은 Claude Code가 훅 자체의 오류로 보고 Claude를 그냥 끝내므로, 검사 실패는 2로 바꾼다. 훅 출력은 10,000자 상한이 있어 실패 출력은 끝부분만 보낸다.
# 바뀐 것이 없거나 마지막으로 통과한 뒤 그대로면 건너뛴다(질문에 답만 한 턴에는 돌지 않는다). 끄려면 SSTACK_STOP_CHECK=0.
# 훅은 샌드박스 밖에서 돈다. check.sh에는 이 컴퓨터에서 직접 돌려도 되는 명령만 적는다.
[ "${SSTACK_STOP_CHECK:-}" = 0 ] && exit 0
cd "${CLAUDE_PROJECT_DIR:-.}" || exit 2
[ -f scripts/check.sh ] || exit 0
sid=$(sed -n 's/.*"session_id"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n1)
base="${TMPDIR:-/tmp}/sstack-stop-check-${sid:-unknown}"
# 기본 브랜치에서 달라진 것이 없으면 검사할 것이 없다.
if [ -z "$(git status --porcelain 2>/dev/null)" ] && git merge-base --is-ancestor HEAD origin/HEAD 2>/dev/null; then exit 0; fi
state=$({ git rev-parse HEAD; git diff HEAD; git ls-files -o --exclude-standard -z | xargs -0 cksum; } 2>/dev/null | cksum)
[ "$(cat "$base.ok" 2>/dev/null)" = "$state" ] && exit 0
bash scripts/check.sh > "$base.log" 2>&1 < /dev/null; rc=$?
if [ "$rc" = 0 ]; then echo "$state" > "$base.ok"; rm -f "$base.tries" "$base.log"; exit 0; fi
# 127: 검사 명령을 찾지 못함. 코드 문제가 아니라 이 앱이 물려받은 PATH 문제라 되돌려 보내지 않는다.
if [ "$rc" = 127 ]; then
  echo '{"systemMessage": "scripts/check.sh의 명령을 찾지 못해 검사를 건너뛰었다. 이 앱이나 터미널의 PATH에 그 도구가 있는지 확인한다."}'
  exit 0
fi
echo try >> "$base.tries"
if [ "$(wc -l < "$base.tries")" -gt 3 ]; then
  rm -f "$base.tries"
  echo '{"systemMessage": "scripts/check.sh가 세 번 되돌려 보낸 뒤에도 실패했다. merge 전에 검사를 다시 돌린다."}'
  exit 0
fi
echo "scripts/check.sh 실패:" >&2
[ "$(wc -l < "$base.tries")" -eq 3 ] && echo "마지막으로 되돌려 보낸다. 이번에도 고치지 못하면 실패한 검사를 사용자에게 보고하고 멈춘다." >&2
tail -n 80 "$base.log" | tail -c 8000 >&2
echo "검사가 틀렸거나 필요한 것에 접근할 수 없으면 우회하지 말고 무엇이 막는지 말한다." >&2
echo "Checks failed"
exit 2
