# multiplayer-cloud-qa

**An online game built to be tested: a Godot server on Linux, a Go API, a queue and a database, and a suite that breaks the network, kills the servers and checks that nobody loses a match result.**

![A match between two bots](docs/media/match.gif)

The game is small on purpose. Two players collect coins for thirty seconds and the winner gets three points. The interesting part is everything that can go wrong between the last coin and the leaderboard.

```mermaid
flowchart LR
    P[Player or bot<br/>Godot] -- "HTTP: account, queue" --> A[API<br/>Go]
    P <-- "UDP: the match" --> G[Game server<br/>Godot, headless Linux]
    G -- "heartbeat, result" --> A
    A -- result --> Q[(SQS)]
    Q --> W[Worker<br/>Go]
    W --> D[(DynamoDB)]
    A <--> D
    Q -. "after 5 failures" .-> X[(Dead letters)]
```

**Status:** this is the local version. Everything runs in Docker on one machine, with emulators of DynamoDB and SQS that speak the real AWS protocol. The next step is the same system on AWS, described [below](#next-aws).

## Run it

You need Docker and Python 3.12.

```
pip install -r requirements.txt
python tools/lab.py test
```

To play, start the stack with `python tools/lab.py up`, open `game/` in Godot 4.8, run it and press Enter. Then send in an opponent with `python tools/lab.py opponent`.

## Can these tests fail?

A green suite proves little until it has been seen turning red. So the system carries [11 planted bugs](docs/faults.md), switched on one at a time, and the whole suite runs against each of them:

```
python tools/lab.py faults
```

| Planted bug | Test meant to catch it | Result | Other tests that failed |
|---|---|---|---|
| (none) | 54 tests | all passed |  |
| expired_token | `test_bad_tokens_are_refused` | found | none |
| ticket_leak | `test_ticket_is_private` | found | none |
| open_results | `test_players_cannot_report_results` | found | none |
| match_race | `test_crowd_every_player_gets_exactly_one_match` | found | 7 others: broken pairs spoil most matches |
| double_count | `test_result_delivered_twice_counts_once` | found | none |
| ack_early | `test_database_outage_does_not_lose_the_result` | found | `test_result_from_the_wrong_server_never_counts` |
| zombie_matches | `test_server_crash_closes_its_matches_and_frees_the_players` | found | none |
| speed_hack | `test_nobody_moves_faster_than_the_rules` | found | none |
| open_door | `test_game_server_refuses_bad_join_tokens` | found | none |
| reconnect_reset | `test_coming_back_keeps_the_score` | found | none |
| sigterm_drop | `test_shutdown_waits_for_the_matches` | found | `test_draining_server_gets_no_new_matches` |

I wrote both the bugs and the tests, so this shows that each test can fail. It is not a detection rate for bugs nobody has thought of.

## Bugs nobody planted

Those were found by the lab itself while it was being built.

**A player waiting alone for a match that had already started.** In one of the network runs, 1 bot in 20 never found a match. Following that lead showed a hole: if the reply to "join the queue" was lost and the player was matched in the meantime, trying again created a second ticket, and the opponent played against nobody. Joining now returns the match in progress. [`test_joining_again_during_a_match_returns_that_match`](tests/test_matchmaking.py) failed before the fix.

**One record that every match wrote to.** Each server had a counter of free places, updated whenever a match started or ended. In DynamoDB, concurrent transactions on the same item cancel each other, so under load even the server's heartbeat timed out, and a server that misses heartbeats is declared dead. Each match now takes a slot record of its own. Same test, 150 virtual players:

| | Before | After |
|---|---|---|
| Players matched | 559 | 1272 |
| Median response | 48 ms | 23 ms |
| Failed checks | 3.06% | 0.44% |

The change to how opponents are chosen is included in those numbers.

**The contract test** found that the API refused very long secrets that the documentation allowed. Looking into it by hand turned up another: a request with junk after the JSON was accepted.

## How bad can the network get?

Linux `tc netem` degrades the UDP traffic in both directions. Ten matches of 20 seconds on each network:

| Network | netem, each way | Finished | Input delay p50 (ms) | Input delay p95 (ms) | Update gap p95 (ms) | Longest freeze (ms) | Coins per match |
|---|---|---|---|---|---|---|---|
| Clean | none | 20/20 | 58 | 59 | 50 | 58 | 48.3 |
| Good home link | delay 20ms 5ms loss 0.5% | 20/20 | 100 | 109 | 58 | 104 | 44.2 |
| 4G | delay 50ms 20ms loss 2% | 20/20 | 150 | 175 | 83 | 125 | 44.6 |
| Other continent | delay 100ms 10ms loss 1% | 20/20 | 234 | 267 | 67 | 108 | 26.8 |
| Crowded Wi-Fi | delay 40ms 40ms loss 10% | 20/20 | 117 | 175 | 117 | 192 | 43.7 |
| Bad mobile | delay 150ms 60ms loss 10% | 19/20 | 325 | 401 | 142 | 208 | 14.8 |
| Barely connected | delay 250ms 100ms loss 25% | 15/20 | 500 | 617 | 200 | 308 | 5.8 |

"Coins per match" is the closest thing here to how the game feels. The bots play the same way on every network, so when the number falls, it is because they are acting on old information. Around 100 ms each way they already collect about half. Movement is not predicted on the client, which is what a real game would add next.

The players who did not finish lost the connection and did not get back in time.

## How much does it hold?

One game server process, 20 updates per second, on a 12-thread laptop that was also running the bots:

| Matches at once | Players who finished | Server CPU peak (100% = 1 core) | Bots CPU peak | Tick lateness p99 (ms) | Update gap p95 (ms) | Input delay p95 (ms) |
|---|---|---|---|---|---|---|
| 25 | 50/50 | 8% | 14% | 2.2 | 50.8 | 75.1 |
| 50 | 100/100 | 20% | 40% | 6.41 | 58.6 | 70.0 |
| 100 | 200/200 | 39% | 96% | 20.7 | 58.5 | 75.8 |
| 200 | 400/400 | 61% | 158% | 40.52 | 61.0 | 83.5 |
| 300 | 552/600 | 98% | 236% | not measured | 67.2 | 86.6 |

The budget for each update is 50 ms. At 200 matches everyone finished, but the slowest updates were already 40 ms late. At 300, one CPU core was full; the 48 players missing there never got in, because creating their accounts timed out.

The API, with 30 virtual players signing up, queueing and finishing matches without a pause (k6): 280 requests per second, 95% of them under 62 ms, 95% of players matched within 1 second, and no failed request.

That load is deliberately modest. DynamoDB Local on its own, with no contention, stops at about 180 transactions per second on this machine. Beyond that I would be measuring the emulator.

## What is tested

| Area | Examples |
|---|---|
| [API](tests/test_api.py) | Requests generated from [openapi.yaml](openapi.yaml), expired and forged tokens, another player's ticket, fake results |
| [Matchmaking](tests/test_matchmaking.py) | 40 players joining at the same instant, leaving the queue, repeated requests |
| [Gameplay](tests/test_gameplay.py) | Both players and the API agree on the score, speed cheating, reconnecting, a player who never shows up, a stolen seat |
| [Resilience](tests/test_resilience.py) | Repeated messages, database outage, server crash, shutdown in the middle of a match, packet loss |

The bots use the same API and the same UDP protocol as a person. They have no shortcut into the server.

## Decisions worth explaining

- **The server decides everything.** Clients send only the direction being held.
- **The game server only calls out.** It learns about a match from the signed token the player brings, so the API never needs a route into it.
- **Results go through a queue.** If the database is down when a match ends, the result waits. Queues can deliver twice, so saving a result twice has to be harmless.
- **SIGTERM means finish first.** The server stops taking matches, lets the current ones end, waits for their results to be saved, and exits.
- **A crash cancels the match.** With no heartbeat for a few seconds, its matches are closed with no points for either side.
- **The tests sign their own tokens** with separate code, instead of trusting the code under test.

## Known limits

- One game server. The API can choose among several, but that has not been tested.
- The leaderboard keeps every player under one index key. That is fine here and would need splitting at a large scale.
- A player whose connection drops right at the end can miss the final screen. The result is still in the API.
- The keys in `compose.yaml` are for local use only.

## Next: AWS

- Terraform for the game server on EC2, the API, SQS and DynamoDB
- A temporary environment for each pull request, created and destroyed by GitHub Actions without stored AWS keys
- The same suite pointed at that environment, plus the load test without the emulator in the way
- A spending alert and automatic cleanup of anything left behind

## License

MIT
