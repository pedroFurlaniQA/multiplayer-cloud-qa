"""Accounts, tokens and permissions, through HTTP only."""
import time
from pathlib import Path

import pytest
import schemathesis

from stack import JOIN_KEY, SERVER_KEY, SIGNING_KEY, sign

schema = schemathesis.openapi.from_path(Path(__file__).resolve().parent.parent / "openapi.yaml")


@schema.parametrize()
def test_contract(case, stack, owner):
    """Generated requests, valid and invalid: every reply must fit openapi.yaml."""
    needs_login = "security" in case.operation.definition.raw
    case.call_and_validate(base_url=stack.api_url, headers=owner.auth if needs_login else None)
    if case.operation.path == "/v1/queue":
        owner.leave()  # nobody else should be paired with this player


@pytest.fixture(scope="session")
def owner(stack):
    return stack.player()


@pytest.mark.parametrize("name", ["ab", "x" * 17, "with space", "semi;colon", "", "é" * 5, None, 5])
def test_bad_names_are_refused(stack, name):
    assert stack.http.post("/v1/players", json={"name": name}).status_code in (400, 422)


def test_wrong_secret_and_unknown_player_look_the_same(stack, owner):
    wrong = stack.http.post("/v1/tokens", json={"player_id": owner.id, "secret": "nope"})
    unknown = stack.http.post("/v1/tokens", json={"player_id": "0" * 24, "secret": "nope"})
    assert wrong.status_code == unknown.status_code == 401
    assert wrong.json() == unknown.json()


def me(stack, token):
    return stack.http.get("/v1/players/me", headers={"Authorization": f"Bearer {token}"}).status_code


def test_token_signed_like_the_api_does_is_accepted(stack, owner):
    """Without this, the refusals below could pass for the wrong reason."""
    assert me(stack, sign(SIGNING_KEY, typ="access", sub=owner.id, seat=0, exp=int(time.time()) + 60)) == 200


@pytest.mark.parametrize("why, key, claims", [
    ("expired", SIGNING_KEY, {"typ": "access", "exp": -5}),
    ("other key", "guess", {"typ": "access", "exp": 60}),
    ("join token", SIGNING_KEY, {"typ": "join", "exp": 60}),
    ("join key", JOIN_KEY, {"typ": "access", "exp": 60}),
])
def test_bad_tokens_are_refused(stack, owner, why, key, claims):
    claims = {**claims, "exp": int(time.time()) + claims["exp"]}
    assert me(stack, sign(key, sub=owner.id, seat=0, **claims)) == 401


def test_ticket_is_private(stack, pair):
    """The ticket carries the token for a seat: who reads it can take the seat."""
    a, b = pair
    assert a.get("/v1/tickets/" + b.t["ticket_id"]).status_code == 404
    assert stack.http.get("/v1/tickets/" + b.t["ticket_id"]).status_code == 401


@pytest.mark.parametrize("key", [None, "", "guess"])
def test_players_cannot_report_results(stack, pair, key):
    a, b = pair
    r = stack.report(a.t["match_id"], a.server, {a.id: 99, b.id: 0}, key=key)
    assert r.status_code == 403
    assert a.totals["points"] == 0


@pytest.mark.parametrize("scores", [{}, {"a": -1, "b": 0}, {"a": 1, "b": 2, "c": 3}, {"a": 10001}])
def test_impossible_results_are_refused(stack, pair, scores):
    a, _ = pair
    assert stack.report(a.t["match_id"], a.server, scores, SERVER_KEY).status_code == 422


def test_leaderboard_is_sorted_and_limited(stack):
    r = stack.http.get("/v1/leaderboard", params={"limit": 5}).json()["players"]
    points = [p["points"] for p in r]
    assert len(r) <= 5 and points == sorted(points, reverse=True)
    for bad in ("0", "101", "x", ""):
        assert stack.http.get("/v1/leaderboard", params={"limit": bad}).status_code == 400
