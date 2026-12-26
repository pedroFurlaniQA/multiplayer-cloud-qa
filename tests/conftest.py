import os
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "tools"))
from stack import Stack, until  # noqa: E402


@pytest.fixture(scope="session")
def stack():
    """Uses the stack that tools/lab.py started, or starts one."""
    if os.getenv("LAB_STACK"):
        s = Stack(os.environ["LAB_STACK"], int(os.environ["LAB_SLOT"]), os.getenv("FAULT", ""))
        s.wait_server()
        yield s
    else:
        s = Stack("coinrush-test", 50)
        s.up()
        yield s
        s.down()


@pytest.fixture
def pair(stack):
    """Two players matched through the public API, who never open the game."""
    a, b = stack.player(), stack.player()
    ta, tb = a.join(), b.join()

    def matched():
        nonlocal ta, tb
        ta, tb = a.ticket(ta["ticket_id"]), b.ticket(tb["ticket_id"])
        return ta["status"] == tb["status"] == "matched"
    until(matched, 15, "two players to be matched")
    assert ta["match_id"] == tb["match_id"]
    a.t, b.t = ta, tb
    a.server = a.match(ta["match_id"])["server_id"]
    return a, b


@pytest.fixture
def healed(stack):
    """For tests that break something: whatever happens, put it back."""
    yield stack
    stack.compose("unpause", "dynamodb", check=False)
    if any(s["alive"] and s["draining"] for s in stack.fleet()):
        stack.compose("stop", "game")  # it is on its way out; "up" would keep it
    stack.compose("up", "-d", "--wait")
    stack.netem(None)
    stack.wait_server()
