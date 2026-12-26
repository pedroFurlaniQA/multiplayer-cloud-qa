"""The queue under normal use and under a crowd."""
from collections import Counter
from concurrent.futures import ThreadPoolExecutor

from stack import until


def test_joining_twice_returns_the_same_ticket(stack):
    p = stack.player()
    assert p.join()["ticket_id"] == p.join()["ticket_id"]
    assert p.leave().status_code == 204


def test_joining_again_during_a_match_returns_that_match(stack, pair):
    """If the reply to "join" is lost and the player is matched meanwhile, the
    retry must lead to the match. A new ticket would leave them waiting alone
    while the opponent plays against nobody."""
    a, b = pair
    again = a.join()
    assert again["ticket_id"] == a.t["ticket_id"] and again["match_id"] == a.t["match_id"]
    stack.report(a.t["match_id"], a.server, {a.id: 1, b.id: 0})
    until(lambda: a.match(a.t["match_id"])["status"] == "finished", 10, "the match to end")
    assert a.join()["ticket_id"] != a.t["ticket_id"], "the next match needs a new ticket"
    a.leave()


def test_who_left_the_queue_is_not_matched(stack):
    gone, a, b = stack.player(), stack.player(), stack.player()
    gone_ticket = gone.join()["ticket_id"]
    gone.leave()
    ta, tb = a.join()["ticket_id"], b.join()["ticket_id"]
    until(lambda: a.ticket(ta)["status"] == b.ticket(tb)["status"] == "matched", 15, "the other two to be matched")
    assert a.ticket(ta)["match_id"] == b.ticket(tb)["match_id"]
    assert gone.ticket(gone_ticket)["status"] == "waiting"


def test_crowd_every_player_gets_exactly_one_match(stack):
    """40 players join at the same instant. Whatever the interleaving, each one
    must be in one match, with one opponent who agrees about it."""
    with ThreadPoolExecutor(40) as pool:
        players = list(pool.map(lambda _: stack.player(), range(40)))
        tickets = list(pool.map(lambda p: p.join()["ticket_id"], players))
        final = {}

        def poll(pt):
            p, t = pt
            final[p.id] = until(lambda: (r := p.ticket(t))["status"] == "matched" and r, 30, "a match")
        list(pool.map(poll, zip(players, tickets)))
        matches = list(pool.map(lambda p: p.match(final[p.id]["match_id"]), players))

    for p, m in zip(players, matches):
        assert p.id in m["players"]
        assert m["players"][final[p.id]["seat"]] == p.id
    sizes = Counter(t["match_id"] for t in final.values())
    assert set(sizes.values()) == {2}, f"players per match: {Counter(sizes.values())}"
