"""Watch a deployment and roll it back when a check stays bad.

Python 3.11+, standard library only. Not tied to a deployment platform:
the checks and the rollback command come from watch.json.
"""
import argparse
from datetime import datetime, timezone
from http.client import HTTPException
import json
import math
from pathlib import Path
import subprocess
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen

MODES = ("auto", "approve")
# confirm 3: the same default as a Kubernetes probe's failureThreshold.
DEFAULTS = {"interval_sec": 30, "duration_min": 10, "confirm": 3,
            "rollback_command": "", "rollback_mode": "auto", "rollback_timeout_sec": 600}
EXIT = {"healthy": 0, "rolled_back": 10, "needs_approval": 11, "uncertain": 12}


def load_config(path):
    config = {**DEFAULTS, **json.loads(Path(path).read_text(encoding="utf-8"))}
    checks = config.get("checks")
    if not isinstance(checks, list) or not checks:
        raise ValueError("watch.json needs a non-empty checks list.")
    for check in checks:
        if not check.get("name") or ("url" in check) == ("command" in check):
            raise ValueError("Each check needs a name and exactly one of url or command.")
        if "command" in check and not isinstance(check.get("max"), (int, float)):
            raise ValueError(f"Check {check['name']!r} needs max: the largest value that is still healthy.")
    if config["rollback_mode"] not in MODES:
        raise ValueError("rollback_mode must be auto or approve.")
    if config["confirm"] < 1 or config["interval_sec"] < 0 or config["duration_min"] <= 0:
        raise ValueError("confirm must be at least 1, and the interval and duration must be positive.")
    rounds = int(config["duration_min"] * 60 // config["interval_sec"]) + 1 if config["interval_sec"] else None
    if rounds is not None and config["confirm"] > rounds:
        raise ValueError(f"confirm is {config['confirm']} but the watch only has time for {rounds} round(s): "
                         "it could never confirm a break. Lengthen duration_min or shorten interval_sec.")
    return config


def probe(check):
    """Run one check.

    A url gives {"status", "latency_ms"}, or {"down"} when it does not answer at all: a service that
    refuses connections or times out is broken, not unreadable. A command gives {"value"}, or
    {"error"} when it fails or prints no number, because then the signal itself could not be read.
    """
    if "url" in check:
        started = time.monotonic()
        try:
            with urlopen(Request(check["url"], method="GET"), timeout=check.get("timeout_sec", 10)) as response:
                status = response.status
        except HTTPError as error:
            status = error.code
        except (URLError, TimeoutError, HTTPException, OSError) as error:
            return {"down": type(error).__name__}
        except ValueError as error:  # a malformed url is a config problem, not an outage
            return {"error": type(error).__name__}
        return {"status": status, "latency_ms": round((time.monotonic() - started) * 1000)}
    try:
        done = subprocess.run(check["command"], shell=True, capture_output=True, text=True,
                              timeout=check.get("timeout_sec", 30))
        if done.returncode:
            return {"error": f"command exited {done.returncode}"}
        value = float(done.stdout.strip().splitlines()[-1])
        return {"value": value} if math.isfinite(value) else {"error": "not a finite number"}
    except (subprocess.TimeoutExpired, OSError, ValueError, IndexError) as error:
        return {"error": type(error).__name__}


def judge(check, result):
    """Compare one result with the limits written in watch.json. Returns (state, reason)."""
    if "error" in result:
        return "unknown", f"신호를 읽지 못함({result['error']})"
    if "down" in result:
        return "bad", f"응답 없음({result['down']})"
    if "status" in result:
        expected = check.get("expect_status", 200)
        if result["status"] != expected:
            return "bad", f"상태 코드 {result['status']} (기대 {expected})"
        limit = check.get("max_latency_ms")
        if limit and result["latency_ms"] > limit:
            return "bad", f"응답 {result['latency_ms']}ms (상한 {limit}ms)"
        return "ok", ""
    if not math.isfinite(result["value"]):
        return "unknown", "신호를 읽지 못함(숫자가 아님)"
    if result["value"] > check["max"]:
        return "bad", f"값 {result['value']:g} (상한 {check['max']:g})"
    return "ok", ""


def take_baseline(config, run=probe):
    baseline = {}
    for check in config["checks"]:
        result = run(check)
        state, reason = judge(check, result)
        baseline[check["name"]] = {**result, "state": state, "reason": reason}
    return baseline


def watch(config, baseline, run=probe, sleep=time.sleep, clock=time.monotonic):
    """Probe until the duration ends or one check is bad `confirm` times in a row.

    Only an ok reading ends a run of bad ones; an unreadable reading in between does not. The
    watch is healthy only when every check ended on an ok reading, so a service that was fine at
    first and then stopped answering is never reported healthy.
    A check that was already bad or unreadable at baseline is reported but never triggers:
    the watch alerts on what the deploy broke, not on what was broken before it.
    """
    checks = config["checks"]
    skipped = {c["name"] for c in checks if (baseline.get(c["name"]) or {}).get("state") in {"bad", "unknown"}}
    streak = {c["name"]: 0 for c in checks}
    last = {}
    rounds, deadline = 0, clock() + config["duration_min"] * 60
    alerts = []
    while True:
        rounds += 1
        for check in checks:
            name = check["name"]
            state, reason = judge(check, run(check))
            if name in skipped:
                continue
            last[name] = state
            if state == "bad":
                streak[name] += 1
                if streak[name] >= config["confirm"]:
                    alerts.append({"check": name, "reason": reason, "rounds": rounds})
            elif state == "ok":
                streak[name] = 0
        if alerts or clock() >= deadline:
            break
        sleep(config["interval_sec"])
    watched = [c["name"] for c in checks if c["name"] not in skipped]
    if alerts:
        verdict = "broken"
    elif not watched or any(last.get(name) != "ok" for name in watched):
        verdict = "uncertain"
    else:
        verdict = "healthy"
    return {"verdict": verdict, "alerts": alerts, "rounds": rounds, "skipped": sorted(skipped)}


def decide(verdict, mode, has_command):
    """What to do after the watch. A confirmed break is rolled back unless the mode asks for approval."""
    if verdict in {"healthy", "uncertain"}:
        return verdict
    return "rolled_back" if mode == "auto" and has_command else "needs_approval"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest="action", required=True)
    base = actions.add_parser("baseline", help="record the checks before deploying")
    base.add_argument("--config", type=Path, required=True)
    base.add_argument("--out", type=Path, required=True)
    run = actions.add_parser("watch", help="watch after deploying")
    run.add_argument("--config", type=Path, required=True)
    run.add_argument("--baseline", type=Path, help="baseline.json from before the deploy")
    run.add_argument("--sha", required=True, help="deployed commit")
    run.add_argument("--prs", default="", help="comma-separated PR numbers in the deploy")
    run.add_argument("--paths", default="", help="comma-separated changed paths, for the incident record")
    run.add_argument("--execute", action="store_true", help="run the rollback command when the mode is auto")
    run.add_argument("--incidents", type=Path, help="append an incident record to this incidents.jsonl")
    args = parser.parse_args()
    try:
        if args.action == "baseline":
            baseline = take_baseline(load_config(args.config))
            args.out.write_text(json.dumps(baseline, ensure_ascii=False, indent=2), encoding="utf-8")
            for name, item in baseline.items():
                print(f"{name}: {item['state']} {item['reason']}".rstrip())
            return
        config = load_config(args.config)
        baseline = json.loads(args.baseline.read_text(encoding="utf-8")) if args.baseline else {}
        # Read the record's inputs before watching, so a typo cannot lose the record after a rollback.
        prs = [int(number.strip().lstrip("#")) for number in args.prs.split(",") if number.strip()]
        paths = [path.strip() for path in args.paths.split(",") if path.strip()]
        if args.incidents:
            args.incidents.parent.mkdir(parents=True, exist_ok=True)
        outcome = watch(config, baseline)
        action = decide(outcome["verdict"], config["rollback_mode"], bool(config["rollback_command"]))
        executed, failure = None, ""
        if action == "rolled_back":
            if args.execute:
                try:
                    done = subprocess.run(config["rollback_command"], shell=True, capture_output=True, text=True,
                                          timeout=config["rollback_timeout_sec"])
                    executed, failure = done.returncode, (done.stderr or done.stdout or "").strip()[-500:]
                except subprocess.TimeoutExpired:
                    executed, failure = -1, f"timed out after {config['rollback_timeout_sec']}s"
                if executed:
                    action = "needs_approval"
            else:
                action = "needs_approval"
        report = {**outcome, "action": action, "sha": args.sha,
                  "rollback_configured": bool(config["rollback_command"]), "rollback_exit": executed}
        if executed:
            report["rollback_error"] = failure
        print(json.dumps(report, ensure_ascii=False, indent=2))
        if outcome["verdict"] == "broken" and args.incidents:
            done_text = ("rollback" if action == "rolled_back"
                         else f"rollback failed (exit {executed})" if executed else "rollback pending approval")
            record = {
                "date": datetime.now(timezone.utc).strftime("%Y-%m-%d"), "sha": args.sha,
                "prs": prs, "paths": paths,
                "symptom": "; ".join(f"{a['check']}: {a['reason']}" for a in outcome["alerts"]),
                "action": done_text, "missed_by": "",
            }
            with args.incidents.open("a", encoding="utf-8") as file:
                file.write(json.dumps(record, ensure_ascii=False) + "\n")
            if not paths:
                print("경고: --paths가 없어 이 장애는 위험 경로에 반영되지 않아요. incidents.jsonl의 paths를 채워 주세요.",
                      file=sys.stderr)
        sys.exit(EXIT[action])
    except (ValueError, json.JSONDecodeError) as error:
        sys.exit(f"설정이나 입력을 읽지 못했어요: {error}")
    except subprocess.CalledProcessError as error:
        sys.exit(f"{error.cmd[0]} 명령이 실패했어요 (exit {error.returncode}).")
    except OSError as error:
        sys.exit(f"파일을 읽거나 쓰지 못했어요: {error.filename}")


if __name__ == "__main__":
    main()
