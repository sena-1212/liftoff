"""Claude Code PreToolUse hook: block `gh pr create` until this head has a local review.

Reads the hook JSON from stdin. Exit 2 blocks the tool call and shows stderr to the agent.
The marker is written by `review.py local ... --review-json`.
"""
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys

SEPARATORS = "();<>|&\n"                       # what ends one simple command in a shell line
ASSIGNMENT = re.compile(r"[A-Za-z_][A-Za-z0-9_]*=")
WRAPPERS = {"command", "env", "nohup", "time"}
SHELLS = {"bash", "sh", "zsh"}
VALUE_FLAGS = {"-R", "--repo"}                 # gh flags that take a value and may come before `pr`
# Used only when the line cannot be split into words (an unbalanced quote, a heredoc).
LOOSE = re.compile(r"(?:^|&&|\|\||[;|(])\s*(?:\w+=\S*\s+)*gh\s+(?:(?:-R|--repo)[=\s]\S+\s+)?pr\s+create(?=\s|$)",
                   re.MULTILINE)


def creates_pr(command, depth=0):
    """True when the shell line runs `gh pr create`. A line that only mentions the words
    (a commit message, an echo, a grep pattern) is not one."""
    try:
        lexer = shlex.shlex(command, posix=True, punctuation_chars=SEPARATORS)
        lexer.whitespace = " \t\r"
        lexer.whitespace_split = True
        tokens = list(lexer)
    except ValueError:
        return bool(LOOSE.search(command))
    words = []
    for token in tokens + [";"]:
        if token.strip(SEPARATORS):
            words.append(token)
            continue
        while words and (ASSIGNMENT.match(words[0]) or words[0] in WRAPPERS):
            words.pop(0)
        if words and os.path.basename(words[0]) in SHELLS and "-c" in words and depth < 2:
            script = words[words.index("-c") + 1:][:1]
            if script and creates_pr(script[0], depth + 1):
                return True
        if words and os.path.basename(words[0]) == "gh":
            rest = words[1:]
            while rest and rest[0].startswith("-"):
                rest = rest[2:] if rest[0] in VALUE_FLAGS else rest[1:]
            if rest[:2] == ["pr", "create"]:
                return True
        words = []
    return False


def main():
    try:
        event = json.load(sys.stdin)
    except ValueError:
        return 0
    command = (event.get("tool_input") or {}).get("command") or ""
    if event.get("tool_name") != "Bash" or not creates_pr(command):
        return 0
    cwd = event.get("cwd") or "."
    try:
        head = subprocess.run(["git", "-C", cwd, "rev-parse", "HEAD"], capture_output=True, text=True, check=True)
        git_dir = subprocess.run(["git", "-C", cwd, "rev-parse", "--absolute-git-dir"],
                                 capture_output=True, text=True, check=True)
        top = subprocess.run(["git", "-C", cwd, "rev-parse", "--show-toplevel"],
                             capture_output=True, text=True, check=True)
    except (subprocess.CalledProcessError, FileNotFoundError):
        return 0
    marker = Path(git_dir.stdout.strip()) / "pr-review" / f"{head.stdout.strip()}.json"
    if marker.is_file():
        return 0
    review = shlex.quote(str(Path(__file__).resolve().with_name("review.py")))
    print("이 커밋은 아직 로컬 리뷰를 거치지 않았어요. pr-review 스킬로 리뷰한 뒤 PR을 만드세요: "
          f"python3 -I {review} local {shlex.quote(top.stdout.strip())} --base <BASE> --head HEAD "
          "--review-json review.json --markdown",
          file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main())
