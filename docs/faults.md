# Planted bugs

Each bug is off unless `FAULT` names it. There are eleven, each one a mistake that real backends and game servers ship with.

| `FAULT` | Where | What goes wrong |
|---|---|---|
| `expired_token` | API | An expired access token still works |
| `ticket_leak` | API | Any player can read another player's ticket, which holds the token for their seat |
| `open_results` | API | The endpoint that receives scores does not check who is calling |
| `match_race` | API | Matchmaking reads the queue and then writes, without a transaction |
| `double_count` | Worker | A result delivered twice by SQS counts twice |
| `ack_early` | Worker | The message is deleted before the result is saved |
| `zombie_matches` | Worker | Matches on a dead server stay "active" forever |
| `speed_hack` | Game server | The server trusts the length of the direction the client sends |
| `open_door` | Game server | The join token is read but its signature is not checked |
| `reconnect_reset` | Game server | Reconnecting puts the score back to zero |
| `sigterm_drop` | Game server | A deploy kills the server without waiting for the matches |

`match_race` includes a 50 ms pause between the read and the write. It stands in for the distance to a real database: against a local one the window is so short that the bug would show up only now and then.

Run them all with `python tools/lab.py faults`, or some of them with `python tools/lab.py faults speed_hack ack_early`.
