"""Whole matches over UDP, played by bots against the real server."""
import time

import pytest

from stack import JOIN_KEY, sign, until

SPEED = 260.0


def finished(stack, bot_line):
    p = stack.player()
    return until(lambda: (m := p.match(bot_line["match"]))["status"] == "finished" and m, 20, "the result to be saved")


def test_both_players_and_the_api_agree_on_the_ending(stack):
    a, b = stack.bots(2)
    assert a["state"] == b["state"] == "over"
    assert a["match"] == b["match"] and {a["seat"], b["seat"]} == {0, 1}
    assert a["scores"] == b["scores"] and sum(a["scores"]) > 0
    m = finished(stack, a)
    assert m["scores"] == {a["player"]: a["scores"][a["seat"]], b["player"]: b["scores"][b["seat"]]}
    if a["scores"][0] == a["scores"][1]:
        assert "winner" not in m
    else:
        assert m["winner"] == m["players"][a["scores"].index(max(a["scores"]))]


def test_nobody_moves_faster_than_the_rules(stack):
    """The cheating client sends a direction eight times too long."""
    lines = stack.bots(2, "--play", "cheat")
    for x in lines:
        assert x["snapshots"] > 50, "too little data to judge"
        assert SPEED * 0.9 < x["top_speed"] < SPEED * 1.05


def test_coming_back_keeps_the_score(stack):
    lines = stack.bots(2, "--play", "rejoin")
    back = [x for x in lines if "score_after" in x]
    assert back, f"nobody managed to rejoin: {lines}"
    for x in back:
        assert x["score_after"] >= x["score_before"] >= 2
        assert x["state"] == "over"


def test_player_who_never_joins_loses(stack):
    absent = stack.player()
    t = absent.join()
    bot = stack.start_bots(1, "--play", "idle")
    got = until(lambda: (r := absent.ticket(t["ticket_id"]))["status"] == "matched" and r, 20, "a match")
    stack.finish_bots(bot)
    m = until(lambda: (m := absent.match(got["match_id"]))["status"] == "finished" and m, 20, "the match to close")
    assert m["reason"] == "no_show" and m["winner"] != absent.id
    assert absent.totals["losses"] == 1


def claims(**change):
    now = int(time.time())
    return {"typ": "join", "mid": "a" * 24, "sub": "b" * 24, "seat": 0, "exp": now + 60, "name": "x", **change}


@pytest.mark.parametrize("why, token, reason", [
    ("signed with another key", lambda: sign("guess", **claims()), "bad_token"),
    ("expired", lambda: sign(JOIN_KEY, **claims(exp=int(time.time()) - 1)), "expired_token"),
    ("access token", lambda: sign(JOIN_KEY, **claims(typ="access")), "bad_token"),
    ("seat that does not exist", lambda: sign(JOIN_KEY, **claims(seat=2)), "bad_token"),
    ("not a token", lambda: "hello", "bad_token"),
])
def test_game_server_refuses_bad_join_tokens(stack, why, token, reason):
    [x] = stack.bots(1, "--token", token())
    assert (x["state"], x["why"]) == ("refused", reason)


def test_seat_cannot_be_taken_by_someone_else(stack, pair):
    a, b = pair
    first = stack.start_bots(1, "--token", a.t["join_token"], "--play", "idle")
    second = stack.start_bots(1, "--token", b.t["join_token"], "--play", "idle")
    until(lambda: stack.fleet()[0]["peers"] >= 2, 10, "both to be seated")
    stolen = sign(JOIN_KEY, **claims(mid=a.t["match_id"], sub="c" * 24, seat=0))
    [thief] = stack.bots(1, "--token", stolen)
    assert (thief["state"], thief["why"]) == ("refused", "seat_taken")
    assert stack.finish_bots(first)[0]["state"] == stack.finish_bots(second)[0]["state"] == "over"
