package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

// Result is what a game server reports and what travels through SQS. It has
// one score per player who joined, so a missing score means a no-show.
type Result struct {
	Match  string         `json:"match_id"`
	Server string         `json:"server_id"`
	Scores map[string]int `json:"scores"`
}

func (r Result) outcome(players []string) (winner, reason string) {
	a, b := players[0], players[1]
	sa, okA := r.Scores[a]
	sb, okB := r.Scores[b]
	switch {
	case !okA:
		return b, "no_show"
	case !okB:
		return a, "no_show"
	case sa > sb:
		return a, "score"
	case sb > sa:
		return b, "score"
	}
	return "", "draw"
}

func (r Result) check(m Match) error {
	if len(r.Scores) == 0 {
		return errors.New("a result needs at least one score")
	}
	for p := range r.Scores {
		if !slices.Contains(m.Players, p) {
			return fmt.Errorf("player %s is not in this match", p)
		}
	}
	if r.Server != m.Server {
		return errors.New("result came from a server that does not own the match")
	}
	return nil
}

// applyResult is safe to call any number of times for the same match. SQS
// standard queues deliver at least once, so a repeat is expected, not an error.
func (st *Store) applyResult(ctx context.Context, r Result) error {
	m, err := st.match(ctx, r.Match)
	if err != nil {
		return err
	}
	if err := r.check(m); err != nil {
		return err
	}
	careless := fault("double_count")
	if m.Status == "finished" && !careless {
		return nil
	}
	winner, reason := r.outcome(m.Players)
	tb := &st.cfg.Table
	finish := &types.Update{TableName: tb, Key: key("MATCH#"+m.ID, "MATCH"),
		UpdateExpression:         aws.String("SET #s=:f, scores=:sc, winner=:w, reason=:r"),
		ExpressionAttributeNames: map[string]string{"#s": "status"},
		ExpressionAttributeValues: vals(map[string]any{
			":f": "finished", ":sc": r.Scores, ":w": winner, ":r": reason}),
	}
	if !careless {
		finish.ConditionExpression = aws.String("#s = :seen")
		finish.ExpressionAttributeValues[":seen"] = s(m.Status)
	}
	writes := []types.TransactWriteItem{{Update: finish}}
	for _, p := range m.Players {
		field, points := "losses", 0
		if winner == "" {
			field, points = "draws", 1
		} else if winner == p {
			field, points = "wins", 3
		}
		writes = append(writes, types.TransactWriteItem{Update: &types.Update{
			TableName: tb, Key: key("PLAYER#"+p, "PROFILE"),
			ConditionExpression:       aws.String("attribute_exists(PK)"),
			UpdateExpression:          aws.String("ADD #f :one, points :pts"),
			ExpressionAttributeNames:  map[string]string{"#f": field},
			ExpressionAttributeValues: vals(map[string]any{":one": 1, ":pts": points}),
		}})
	}
	if m.Status == "active" {
		writes = append(writes, st.release(m))
	}
	_, err = st.db.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: writes})
	return err
}

// release frees the match's slot. It runs once per match, in the same
// transaction that takes the match out of "active".
func (st *Store) release(m Match) types.TransactWriteItem {
	return types.TransactWriteItem{Delete: &types.Delete{TableName: &st.cfg.Table, Key: key("SLOT#"+m.Server, slotKey(m.Slot))}}
}

// reap closes matches that can no longer report: their server stopped sending
// heartbeats, or nobody ever joined. No points change. If the result was
// already on its way through SQS it still wins, because applyResult accepts
// an abandoned match.
func (st *Store) reap(ctx context.Context) error {
	var servers []Server
	var active []Match
	if err := st.queryAll(ctx, "SERVERS", &servers); err != nil {
		return err
	}
	now := time.Now()
	alive, busy := map[string]bool{}, map[string]bool{}
	for _, v := range servers {
		alive[v.ID] = v.Seen >= now.Add(-st.cfg.ServerTimeout).UnixMilli()
		var slots []Match
		if err := st.queryAll(ctx, "SLOT#"+v.ID, &slots); err != nil {
			return err
		}
		active, busy[v.ID] = append(active, slots...), len(slots) > 0
	}
	for _, m := range active {
		reason := ""
		if !alive[m.Server] {
			reason = "server_lost"
		} else if m.Created < now.Add(-st.cfg.MatchMaxAge).UnixMilli() {
			reason = "timed_out"
		}
		if reason == "" {
			continue
		}
		writes := []types.TransactWriteItem{{Update: &types.Update{
			TableName: &st.cfg.Table, Key: key("MATCH#"+m.ID, "MATCH"),
			ConditionExpression:       aws.String("#s = :a"),
			UpdateExpression:          aws.String("SET #s = :x, reason = :r"),
			ExpressionAttributeNames:  map[string]string{"#s": "status"},
			ExpressionAttributeValues: item{":a": s("active"), ":x": s("abandoned"), ":r": s(reason)},
		}}, st.release(m)}
		_, err := st.db.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: writes})
		if isCancelled(err) { // its result arrived first
			continue
		} else if err != nil {
			return err
		}
		slog.Warn("match abandoned", "match", m.ID, "server", m.Server, "reason", reason)
	}
	// A dead server is forgotten much later than it is given up on, so that a
	// match assigned to it at the last moment is still found above.
	forget := now.Add(-10 * st.cfg.ServerTimeout).UnixMilli()
	for _, v := range servers {
		if v.Seen > forget || busy[v.ID] {
			continue
		}
		_, err := st.db.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &st.cfg.Table,
			Key: key("SERVERS", v.ID), ConditionExpression: aws.String("seen = :s"),
			ExpressionAttributeValues: vals(map[string]any{":s": v.Seen})})
		if err != nil && !isConditional(err) {
			return err
		}
	}
	return nil
}

func runWorker(ctx context.Context, st *Store, q *sqs.Client) {
	if !fault("zombie_matches") {
		go func() {
			for ctx.Err() == nil {
				if err := st.reap(ctx); err != nil && ctx.Err() == nil {
					slog.Error("reap failed", "err", err)
				}
				time.Sleep(time.Second)
			}
		}()
	}
	url := &st.cfg.QueueURL
	remove := func(m string) {
		// A finished message must be removed even while shutting down.
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if _, err := q.DeleteMessage(c, &sqs.DeleteMessageInput{QueueUrl: url, ReceiptHandle: &m}); err != nil {
			slog.Error("delete failed, message will be delivered again", "err", err)
		}
	}
	for ctx.Err() == nil {
		out, err := q.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl: url, MaxNumberOfMessages: 10, WaitTimeSeconds: 5})
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("receive failed", "err", err)
				time.Sleep(time.Second)
			}
			continue
		}
		for _, msg := range out.Messages {
			if fault("ack_early") {
				remove(*msg.ReceiptHandle)
			}
			var r Result
			err := json.Unmarshal([]byte(aws.ToString(msg.Body)), &r)
			if err == nil {
				c, cancel := context.WithTimeout(ctx, 3*time.Second)
				err = st.applyResult(c, r)
				cancel()
			}
			if err != nil {
				// Not deleted: SQS delivers it again, and after too many
				// tries moves it to the dead-letter queue.
				slog.Error("result not applied", "match", r.Match, "err", err)
				continue
			}
			slog.Info("result applied", "match", r.Match)
			remove(*msg.ReceiptHandle)
		}
	}
}
