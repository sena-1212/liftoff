"""Preview or install the PR review kit into a local Git checkout.

Python 3.11+, standard library only. Based on pr-review-lite's setup.py (MIT).
"""
import argparse
import json
from pathlib import Path
import re
import subprocess
import sys

KIT = Path(__file__).resolve().parent / "kit"
FILES = {
    ".github/pr-review/review.py": "review.py",
    ".github/pr-review/learn.py": "learn.py",
    ".github/pr-review/hook_pre_pr.py": "hook_pre_pr.py",
    ".github/pr-review/config.json": None,          # built from the chosen options
    ".github/workflows/pr-review.yml": "pr-review.yml",
    ".github/pull_request_template.md": "pull_request_template.md",
}
OPTIONAL = {".github/pull_request_template.md"}      # an existing one is kept, not an error
# With auto-merge on, the job may merge: it needs write access and time to wait for CI.
AUTO_MERGE = (
    ("  contents: read\n", "  contents: write\n"),
    ("    timeout-minutes: 15\n", "    timeout-minutes: 30\n"),
    (" --post\n", " --post --merge-if-ready --wait-ci 20\n"),
)
# Hooks run in the session's current directory, so the script is named from the project root. A
# missing script must not block: python exits 2 when it cannot open a file, and exit 2 blocks the call.
HOOK_FILE = '"${CLAUDE_PROJECT_DIR}"/.github/pr-review/hook_pre_pr.py'
HOOK = {"hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [
    {"type": "command", "command": f"[ -f {HOOK_FILE} ] || exit 0; python3 -I {HOOK_FILE}"}]}]}}


def workflow(auto_merge):
    text = (KIT / "pr-review.yml").read_text(encoding="utf-8")
    if auto_merge != "off":
        for old, new in AUTO_MERGE:
            if text.count(old) != 1:
                raise ValueError(f"Unexpected workflow template near {old.strip()!r}")
            text = text.replace(old, new)
    return text.encode()


USES = re.compile(r"^(\s*-?\s*uses:\s*)(([^@\s]+)@.*)$", re.M)


def keep_action_pins(new, old):
    """With --update, an action the repository already pins keeps its version: Dependabot may have bumped it."""
    pinned = {match.group(3): match.group(2) for match in USES.finditer(old)}
    return USES.sub(lambda match: match.group(1) + pinned.get(match.group(3), match.group(2)), new)


def config_bytes(args, existing=None):
    """config.json for a new install, or with --update the existing one with only the given options changed."""
    config = {"auto_merge": "off", "provider": "auto", "model": "", "openai_model": "", "anthropic_model": "",
              "language": "Korean", "sensitive_paths": [],
              "max_rounds": 3, "incident_days": 30, "split_lines": 200, "split_files": 10,
              "max_model_kb": 100, "max_output_tokens": 16000, "model_timeout_sec": 180,
              "verify_blocking": True}
    if existing:
        loaded = json.loads(existing)
        if not isinstance(loaded, dict):
            raise ValueError("The existing config.json does not hold a JSON object.")
        config.update(loaded)
    given = {"auto_merge": args.auto_merge, "provider": args.provider, "model": args.model,
             "openai_model": args.openai_model, "anthropic_model": args.anthropic_model,
             "language": args.language, "sensitive_paths": args.sensitive}
    config.update({key: value for key, value in given.items() if value is not None})
    return (json.dumps(config, ensure_ascii=False, indent=2) + "\n").encode()


def sensitive_report(root, globs):
    """Lines that show what is always HIGH in this checkout: folders and files the built-in list
    matches, and how many files each --sensitive glob matches (a glob that matches nothing is flagged)."""
    sys.path.insert(0, str(KIT))
    import review as kit
    listed = subprocess.run(["git", "-C", str(root), "ls-files", "-z", "--cached", "--others", "--exclude-standard"],
                            check=False, capture_output=True)
    files = [name for name in listed.stdout.decode("utf-8", "replace").split("\0") if name]
    groups = {}
    for name in files:
        low = name.lower()
        if kit.presentation_or_tests(low) or not kit.sensitive(low):
            continue
        parts, key = name.split("/"), name
        for depth in range(1, len(parts)):
            prefix = "/".join(parts[:depth]).lower()
            if kit.SENSITIVE.search(prefix) or (prefix + "/").startswith(kit.SENSITIVE_FOLDERS):
                key = "/".join(parts[:depth]) + "/"
                break
        groups[key] = groups.get(key, 0) + 1
    shown = [f"{key} ({count})" if key.endswith("/") else key for key, count in sorted(groups.items())]
    more = f", +{len(shown) - 20} more" if len(shown) > 20 else ""
    lines = [f"Sensitive paths (always HIGH), checked against {len(files)} file(s) in this checkout:",
             "  built in: " + (", ".join(shown[:20]) + more if shown else "none found")]
    for glob in globs:
        regex = kit.glob_regex(glob)
        hits = [name for name in files if regex.match(name)]
        lines.append(f"  --sensitive {glob!r}: {len(hits)} file(s)"
                     + (f", e.g. {hits[0]}" if hits else " (matches nothing in this checkout; check the glob)"))
    return lines


def has_pr_checks(root):
    """True when a workflow other than the ones this kit installs runs on pull requests."""
    own = {Path(relative).name for relative in FILES if relative.startswith(".github/workflows/")}
    folder = root / ".github/workflows"
    files = [path for pattern in ("*.yml", "*.yaml") for path in folder.glob(pattern)] if folder.is_dir() else []
    return any("pull_request" in path.read_text(encoding="utf-8", errors="replace")
               for path in files if path.name not in own)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("target", type=Path, help="root of the Git checkout to install into")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--dry-run", action="store_true", help="preview (default)")
    mode.add_argument("--apply", action="store_true", help="write only the listed files")
    parser.add_argument("--update", action="store_true",
                        help="replace the kit files and workflow of an earlier install, and change only the "
                             "given options in its config.json (use it to raise --auto-merge later)")
    parser.add_argument("--auto-merge", choices=("off", "low", "medium"),
                        help="highest risk grade merged without a person once CI passes and the review is not red")
    parser.add_argument("--provider", choices=("auto", "openai", "anthropic"),
                        help="review model vendor (default auto: the one that did not write the PR)")
    parser.add_argument("--model", help="model name when --provider names one vendor")
    parser.add_argument("--openai-model", help="OpenAI model name (a default is used without one)")
    parser.add_argument("--anthropic-model", help="Anthropic model name; Anthropic is not used without one")
    parser.add_argument("--language", help="language of the review text (default Korean)")
    parser.add_argument("--sensitive", action="append", metavar="GLOB",
                        help="path glob that is always HIGH in this repository (repeatable)")
    args = parser.parse_args()
    if args.apply and not args.auto_merge and not args.update:
        parser.error("Choose --auto-merge off, low or medium. Ask the repository owner; do not pick it for them.")
    root = args.target.resolve()
    if not root.is_dir():
        parser.error("Target directory does not exist. Pass a local checkout path or run git init <target> first.")
    try:
        checked = subprocess.run(["git", "-C", str(root), "rev-parse", "--show-toplevel"],
                                 check=False, capture_output=True, text=True)
    except FileNotFoundError:
        parser.error("Git was not found. Install Git and add it to PATH.")
    if checked.returncode or Path(checked.stdout.strip()).resolve() != root:
        parser.error("Pass the repository root. For a new directory, run git init <target> first.")
    pending, replaced = {}, set()
    settings = root / ".github/pr-review/config.json"
    old_config = settings.read_bytes() if args.update and settings.is_file() else None
    try:
        new_config = config_bytes(args, old_config)
    except ValueError as error:
        parser.error(str(error))
    level = json.loads(new_config)["auto_merge"]
    for relative, source in FILES.items():
        dest = root / relative
        if source is None:
            content = new_config
        elif source.endswith(".yml"):
            content = workflow(level)
            if args.update and dest.is_file() and not dest.is_symlink():
                content = keep_action_pins(content.decode(), dest.read_text(encoding="utf-8")).encode()
        else:
            content = (KIT / source).read_bytes()
        if dest.resolve() != dest or dest.is_symlink():
            parser.error(f"Refusing symlink in destination: {relative}")
        if any(parent.exists() and not parent.is_dir() for parent in (dest.parent, dest.parent.parent)):
            parser.error(f"Expected a directory for {relative}")
        if dest.exists() and (not dest.is_file() or dest.read_bytes() != content):
            if relative in OPTIONAL:
                print(f"KEEP  {relative} (existing file left as it is)")
                continue
            if not (args.update and dest.is_file()):
                parser.error(f"Destination already differs: {relative}. Compare it with the kit, or pass "
                             "--update to replace an earlier install.")
            replaced.add(dest)
        if not dest.exists() or dest in replaced:
            pending[dest] = content
        print(f"{'UPDATE' if dest in replaced else 'WRITE' if dest in pending else 'KEEP '} {relative}")
    if args.apply:
        created = []
        try:
            for dest, content in pending.items():
                dest.parent.mkdir(parents=True, exist_ok=True)
                if dest in replaced:
                    dest.write_bytes(content)
                    continue
                with dest.open("xb") as file:
                    created.append(dest)
                    file.write(content)
        except OSError:
            for dest in created:
                dest.unlink(missing_ok=True)
            sys.exit("Setup could not write the files.")
    print("Mode:", "apply" if args.apply else "dry-run")
    print("Auto-merge:", {"off": "off (review and labels only)",
                          "low": "LOW only", "medium": "LOW and MEDIUM"}[level])
    if level != "off" and not has_pr_checks(root):
        print("Warning: no workflow in .github/workflows runs on pull_request. Auto-merge needs at least one "
              "successful check on the PR; without one every PR waits for a person. Add a CI workflow, or "
              "ignore this if another CI service reports checks on PRs.")
    if not (root / "REVIEW.md").is_file():
        print("Note: no REVIEW.md at the repository root. Reviews run without this repository's own rules. "
              "Create it with the review-md skill.")
    print("Provider:", json.loads(new_config)["provider"])
    print("\n".join(sensitive_report(root, json.loads(new_config)["sensitive_paths"])))
    print("Secrets (set by the owner): PR_REVIEW_OPENAI_API_KEY and/or PR_REVIEW_ANTHROPIC_API_KEY")
    print("Variables: PR_REVIEW_OPENAI_MODEL, PR_REVIEW_ANTHROPIC_MODEL (or PR_REVIEW_MODEL with one vendor), "
          "PR_REVIEW_LANGUAGE, PR_REVIEW_AUTO_MERGE=off (no auto-merge in runs that start after it is set)")
    print("Local hook: merge this into .claude/settings.json to require a local review before `gh pr create`:")
    print(json.dumps(HOOK, indent=2))


if __name__ == "__main__":
    main()
