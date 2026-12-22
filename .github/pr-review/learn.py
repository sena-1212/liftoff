"""Build and condense REVIEW.md, write the PR history file, and check the reviewer against saved cases.

REVIEW.md holds only what steers a review (severity, what not to report, rules, checks): that is all
the review agent reads. PR history, risky paths and incidents go to .github/pr-review/history.md, which
the risk score reads.

Python 3.11+, standard library only. Run next to review.py.
The REVIEW.md layout follows pr-review-lite (MIT, github.com/jha0313/skills_repo).
"""
import argparse
from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
from difflib import SequenceMatcher
import re
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import review as kit  # noqa: E402

SEVERITY = "## 심각도 / Severity"
SKIP = "## 보고하지 않을 것 / Do not report"
RULES = "## 규칙 / Rules"
CHECKS = "## 검사 / Checks"
RISKY = kit.RISKY_HEADING
HISTORY = "## 있었던 일 / History"
KEPT = {
    SEVERITY: "<!-- 이 저장소에서 무엇이 실패인지 적어요. 막을 것(blocking)과, 아무리 커도 minor인 것을 한 줄씩. -->",
    SKIP: "<!-- CI가 이미 막는 것, 생성 파일처럼 지적하지 않을 것을 적어요. -->",
    RULES: "<!-- 저장소를 읽고 채워요. 한 줄에 규칙 하나: - **R-01** · `경로` · 지킬 것 · 확인 방법(명령 또는 파일:줄) · 근거(#PR 또는 장애 기록) -->",
    CHECKS: "<!-- CI 설정과 패키지 설정에서 찾은 검사 명령을 적어요. -->",
}
RULE_LINE = re.compile(r"^-\s+\*\*(R-\d+)\*\*\s+·\s+(.*)$")
# The first pattern that matches a heading names its section, so a hand-written "## Rules" counts too.
SECTION = {SEVERITY: r"심각도|severity", SKIP: r"보고하지 않|(?:do not|don't) report",
           RULES: r"규칙|rules", CHECKS: r"검사|checks"}
GENERATED = r"위험 경로|risky paths|있었던 일|history|근거|source"  # sections older versions wrote here
SOFT_BYTES = 8_000  # 8 of the 10 real REVIEW.md files surveyed are under this (docs/pr-review-architecture.md, section 9)


def sections(text):
    """Split a REVIEW.md into [(heading line, body)] for its level-2 sections."""
    parts = re.split(r"(?m)^(## .*)$", text)
    return [(parts[i].strip(), parts[i + 1].strip()) for i in range(1, len(parts) - 1, 2)]


def section_body(text, heading):
    for title, body in sections(text):
        if next((key for key, words in SECTION.items() if re.search(words, title, re.IGNORECASE)), None) == heading:
            return body
    return None


def foreign_sections(previous):
    """Hand-written sections a rebuild would drop: none of SECTION, nor an old generated one."""
    known = "|".join([*SECTION.values(), GENERATED])
    return [title for title, body in sections(previous) if body and not re.search(known, title, re.IGNORECASE)]


def kept_sections(previous):
    """Keep the hand-written sections when REVIEW.md is rebuilt."""
    kept = dict(KEPT)
    for heading in KEPT:
        kept[heading] = section_body(previous, heading) or KEPT[heading]
    return kept


def read_incidents(path, days=None, today=None):
    """incidents.jsonl: one JSON object per rollback or incident, written by post-deploy-watch.

    With days, records older than that are left out, so their paths stop counting as risky.
    """
    if not path or not Path(path).is_file():
        return []
    cutoff = (today or datetime.now(timezone.utc).date()) - timedelta(days=days) if days is not None else None
    records = []
    for line in Path(path).read_text(encoding="utf-8").splitlines():
        if line.strip():
            record = json.loads(line)
            if not isinstance(record.get("paths"), list):
                raise ValueError("Each incident needs a paths list.")
            try:
                old = cutoff is not None and datetime.fromisoformat(str(record.get("date"))[:10]).date() < cutoff
            except ValueError:
                old = False
            if not old:
                records.append(record)
    return records


def read_reverts(repo_dir, days):
    """Revert commits on the current branch and the files of the commits they reverted."""
    if not repo_dir:
        return []
    log = kit.git(repo_dir, "log", f"--since={days}.days", "--format=%H%x00%cs%x00%s%x00%b%x1e").decode("utf-8", "replace")
    reverts = []
    for entry in log.split("\x1e"):
        if not entry.strip():
            continue
        sha, day, subject, body = entry.strip("\n").split("\x00", 3)
        target = re.search(r"This reverts commit ([0-9a-f]{7,40})", body)
        if not subject.startswith("Revert") or not target:
            continue
        try:  # against the first parent, so a reverted merge commit lists the files it brought in
            names = kit.git(repo_dir, "diff", "--name-only", f"{target.group(1)}^1", target.group(1))
        except subprocess.CalledProcessError:
            try:
                names = kit.git(repo_dir, "show", "--name-only", "--format=", target.group(1))
            except subprocess.CalledProcessError:
                continue
        paths = [name for name in names.decode("utf-8", "replace").splitlines() if name]
        reverts.append({"sha": sha, "date": day, "reverted": target.group(1), "subject": subject, "paths": paths})
    return reverts


FIX_SUBJECT = re.compile(r"\b(?:hot)?fix(?:e[sd])?\b|\bbug\b|\bregression\b|버그|오류|장애|회귀|고침", re.IGNORECASE)


def read_fix_forwards(repo_dir, days, within=30):
    """Commits that look like they repaired a recent change: candidates for a person to confirm.

    A change whose title says fix counts when git blame shows that lines it replaced had been written at
    most `within` days before. Only the first-parent history is read, so a fix made inside a PR before its
    merge does not count. Docs, tests and files left out of the review are not looked at.
    """
    log = kit.git(repo_dir, "log", "--first-parent", f"--since={days}.days",
                  "--format=%H%x00%ct%x00%cs%x00%s%x00%b%x1e")
    found = []
    for entry in log.decode("utf-8", "replace").split("\x1e"):
        if not entry.strip():
            continue
        sha, stamp, day, subject, body = entry.strip("\n").split("\x00", 4)
        if subject.startswith("Merge pull request"):   # GitHub puts the PR title in the body
            subject = next((line for line in body.splitlines() if line.strip()), subject)
        if not FIX_SUBJECT.search(subject) or subject.startswith("Revert"):
            continue
        try:
            names = kit.git(repo_dir, "diff", "--name-only", "--diff-filter=M", "-z", f"{sha}^", sha)
        except subprocess.CalledProcessError:   # the first commit, or the edge of a shallow clone
            continue
        paths, causes = [], {}
        for path in filter(None, names.decode("utf-8", "replace").split("\0")):
            if kit.skipped(path) or kit.presentation_or_tests(path.lower()):
                continue
            patch = kit.git(repo_dir, "diff", "-U0", f"{sha}^", sha, "--", path).decode("utf-8", "replace")
            ranges = [f"-L{start},+{count or 1}" for start, count
                      in re.findall(r"(?m)^@@ -(\d+)(?:,(\d+))? ", patch) if count != "0"]
            if not ranges:
                continue
            blame = kit.git(repo_dir, "blame", "--porcelain", *ranges, f"{sha}^", "--", path)
            for block in re.split(r"(?m)^(?=[0-9a-f]{40} )", blame.decode("utf-8", "replace")):
                written = re.search(r"(?m)^committer-time (\d+)$", block)
                if not written or re.search(r"(?m)^boundary$", block):
                    continue
                if 0 <= int(stamp) - int(written.group(1)) <= within * 86_400:
                    causes[block[:40]] = re.search(r"(?m)^summary (.*)$", block).group(1)
                    paths.append(path)
        if causes:
            found.append({"kind": "fix_forward", "sha": sha, "date": day, "subject": subject,
                          "paths": list(dict.fromkeys(paths)),
                          "repaired": [{"sha": cause, "subject": text} for cause, text in causes.items()]})
    return found


def review_text(previous=""):
    """REVIEW.md: the KEPT sections only. Hand-written content is kept; older generated sections are dropped."""
    kept = kept_sections(previous)
    return "\n".join([
        "# REVIEW.md", "",
        "이 저장소의 PR을 리뷰할 때 지킬 규칙이에요. 리뷰 에이전트는 기본 브랜치의 이 파일을 읽고, "
        "규칙을 쓴 지적에 `[R-01]`처럼 ID를 붙여요. 코드를 봐도 알 수 없는 것만 짧게 적어요.",
        "Review rules for this repository. The review agent reads this file from the default branch "
        "and tags findings with rule IDs such as `[R-01]`.", "",
        "\n\n".join(f"{heading}\n\n{body}" for heading, body in kept.items()),
    ]) + "\n"


def history_text(prs, source, incidents=(), reverts=(), config=None):
    """history.md: risky paths, recent PRs and incidents. The risk score reads the risky paths."""
    scored = [(kit.score(pr["files"], config), pr) for pr in prs]
    scored.sort(key=lambda item: (-item[0]["score"], item[1]["number"]))
    hurt = {}
    for record in incidents:
        for path in record["paths"]:
            hurt.setdefault(path, []).append(f"장애 {str(record.get('date', ''))[:10]}".strip())
    for revert in reverts:
        for path in revert["paths"]:
            hurt.setdefault(path, []).append(f"revert {revert['reverted'][:7]} {revert.get('date', '')}".strip())
    risky = {}
    for risk, pr in scored:
        if risk["grade"] != "low":
            signal = kit.SIGNALS[kit.RISK_SIGNALS[risk["grade"]]].split()[0]
            for file in pr["files"]:
                entry = risky.setdefault(file["filename"], [risk["score"], signal, []])
                entry[2].append(f"#{pr['number']}")
    risky_lines = [f"- `{path}` · {', '.join(dict.fromkeys(refs))}" for path, refs in sorted(hurt.items())
                   if "`" not in path]
    risky_lines += [f"- `{path}` · {signal} {points} · {', '.join(numbers)}"
                    for path, (points, signal, numbers) in risky.items()
                    if path not in hurt and "`" not in path]
    rows = []
    for risk, pr in scored:
        signal = kit.SIGNALS[kit.RISK_SIGNALS[risk["grade"]]].split()[0]
        description = next((line for line in (pr.get("body") or "").splitlines() if line.strip()), "")
        paths = ", ".join(kit.safe_md(file["filename"]) for file in pr["files"]) or "—"
        rows.append(f"| #{pr['number']} {kit.safe_md(pr['title'])} | {pr['state']} | {signal} {risk['score']} "
                    f"| {paths} | {kit.safe_md(description or pr['title'])} |")
    trouble = [f"| {kit.safe_md(str(r.get('date', '')))} | {kit.safe_md(str(r.get('symptom', '')))} "
               f"| {kit.safe_md(str(r.get('action', '')))} | {kit.safe_md(str(r.get('missed_by', '')))} |"
               for r in incidents]
    trouble += [f"| {r.get('date', '—')} | {kit.safe_md(r['subject'])} | revert | — |" for r in reverts]
    lines = [
        "# PR 이력 / PR history", "",
        "스크립트가 만드는 파일이에요. 손으로 고치지 않아요. 리뷰 에이전트는 이 파일을 읽지 않고, "
        "위험 점수 계산이 위험 경로 칸을 읽어요.",
        "Generated. The review agent does not read this file; the risk score reads the risky paths.", "",
        RISKY, "",
        "장애나 revert가 있었던 경로는 그 날짜부터 정해진 기간 동안 HIGH로 봐요. / "
        "Paths with an incident or revert score HIGH for a set period after its date.", "",
        *(risky_lines or ["- 최근 PR에 MEDIUM 이상 경로 없음 / None"]),
        "", HISTORY, "",
        "| PR | 상태 / State | 위험 / Risk | 바뀐 곳 / Files | 의도 / Intent |",
        "| --- | --- | --- | --- | --- |", *rows,
    ]
    if trouble:
        lines += ["", "| 날짜 / Date | 증상 / Symptom | 조치 / Action | 잡았어야 할 단계 / Missed by |",
                  "| --- | --- | --- | --- |", *trouble]
    lines += ["", "## 근거 / Source", "",
              f"PR {len(prs)}건, 장애 기록 {len(incidents)}건, revert {len(reverts)}건 · {source}"]
    return "\n".join(lines) + "\n"


def read_recent(repo, days):
    root = kit.pull_path(repo, 1).rsplit("/", 1)[0]
    cutoff = datetime.now(timezone.utc) - timedelta(days=days)
    numbers = {entry["number"] for entry in kit.gh(root + "?state=open&per_page=100", paginate=True)}
    page = 1
    while True:
        closed = kit.gh(root + f"?state=closed&sort=updated&direction=desc&per_page=100&page={page}")
        recent = [entry for entry in closed if datetime.fromisoformat(entry["updated_at"]) >= cutoff]
        numbers.update(entry["number"] for entry in recent)
        if len(closed) < 100 or len(recent) != len(closed):
            break
        page += 1
    result = []
    for number in sorted(numbers):
        endpoint = kit.pull_path(repo, number)
        pr = kit.gh(endpoint)
        pr["files"] = kit.read_files(endpoint, pr)
        result.append(pr)
    return result


def human_feedback(repo, days):
    """What people said on recent PRs: candidates for new rules, and AI findings they disagreed with.

    kind is inline (a person's comment on a line), reply_to_bot (a person answering a review-bot
    finding), thumbs_down (a review-bot finding people reacted to with 👎), review (the text of a
    person's review) or conversation (a comment on the PR itself).
    """
    found = []

    def short(text):
        return " ".join((text or "").split())[:500]

    for pr in read_recent(repo, days):
        endpoint = kit.pull_path(repo, pr["number"])
        inline = kit.gh(endpoint + "/comments?per_page=100", paginate=True)
        bots = {item.get("id") for item in inline if (item.get("user") or {}).get("type") == "Bot"}
        for comment in inline:
            user = comment.get("user") or {}
            entry = {"pr": pr["number"], "path": comment.get("path"), "line": comment.get("line"),
                     "author": user.get("login"), "body": short(comment.get("body"))}
            if user.get("type") == "Bot":
                if (comment.get("reactions") or {}).get("-1"):
                    found.append({**entry, "kind": "thumbs_down", "reply_to_bot": False})
            elif entry["body"]:
                answered = comment.get("in_reply_to_id") in bots
                found.append({**entry, "kind": "reply_to_bot" if answered else "inline", "reply_to_bot": answered})
        others = [("review", endpoint + "/reviews?per_page=100"),
                  ("conversation", endpoint.replace("/pulls/", "/issues/") + "/comments?per_page=100")]
        for kind, source in others:
            for item in kit.gh(source, paginate=True):
                user = item.get("user") or {}
                if user.get("type") != "Bot" and short(item.get("body")):
                    found.append({"pr": pr["number"], "path": None, "line": None, "author": user.get("login"),
                                  "body": short(item["body"]), "kind": kind, "reply_to_bot": False})
    return found


def finding_outcomes(repo, days):
    """How the review bot's findings on PRs merged in the last days ended.

    A finding counts as addressed when the code under it changed before the merge (GitHub marks the
    thread outdated), and as disputed when someone reacted with 👎. This is the resolution rate that
    Anthropic and Cursor tune their reviewers on; a change to the line for another reason also counts,
    so it reads a little high.
    """
    root = kit.pull_path(repo, 1).rsplit("/", 1)[0]
    cutoff = datetime.now(timezone.utc) - timedelta(days=days)
    counts = {level: {"total": 0, "addressed": 0, "disputed": 0} for level in kit.SEVERITIES}
    page = 1
    while True:
        closed = kit.gh(root + f"?state=closed&sort=updated&direction=desc&per_page=100&page={page}")
        recent = [entry for entry in closed if datetime.fromisoformat(entry["updated_at"]) >= cutoff]
        for entry in recent:
            if not entry.get("merged_at") or datetime.fromisoformat(entry["merged_at"]) < cutoff:
                continue
            node = kit.graphql(repo, entry["number"], "reviewThreads(first:100){nodes{isOutdated comments(first:1)"
                               "{nodes{body reactionGroups{content reactors{totalCount}}}}}}")
            for thread in node["reviewThreads"]["nodes"]:
                first = (thread["comments"]["nodes"] or [{}])[0]
                level = next((key for key, label in kit.SEVERITIES.items() if label in (first.get("body") or "")),
                             None)
                if level is None:   # a person's comment, not a finding
                    continue
                counts[level]["total"] += 1
                counts[level]["addressed"] += bool(thread["isOutdated"])
                counts[level]["disputed"] += any(group["content"] == "THUMBS_DOWN" and group["reactors"]["totalCount"]
                                                 for group in first.get("reactionGroups") or [])
        if len(closed) < 100 or len(recent) != len(closed):
            break
        page += 1
    return counts


def parse_rules(text):
    body = section_body(text, RULES)
    rules = []
    for line in (body or "").splitlines():
        match = RULE_LINE.match(line.strip())
        if match:
            fields = [field.strip() for field in match.group(2).split(" · ")]
            paths = [path.removeprefix("./").rstrip("/") for path in re.findall(r"`([^`]+)`", fields[0])]
            rules.append({"id": match.group(1), "path": paths[0] if paths else "", "paths": paths,
                          "what": " · ".join(fields[1:] if paths else fields), "text": match.group(2), "line": line})
    return rules


def condense(text, exists, cited=None):
    """Size against the 20 KB the reviewer reads, and rules that look ready to drop or merge."""
    size = len(text.encode())
    rules = parse_rules(text)
    candidates = []
    for index, rule in enumerate(rules):
        literal = [path.split("*", 1)[0].rstrip("/") for path in rule["paths"]]
        if literal and not any(not part or exists(part) for part in literal):
            candidates.append((rule["id"], "가리키는 경로가 없어졌어요 / path no longer exists"))
        if cited is not None and cited.get(rule["id"], 0) == 0:
            candidates.append((rule["id"], "조사 기간에 한 번도 인용되지 않았어요 / never cited in the period"))
        for other in rules[:index]:
            if SequenceMatcher(None, rule["what"], other["what"]).ratio() >= 0.8:
                candidates.append((rule["id"], f"{other['id']}와 내용이 거의 같아요. 합칠 수 있는지 보세요 / "
                                               f"says nearly the same as {other['id']}"))
                break
    return {"bytes": size, "limit": kit.MAX_RULES_BYTES, "over": size > kit.MAX_RULES_BYTES,
            "near": size > kit.MAX_RULES_BYTES * 0.8, "soft": size > SOFT_BYTES,
            "rules": len(rules), "candidates": candidates}


def citations(repo, days):
    """How many review-bot comments on recent PRs cited each rule.

    The kit posts a hidden `<!-- pr-review-rule: R-01 -->` mark with each finding. Older comments
    only have the visible tag, which is escaped as `\\[R-01\\]`, so that form is read too.
    """
    counts = {}
    for pr in read_recent(repo, days):
        endpoint = kit.pull_path(repo, pr["number"])
        for comment in kit.gh(endpoint + "/comments?per_page=100", paginate=True):
            if (comment.get("user") or {}).get("type") != "Bot":
                continue
            body = comment.get("body") or ""
            cited = set(re.findall(r"<!-- pr-review-rule: (R-\d+) -->", body))
            cited |= set(re.findall(r"\\?\[(R-\d+)\\?\]", body))
            for rule in cited:
                counts[rule] = counts.get(rule, 0) + 1
    return counts


def judge_case(case, review):
    """A bad case passes when the review blocks it; a clean case passes when nothing blocks."""
    blocking = [c for c in review.get("comments", []) if c.get("severity") == "blocking"]
    blocked = bool(blocking or review.get("unanchored_blockers") or review.get("irreversible", {}).get("flag"))
    expect = case["expect"]
    if expect.get("clean"):
        return not blocked, "헛지적 없음" if not blocked else "문제없는 PR을 막았어요"
    wanted = expect.get("blocking_path")
    if wanted and not any(c["path"] == wanted for c in blocking):
        return False, f"{wanted}의 문제를 막지 못했어요"
    return blocked, "문제를 막았어요" if blocked else "문제를 놓쳤어요"


def run_eval(folder, review_dir=None, rules=None, config=None, env=None):
    results = []
    for path in sorted(Path(folder).glob("*.json")):
        if path.name.endswith(".review.json"):
            continue
        case = json.loads(path.read_text(encoding="utf-8"))
        name = case.get("name") or path.stem
        try:
            if review_dir:
                raw = json.loads((Path(review_dir) / f"{path.stem}.review.json").read_text(encoding="utf-8"))
                review = kit.validate_review(raw, case["pr"]["files"], allow_legacy=True)
            else:  # the same 20 KB cut as a real review, so an oversized REVIEW.md is tested as it runs
                _, review = kit.model_review(case["pr"], kit.fit_rules(rules)[0], config or kit.DEFAULTS,
                                             env or os.environ)
            passed, note = judge_case(case, review)
        except (OSError, ValueError, KeyError, TypeError) as error:
            passed, note = False, f"리뷰를 얻지 못했어요: {error}"
        results.append((name, passed, note))
    return results


def revert_ratio(repo_dir, days):
    since = f"--since={days}.days"
    total = len(kit.git(repo_dir, "log", "--first-parent", since, "--format=%H").split())
    return len(read_reverts(repo_dir, days)), total


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest="action", required=True)
    build = actions.add_parser("build", help="write REVIEW.md (how to review) and history.md (PRs, reverts, incidents)")
    inputs = build.add_mutually_exclusive_group(required=True)
    inputs.add_argument("--repo", help="GitHub owner/repo; read-only")
    inputs.add_argument("--local-json", nargs="+", type=Path, help="saved PR snapshots")
    build.add_argument("--days", type=int, default=30)
    build.add_argument("--git", type=Path, help="local checkout to read revert commits from")
    build.add_argument("--incidents", type=Path, help="incidents.jsonl written by post-deploy-watch")
    build.add_argument("--incident-days", type=int,
                       help="how far back reverts and incidents are read (default: incident_days in "
                            ".github/pr-review/config.json next to --out, else 90)")
    build.add_argument("--force", action="store_true",
                       help="rebuild even when it drops hand-written sections of the existing REVIEW.md")
    build.add_argument("--out", type=Path, default=Path("REVIEW.md"))
    build.add_argument("--history", type=Path, help="history file (default: .github/pr-review/history.md next to --out)")
    feedback = actions.add_parser("feedback", help="list human review comments as rule candidates")
    feedback.add_argument("--repo", required=True)
    feedback.add_argument("--days", type=int, default=14)
    outcomes = actions.add_parser("outcomes", help="list reverts and likely fix-forwards as rule and eval candidates")
    outcomes.add_argument("--git", type=Path, required=True, help="local checkout with its full history")
    outcomes.add_argument("--days", type=int, default=365)
    outcomes.add_argument("--within", type=int, default=30,
                          help="a fix counts when it replaced lines written at most this many days before")
    squeeze = actions.add_parser("condense", help="report size and rules that could be dropped")
    squeeze.add_argument("file", type=Path)
    squeeze.add_argument("--root", type=Path, default=Path("."), help="repository root for path checks")
    squeeze.add_argument("--repo", help="count rule citations in recent PR reviews (needs gh)")
    squeeze.add_argument("--days", type=int, default=60)
    check = actions.add_parser("eval", help="run saved cases through the reviewer")
    check.add_argument("folder", type=Path)
    check.add_argument("--review-dir", type=Path, help="score saved <case>.review.json files instead of calling a model")
    check.add_argument("--rules", type=Path, help="REVIEW.md to give the reviewer")
    metrics = actions.add_parser("metrics", help="revert ratio on the current branch, and with --repo how "
                                 "the review bot's findings ended")
    metrics.add_argument("--repo", help="OWNER/REPO: also count findings on merged PRs that were fixed or disputed")
    metrics.add_argument("--git", type=Path, default=Path("."))
    metrics.add_argument("--days", type=int, default=30)
    metrics.add_argument("--baseline", type=float, help="usual revert ratio, e.g. 0.02")
    metrics.add_argument("--factor", type=float, default=3.0)
    args = parser.parse_args()
    try:
        if args.action == "build":
            if args.days < 0:
                parser.error("--days must be nonnegative")
            if args.local_json:
                prs = [json.loads(path.read_text(encoding="utf-8")) for path in args.local_json]
                source = "로컬 스냅숏 / local snapshots"
            else:
                prs = read_recent(args.repo, args.days)
                source = f"`{args.repo}` 열린 PR 전체와 최근 {args.days}일 안에 업데이트된 닫힌 PR"
            previous = args.out.read_text(encoding="utf-8") if args.out.is_file() else ""
            if previous.strip() and section_body(previous, RULES) is None and not args.force:
                sys.exit(f"{args.out} has no '## 규칙 / Rules' section, so its content would be replaced by an "
                         "empty template. Put the rules under that heading, or pass --force.")
            lost = foreign_sections(previous)
            if lost and not args.force:
                sys.exit(f"{args.out} has hand-written sections a rebuild would drop: {', '.join(lost)}. "
                         "REVIEW.md holds severity, do-not-report, rules and checks only. Move them, or pass --force.")
            if args.incident_days is None:
                settings = args.out.resolve().parent / ".github/pr-review/config.json"
                args.incident_days = (kit.load_config(settings)["incident_days"] if settings.is_file()
                                      else kit.DEFAULTS["incident_days"])
            content = review_text(previous)
            args.out.write_text(content, encoding="utf-8")
            history = args.history or args.out.resolve().parent / kit.HISTORY_PATH
            history.parent.mkdir(parents=True, exist_ok=True)
            history.write_text(history_text(prs, source, read_incidents(args.incidents, args.incident_days),
                                            read_reverts(args.git, args.incident_days)), encoding="utf-8")
            size = len(content.encode())
            print(f"WRITE {args.out} · {size} bytes / {kit.MAX_RULES_BYTES} · rules {len(parse_rules(content))}")
            print(f"WRITE {history}")
            if size > kit.MAX_RULES_BYTES:
                print("REVIEW.md가 20 KB를 넘어요. 리뷰 에이전트는 앞 20 KB만 읽어요. condense로 줄일 곳을 찾으세요.")
        elif args.action == "feedback":
            print(json.dumps(human_feedback(args.repo, args.days), ensure_ascii=False, indent=2))
        elif args.action == "outcomes":
            if kit.git(args.git, "rev-parse", "--is-shallow-repository").strip() == b"true":
                print("이 클론은 이력이 잘려 있어요. git fetch --unshallow 뒤에 다시 돌리세요. / "
                      "Shallow clone: older changes are missing. Run git fetch --unshallow first.", file=sys.stderr)
            reverts = [{"kind": "revert", **item} for item in read_reverts(args.git, args.days)]
            print(json.dumps(reverts + read_fix_forwards(args.git, args.days, args.within), ensure_ascii=False, indent=2))
        elif args.action == "condense":
            cited = citations(args.repo, args.days) if args.repo else None
            result = condense(args.file.read_text(encoding="utf-8"), lambda p: (args.root / p).exists(), cited)
            state = ("초과: 리뷰 에이전트가 뒤쪽을 읽지 못해요" if result["over"] else "상한에 가까움" if result["near"]
                     else f"응축을 검토할 크기({SOFT_BYTES // 1000} KB 초과)" if result["soft"] else "여유 있음")
            print(f"{result['bytes']} / {result['limit']} bytes · {state} · 규칙 {result['rules']}개")
            for rule, reason in result["candidates"]:
                print(f"- {rule} · {reason}")
            if not result["candidates"]:
                print("삭제 후보 없음 / No candidates")
            if result["over"]:
                sys.exit(3)
        elif args.action == "eval":
            if args.review_dir and args.rules:
                parser.error("--rules has no effect with --review-dir: saved reviews are scored as they are. "
                             "To check a changed REVIEW.md, review the cases again with it first.")
            rules = args.rules.read_text(encoding="utf-8") if args.rules else None
            results = run_eval(args.folder, args.review_dir, rules)
            for name, passed, note in results:
                print(f"{'PASS' if passed else 'FAIL'} {name} · {note}")
            good = sum(passed for _, passed, _ in results)
            print(f"{good}/{len(results)} 통과")
            if good != len(results) or not results:
                sys.exit(1)
        else:
            reverts, total = revert_ratio(args.git, args.days)
            ratio = reverts / total if total else 0.0
            print(f"최근 {args.days}일 · 커밋 {total} · revert {reverts} · 비율 {ratio:.3f}")
            if args.repo:
                counts = finding_outcomes(args.repo, args.days)
                total_findings = sum(item["total"] for item in counts.values())
                fixed = sum(item["addressed"] for item in counts.values())
                print(f"머지된 PR의 리뷰 지적 {total_findings}건 · 코드가 바뀐 지적 {fixed}건"
                      f"({fixed / total_findings:.0%})" if total_findings else "머지된 PR의 리뷰 지적 0건")
                for level, item in counts.items():
                    if item["total"]:
                        print(f"- {kit.SEVERITIES[level]}: {item['total']}건 · 바뀜 {item['addressed']} · 👎 {item['disputed']}")
            if args.baseline is not None and ratio > args.baseline * args.factor:
                print(f"revert 비율이 기준선 {args.baseline:.3f}의 {args.factor:g}배를 넘었어요. "
                      "저장소 변수 PR_REVIEW_AUTO_MERGE=off 로 자동 머지를 끄고 원인을 확인하세요.")
                sys.exit(3)
    except subprocess.CalledProcessError as error:
        sys.exit(f"{error.cmd[0]} 명령이 실패했어요 (exit {error.returncode}). 저장소 경로와 gh 로그인 상태를 확인하세요.")
    except (ValueError, json.JSONDecodeError) as error:
        sys.exit(str(error))
    except OSError as error:
        sys.exit(f"파일을 읽거나 쓰지 못했어요: {error.filename}")


if __name__ == "__main__":
    main()
