"""What happens to a result when a part of the system fails halfway."""
import time

import pytest

from stack import until

pytestmark = pytest.mark.disruptive


def test_result_delivered_twice_counts_once(stack, pair):
    """SQS standard queues may deliver a message more than once."""
    a, b = pair
    for _ in range(3):
        assert stack.report(a.t["match_id"], a.server, {a.id: 5, b.id: 3}).status_code == 202
    until(lambda: a.totals["wins"] >= 1, 10, "the win to count")
    until(lambda: stack.queue_depth() == 0, 10, "the queue to empty")
    assert (a.totals["wins"], a.totals["points"]) == (1, 3)
    assert (b.totals["losses"], b.totals["points"]) == (1, 0)


def test_result_from_the_wrong_server_never_counts(stack, pair):
    """It goes to the dead-letter queue, and does not hold up good results."""
    a, b = pair
    before = stack.queue_depth("results-dead")
    stack.report(a.t["match_id"], "f" * 24, {a.id: 9, b.id: 0})
    stack.report(a.t["match_id"], a.server, {a.id: 1, b.id: 2})
    until(lambda: b.totals["wins"] == 1, 10, "the good result to count")
    until(lambda: stack.queue_depth("results-dead") == before + 1, 40, "the bad result to be set aside")
    assert a.totals["wins"] == 0


def test_database_outage_does_not_lose_the_result(healed, pair):
    stack, (a, b) = healed, pair
    stack.compose("pause", "dynamodb")
    assert stack.report(a.t["match_id"], a.server, {a.id: 4, b.id: 1}).status_code == 202
    time.sleep(5)
    stack.compose("unpause", "dynamodb")
    until(lambda: a.totals["wins"] == 1, 25, "the result to survive the outage")


def test_server_crash_closes_its_matches_and_frees_the_players(healed):
    stack = healed
    bots = stack.start_bots(4, "--play", "greedy")
    lost = until(lambda: [s for s in stack.fleet() if s["alive"] and s["peers"] == 4], 20, "two matches in play")[0]
    stack.compose("kill", "game")
    lines = stack.finish_bots(bots)
    assert {x["state"] for x in lines} == {"lost"}
    p = stack.player()
    for x in lines:
        m = until(lambda: (m := p.match(x["match"]))["status"] == "abandoned" and m, 15, "the match to be closed")
        assert m["reason"] == "server_lost" and "scores" not in m
    stack.compose("up", "-d", "--wait")
    fresh = stack.wait_server()
    assert lost["server_id"] not in [s["server_id"] for s in fresh], "a crashed server came back to life"
    assert {x["state"] for x in stack.bots(2)} == {"over"}, "players could not play again"


def test_shutdown_waits_for_the_matches(healed):
    """A deploy sends SIGTERM. Matches in progress must end and be counted."""
    stack = healed
    bots = stack.start_bots(4)
    until(lambda: sum(s["peers"] for s in stack.fleet() if s["alive"]) == 4, 20, "two matches in play")
    stack.compose("stop", "game")
    lines = stack.finish_bots(bots)
    assert {x["state"] for x in lines} == {"over"}
    p = stack.player()
    for x in lines:
        until(lambda: p.match(x["match"])["status"] == "finished", 15, "the result to be saved")


def test_draining_server_gets_no_new_matches(healed):
    stack = healed
    bots = stack.start_bots(2)
    until(lambda: sum(s["peers"] for s in stack.fleet() if s["alive"]) == 2, 20, "a match in play")
    stack.compose("kill", "-s", "SIGTERM", "game")
    until(lambda: any(s["alive"] and s["draining"] for s in stack.fleet()), 10, "the server to announce it")
    a, b = stack.player(), stack.player()
    ta, tb = a.join()["ticket_id"], b.join()["ticket_id"]
    end = time.monotonic() + 3
    while time.monotonic() < end:
        assert a.ticket(ta)["status"] == b.ticket(tb)["status"] == "waiting"
        time.sleep(0.3)
    a.leave(), b.leave()
    assert {x["state"] for x in stack.finish_bots(bots)} == {"over"}


@pytest.mark.parametrize("rule", ["delay 60ms 15ms loss 3%", "delay 120ms 40ms loss 10% reorder 5%"])
def test_bad_network_changes_the_feel_but_not_the_result(healed, rule):
    stack = healed
    stack.netem(rule)
    a, b = stack.bots(2)
    assert a["state"] == b["state"] == "over" and a["scores"] == b["scores"]
    assert a["rtt_ms"] > 80, "the network was not really degraded"
    p = stack.player()
    m = until(lambda: (m := p.match(a["match"]))["status"] == "finished" and m, 20, "the result")
    assert sorted(m["scores"].values()) == sorted(a["scores"])
