"""Entry point of the lab.

  python tools/lab.py up        start the stack and leave it running
  python tools/lab.py down      stop it
  python tools/lab.py opponent  one bot joins the queue of the running stack
  python tools/lab.py test      run the whole suite on a clean stack
  python tools/lab.py faults    run the suite once per planted bug
  python tools/lab.py network   measure the game on networks of falling quality
  python tools/lab.py load      measure how many matches one server holds
  python tools/lab.py k6        load the API and the result queue
"""
import json
import os
import subprocess
import sys
import time
import xml.etree.ElementTree as ET
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from statistics import median

from stack import ROOT, Stack, until

sys.stdout.reconfigure(encoding="utf-8")  # Windows consoles default to cp1252
RESULTS = ROOT / "results"

# Planted bug -> the test that exists to catch it.
FAULTS = {
    "expired_token": "test_bad_tokens_are_refused",
    "ticket_leak": "test_ticket_is_private",
    "open_results": "test_players_cannot_report_results",
    "match_race": "test_crowd_every_player_gets_exactly_one_match",
    "double_count": "test_result_delivered_twice_counts_once",
    "ack_early": "test_database_outage_does_not_lose_the_result",
    "zombie_matches": "test_server_crash_closes_its_matches_and_frees_the_players",
    "speed_hack": "test_nobody_moves_faster_than_the_rules",
    "open_door": "test_game_server_refuses_bad_join_tokens",
    "reconnect_reset": "test_coming_back_keeps_the_score",
    "sigterm_drop": "test_shutdown_waits_for_the_matches",
}


def table(headers, rows):
    out = ["| " + " | ".join(headers) + " |", "|" + "---|" * len(headers)]
    out += ["| " + " | ".join(map(str, r)) + " |" for r in rows]
    return "\n".join(out)


def save(name, headers, rows, raw):
    RESULTS.mkdir(exist_ok=True)
    text = table(headers, rows)
    (RESULTS / f"{name}.md").write_text(text + "\n", encoding="utf-8")
    (RESULTS / f"{name}.json").write_text(json.dumps(raw, indent=1), encoding="utf-8")
    print(text)


def build():
    subprocess.run(["docker", "compose", "build", "--quiet"], cwd=ROOT, check=True)


def suite(slot, fault="", extra=(), part=""):
    """Runs pytest against its own stack. Returns {test: outcome}."""
    label = (fault or "none") + part
    s = Stack(f"coinrush-lab-{label.replace('_', '-')}", slot, fault)
    RESULTS.mkdir(exist_ok=True)
    xml = RESULTS / f"suite-{label}.xml"
    xml.unlink(missing_ok=True)
    s.down()
    try:
        s.up()
        env = {**os.environ, "LAB_STACK": s.name, "LAB_SLOT": str(slot), "FAULT": fault, "PYTHONUTF8": "1"}
        r = subprocess.run([sys.executable, "-m", "pytest", "-q", "-p", "no:cacheprovider", f"--junitxml={xml}", *extra],
                           cwd=ROOT, env=env, capture_output=True, text=True, encoding="utf-8")
        (RESULTS / f"suite-{label}.log").write_text(r.stdout + r.stderr, encoding="utf-8")
    finally:
        (RESULTS / f"stack-{label}.log").write_text(
            s.compose("logs", "--no-color", "api", "worker", "game", check=False), encoding="utf-8")
        s.down()
    out = {}
    for case in ET.parse(xml).getroot().iter("testcase"):
        kinds = {c.tag for c in case}
        out[case.get("name")] = "error" if "error" in kinds else "failed" if "failure" in kinds else \
            "skipped" if "skipped" in kinds else "passed"
    return out


def cmd_test(*extra):
    build()
    # Tests that break the stack get one of their own, so both halves run together.
    parts = [("-steady", "not disruptive"), ("-disruptive", "disruptive")]
    with ThreadPoolExecutor(2) as pool:
        runs = list(pool.map(lambda x: suite(100 + x[0], extra=("-m", x[1][1], *extra), part=x[1][0]), enumerate(parts)))
    for name, _ in parts:
        print((RESULTS / f"suite-none{name}.log").read_text(encoding="utf-8")[-6000:])
    return 0 if all(got and set(got.values()) == {"passed"} for got in runs) else 1


def cmd_faults(*only):
    build()
    chosen = [""] + [f for f in FAULTS if not only or f in only]

    def one(item):
        i, fault = item
        started = time.monotonic()
        got = suite(110 + i, fault)
        return fault, got, time.monotonic() - started

    # Each run has its own containers, network and ports.
    with ThreadPoolExecutor(int(os.getenv("LAB_JOBS", "3"))) as pool:
        runs = list(pool.map(one, enumerate(chosen)))
    rows, ok = [], True
    for fault, got, took in runs:
        bad = sorted({n.split("[")[0] for n, o in got.items() if o in ("failed", "error")})
        if not fault:
            good = not bad and got
            rows.append(["(none)", f"{len(got)} tests", "all passed" if good else "FAILED: " + ", ".join(bad), ""])
        else:
            target = FAULTS[fault]
            good = target in bad
            others = [b for b in bad if b != target]
            rows.append([fault, f"`{target}`", "found" if good else "**MISSED**", ", ".join(others) or "none"])
        ok = ok and bool(good)
    save("faults", ["Planted bug", "Test meant to catch it", "Result", "Other tests that failed"], rows,
         [{"fault": f, "seconds": round(t), "tests": g} for f, g, t in runs])
    return 0 if ok else 1


NETWORKS = [
    ("Clean", None),
    ("Good home link", "delay 20ms 5ms loss 0.5%"),
    ("4G", "delay 50ms 20ms loss 2%"),
    ("Other continent", "delay 100ms 10ms loss 1%"),
    ("Crowded Wi-Fi", "delay 40ms 40ms loss 10%"),
    ("Bad mobile", "delay 150ms 60ms loss 10%"),
    ("Barely connected", "delay 250ms 100ms loss 25%"),
]


def cmd_network():
    build()

    def one(item):
        i, (name, rule) = item
        s = Stack(f"coinrush-net-{i}", 130 + i, MATCH_SECONDS=20)
        s.down()
        try:
            s.up()
            if rule:
                s.netem(rule)
            return name, rule, s.bots(20, timeout=120)
        finally:
            s.down()
    with ThreadPoolExecutor(3) as pool:
        runs = list(pool.map(one, enumerate(NETWORKS)))
    rows = []
    for name, rule, bots in runs:
        done = [b for b in bots if b["state"] == "over"]
        mid = lambda k: round(median(b[k] for b in done)) if done else "-"  # noqa: E731
        coins = round(sum(sum(b["scores"]) for b in done) / len(done), 1) if done else "-"
        rows.append([name, rule or "none", f"{len(done)}/{len(bots)}", mid("delay_p50"), mid("delay_p95"),
                     mid("gap_p95"), mid("gap_max"), coins])
    save("network", ["Network", "netem, each way", "Finished", "Input delay p50 (ms)", "Input delay p95 (ms)",
                     "Update gap p95 (ms)", "Longest freeze (ms)", "Coins per match"], rows,
         [{"name": n, "rule": r, "bots": b} for n, r, b in runs])


def cmd_load(*sizes):
    build()
    s = Stack("coinrush-load", 140, MATCH_SECONDS=20, CAPACITY=1000)
    s.down()
    rows, raw = [], []
    try:
        s.up()
        for matches in [int(x) for x in sizes] or [25, 50, 100, 200, 300]:
            # Several bot processes, so that the bots are not the bottleneck.
            chunk, total = 100, matches * 2
            parts = [min(chunk, total - x) for x in range(0, total, chunk)]
            procs = [s.start_bots(n, "--ramp", 4) for n in parts]
            peak, cpu, bots_cpu = 0.0, [], []
            began = time.monotonic()
            while any(p.poll() is None for p in procs) and time.monotonic() - began < 24:
                stats = subprocess.run(["docker", "stats", "--no-stream", "--format", "{{.Name}} {{.CPUPerc}}",
                                        f"{s.name}-game-1", f"{s.name}-bots-1"], capture_output=True, text=True).stdout
                for line in stats.splitlines():
                    who, pct = line.split()
                    (cpu if "-game-" in who else bots_cpu).append(float(pct.rstrip("%")))
                for v in s.fleet():
                    if v["alive"] and v["peers"] >= total * 0.95:
                        peak = max(peak, v["tick_p99_ms"])
            bots = [b for p in procs for b in s.finish_bots(p, 120)]
            done = [b for b in bots if b["state"] == "over"]
            mid = lambda k: round(median(b[k] for b in done), 1) if done else "-"  # noqa: E731
            rows.append([matches, f"{len(done)}/{len(bots)}", f"{max(cpu):.0f}%", f"{max(bots_cpu):.0f}%", peak or "-",
                         mid("gap_p95"), mid("delay_p95")])
            raw.append({"matches": matches, "tick_p99": peak, "cpu": cpu, "bots_cpu": bots_cpu, "bots": bots})
            print(rows[-1], flush=True)
            until(lambda: all(f["active"] == 0 for f in s.fleet()), 60, "the matches to be closed")
    finally:
        s.down()
    save("load", ["Matches at once", "Players who finished", "Server CPU peak (100% = 1 core)", "Bots CPU peak",
                  "Tick lateness p99 (ms)", "Update gap p95 (ms)", "Input delay p95 (ms)"], rows, raw)


def cmd_k6(peak="30"):
    build()
    s = Stack("coinrush-k6", 145, CAPACITY=1000)
    s.down()
    try:
        s.up()
        r = subprocess.run(["docker", "run", "--rm", "--network", f"{s.name}_default", "-v",
                            f"{(ROOT / 'load').as_posix()}:/load:ro", "grafana/k6:latest@sha256:3d8e5c7f1d53ec59408c2ffbd9943602a0985ffcbd4a2430ec00f3ffca89796e", "run", "--quiet", "-e", f"PEAK={peak}", "/load/api.js"],
                           capture_output=True, text=True, encoding="utf-8")
        started = time.monotonic()
        until(lambda: s.queue_depth() == 0, 60, "the result queue to empty")
        text = r.stdout + r.stderr + f"\nqueue empty {time.monotonic() - started:.1f}s after the load ended; " \
                                     f"dead letters: {s.queue_depth('results-dead')}\n"
        RESULTS.mkdir(exist_ok=True)
        (RESULTS / "k6.txt").write_text(text, encoding="utf-8")
        print(text)
        return r.returncode
    finally:
        s.down()


def cmd_up():
    build()
    s = Stack(MATCH_SECONDS=30)
    s.up()
    print(f"API on {s.api_url}. Open the game/ folder in Godot 4.8 and run it, then: python tools/lab.py opponent")


def cmd_opponent():
    print(Stack().bots(1, timeout=120)[0])


def cmd_down():
    Stack().down()


if __name__ == "__main__":
    name = sys.argv[1] if len(sys.argv) > 1 else ""
    if f"cmd_{name}" not in globals():
        sys.exit(__doc__)
    sys.exit(globals()[f"cmd_{name}"](*sys.argv[2:]))
