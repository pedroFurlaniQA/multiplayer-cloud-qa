"""Controls one copy of the Docker stack. Several copies can run at once."""
import base64
import hashlib
import hmac
import json
import os
import re
import subprocess
import time
import uuid
from pathlib import Path

import httpx

ROOT = Path(__file__).resolve().parent.parent
SERVER_KEY = "local-only-server-key"
JOIN_KEY = "local-only-join-key"
SIGNING_KEY = "local-only-signing-key"


def sign(key: str, **claims) -> str:
    """Same token format as api/token.go, written again on purpose: the tests
    must not trust the code they are testing."""
    def b64(raw: bytes) -> str:
        return base64.urlsafe_b64encode(raw).rstrip(b"=").decode()
    body = b64(json.dumps(claims).encode())
    return body + "." + b64(hmac.new(key.encode(), body.encode(), hashlib.sha256).digest())


class Stack:
    def __init__(self, name="coinrush", slot=0, fault="", **env):
        self.name = name
        self.api_url = f"http://127.0.0.1:{18080 + slot}"
        self.sqs_url = f"http://127.0.0.1:{19324 + slot}"
        self.env = {**os.environ, "COMPOSE_PROJECT_NAME": name, "API_PORT": str(18080 + slot),
                    "SQS_PORT": str(19324 + slot), "GAME_PORT": str(17777 + slot), "FAULT": fault,
                    "MATCH_SECONDS": "6", "COMPOSE_PROGRESS": "quiet", "MSYS_NO_PATHCONV": "1",
                    **{k: str(v) for k, v in env.items()}}
        self.http = httpx.Client(base_url=self.api_url, timeout=10)

    def compose(self, *args, check=True, timeout=120):
        r = subprocess.run(["docker", "compose", *args], cwd=ROOT, env=self.env, timeout=timeout,
                           capture_output=True, text=True, encoding="utf-8")
        if check and r.returncode:
            raise RuntimeError(f"docker compose {' '.join(args)}\n{r.stdout}\n{r.stderr}")
        return r.stdout

    def up(self):
        self.compose("up", "-d", "--wait", timeout=180)
        self.wait_server()

    def down(self):
        self.compose("down", "-v", "--timeout", "2", check=False)

    def fleet(self):
        r = self.http.get("/internal/v1/fleet", headers={"X-Server-Key": SERVER_KEY})
        r.raise_for_status()
        return r.json()["servers"]

    def wait_server(self):
        return until(lambda: [s for s in self.fleet() if s["alive"] and not s["draining"]], 30, "a live game server")

    # Bots ---------------------------------------------------------------
    def start_bots(self, n, *options):
        return subprocess.Popen(
            ["docker", "compose", "exec", "-T", "bots", "godot", "--headless", "--path", "/game",
             "--", "--bots", str(n), *map(str, options)],
            cwd=ROOT, env=self.env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, encoding="utf-8")

    @staticmethod
    def finish_bots(proc, timeout=90):
        out, _ = proc.communicate(timeout=timeout)
        lines = [json.loads(x[4:]) for x in out.splitlines() if x.startswith("BOT ")]
        if not lines or "SCRIPT ERROR" in out:
            raise RuntimeError("bots failed:\n" + out[-3000:])
        return lines

    def bots(self, n, *options, timeout=90):
        return self.finish_bots(self.start_bots(n, *options), timeout)

    # Network ------------------------------------------------------------
    def netem(self, rule: str | None):
        """Degrades UDP in both directions: what the game server sends and what
        the bots send. TCP is left alone, so only the game suffers."""
        if rule is None:
            script = "tc qdisc del dev eth0 root 2>/dev/null; true"
        else:
            script = ("tc qdisc del dev eth0 root 2>/dev/null; set -e;"
                      "tc qdisc add dev eth0 root handle 1: prio bands 4;"
                      f"tc qdisc add dev eth0 parent 1:4 handle 40: netem limit 20000 {rule};"
                      "tc filter add dev eth0 parent 1: protocol ip u32 match ip protocol 17 0xff flowid 1:4")
        for service in ("game", "bots"):
            cid = self.compose("ps", "-q", service).strip()
            subprocess.run(["docker", "run", "--rm", "--user", "0", "--cap-add", "NET_ADMIN",
                            "--network", f"container:{cid}", "coinrush-lab", "sh", "-c", script],
                           check=True, capture_output=True, text=True)

    # Players without a game client ----------------------------------------
    def player(self, name=None):
        return Player(self, name or "t-" + uuid.uuid4().hex[:10])

    def report(self, match, server, scores, key=SERVER_KEY):
        return self.http.post("/internal/v1/results", headers={"X-Server-Key": key} if key else {},
                              json={"match_id": match, "server_id": server, "scores": scores})

    def queue_depth(self, name="results"):
        r = httpx.get(f"{self.sqs_url}/000000000000/{name}", params={
            "Action": "GetQueueAttributes", "AttributeName.1": "All"}, headers={"Accept": "text/xml"})
        r.raise_for_status()
        found = dict(re.findall(r"<Name>(\w+)</Name>\s*<Value>([^<]*)</Value>", r.text))
        return int(found["ApproximateNumberOfMessages"]) + int(found["ApproximateNumberOfMessagesNotVisible"])


class Player:
    def __init__(self, stack, name):
        # A connection of their own, as in real life. Forty threads sharing one
        # client made httpx fail now and then on Windows. The API is plain HTTP,
        # so verify=False only skips loading certificates.
        self.http = httpx.Client(base_url=stack.api_url, timeout=10, verify=False)
        r = self.http.post("/v1/players", json={"name": name})
        r.raise_for_status()
        self.id, self.secret = r.json()["player_id"], r.json()["secret"]
        r = self.http.post("/v1/tokens", json={"player_id": self.id, "secret": self.secret})
        r.raise_for_status()
        self.auth = {"Authorization": "Bearer " + r.json()["access_token"]}

    def get(self, path):
        return self.http.get(path, headers=self.auth)

    def join(self):
        r = self.http.post("/v1/queue", headers=self.auth)
        assert r.status_code == 202, r.text
        return r.json()

    def ticket(self, ticket_id):
        r = self.get("/v1/tickets/" + ticket_id)
        r.raise_for_status()
        return r.json()

    def leave(self):
        return self.http.delete("/v1/queue", headers=self.auth)

    def match(self, match_id):
        r = self.get("/v1/matches/" + match_id)
        r.raise_for_status()
        return r.json()

    @property
    def totals(self):
        return self.get("/v1/players/me").json()


def until(check, seconds, what):
    """Polls until check() is truthy. Errors of a stack that is still coming
    back count as "not yet"."""
    end = time.monotonic() + seconds
    last = None
    while time.monotonic() < end:
        try:
            last = check()
            if last:
                return last
        except (httpx.HTTPError, KeyError) as e:
            last = e
        time.sleep(0.2)
    raise AssertionError(f"gave up after {seconds}s waiting for {what}; last seen: {last!r}")
