package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// One table:
//
//	PLAYER#id    / PROFILE   account, totals; in the "board" index by points
//	PLAYER#id    / CURRENT   the player's last ticket
//	QUEUE        / playerId  one entry per waiting player
//	TICKET#id    / TICKET    what the player polls
//	MATCH#id     / MATCH     the match and its final score
//	SLOT#server  / number    one per match in progress on that server
//	SERVERS      / serverId  the fleet
//
// A server's free room is not a counter. A counter would be one item written
// by every match that starts or ends, and concurrent transactions on one item
// cancel each other. Each match takes a slot item of its own instead.
//
// Anything that spans items goes through TransactWriteItems, so several API
// instances can run side by side without a lock.
type Store struct {
	db  *dynamodb.Client
	cfg Config
}

type Player struct {
	ID         string `dynamodbav:"id"`
	Name       string `dynamodbav:"name"`
	SecretHash string `dynamodbav:"secretHash"`
	Points     int    `dynamodbav:"points"`
	Wins       int    `dynamodbav:"wins"`
	Draws      int    `dynamodbav:"draws"`
	Losses     int    `dynamodbav:"losses"`
}

type QueueEntry struct {
	Player   string `dynamodbav:"SK"`
	Name     string `dynamodbav:"name"`
	Ticket   string `dynamodbav:"ticket"`
	Enqueued int64  `dynamodbav:"enqueued"`
	Seen     int64  `dynamodbav:"seen"`
}

type Ticket struct {
	ID     string `dynamodbav:"id"`
	Player string `dynamodbav:"player"`
	Name   string `dynamodbav:"name"`
	Status string `dynamodbav:"status"`
	Match  string `dynamodbav:"match"`
	Seat   int    `dynamodbav:"seat"`
	Addr   string `dynamodbav:"addr"`
}

type Match struct {
	ID      string         `dynamodbav:"id"`
	Players []string       `dynamodbav:"players"`
	Server  string         `dynamodbav:"server"`
	Slot    int            `dynamodbav:"slot"`
	Status  string         `dynamodbav:"status"`
	Created int64          `dynamodbav:"created"`
	Scores  map[string]int `dynamodbav:"scores"`
	Winner  string         `dynamodbav:"winner"`
	Reason  string         `dynamodbav:"reason"`
}

type Server struct {
	ID       string  `dynamodbav:"SK"`
	Addr     string  `dynamodbav:"addr"`
	Capacity int     `dynamodbav:"capacity"`
	Active   int     `dynamodbav:"active"`
	Seen     int64   `dynamodbav:"seen"`
	Draining bool    `dynamodbav:"draining"`
	TickP99  float64 `dynamodbav:"tickP99"`
	Peers    int     `dynamodbav:"peers"`
}

var errNotFound = errors.New("not found")

type item = map[string]types.AttributeValue

func s(v string) types.AttributeValue { return &types.AttributeValueMemberS{Value: v} }
func key(pk, sk string) item          { return item{"PK": s(pk), "SK": s(sk)} }

func vals(m map[string]any) item {
	out, err := attributevalue.MarshalMap(m)
	if err != nil {
		panic(err)
	}
	return out
}

func record(pk, sk string, v any) item {
	out, err := attributevalue.MarshalMap(v)
	if err != nil {
		panic(err)
	}
	out["PK"], out["SK"] = s(pk), s(sk)
	return out
}

func (st *Store) createTable(ctx context.Context) error {
	str, num := types.ScalarAttributeTypeS, types.ScalarAttributeTypeN
	_, err := st.db.CreateTable(ctx, &dynamodb.CreateTableInput{
		TableName:   &st.cfg.Table,
		BillingMode: types.BillingModePayPerRequest,
		AttributeDefinitions: []types.AttributeDefinition{
			{AttributeName: aws.String("PK"), AttributeType: str},
			{AttributeName: aws.String("SK"), AttributeType: str},
			{AttributeName: aws.String("board"), AttributeType: str},
			{AttributeName: aws.String("points"), AttributeType: num},
		},
		KeySchema: []types.KeySchemaElement{
			{AttributeName: aws.String("PK"), KeyType: types.KeyTypeHash},
			{AttributeName: aws.String("SK"), KeyType: types.KeyTypeRange},
		},
		GlobalSecondaryIndexes: []types.GlobalSecondaryIndex{{
			IndexName: aws.String("board"),
			KeySchema: []types.KeySchemaElement{
				{AttributeName: aws.String("board"), KeyType: types.KeyTypeHash},
				{AttributeName: aws.String("points"), KeyType: types.KeyTypeRange},
			},
			Projection: &types.Projection{ProjectionType: types.ProjectionTypeAll},
		}},
	})
	var exists *types.ResourceInUseException
	if errors.As(err, &exists) {
		return nil
	}
	return err
}

func (st *Store) get(ctx context.Context, pk, sk string, out any) error {
	r, err := st.db.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &st.cfg.Table, Key: key(pk, sk), ConsistentRead: aws.Bool(true),
	})
	if err != nil {
		return err
	}
	if r.Item == nil {
		return errNotFound
	}
	return attributevalue.UnmarshalMap(r.Item, out)
}

// queryAll reads a whole partition, following pages.
func (st *Store) queryAll(ctx context.Context, pk string, out any) error {
	var items []item
	p := dynamodb.NewQueryPaginator(st.db, &dynamodb.QueryInput{
		TableName: &st.cfg.Table, ConsistentRead: aws.Bool(true),
		KeyConditionExpression:    aws.String("PK = :p"),
		ExpressionAttributeValues: item{":p": s(pk)},
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		items = append(items, page.Items...)
	}
	return attributevalue.UnmarshalListOfMaps(items, out)
}

func (st *Store) put(ctx context.Context, it item, cond string) error {
	in := &dynamodb.PutItemInput{TableName: &st.cfg.Table, Item: it}
	if cond != "" {
		in.ConditionExpression = &cond
	}
	_, err := st.db.PutItem(ctx, in)
	return err
}

func isConditional(err error) bool {
	var c *types.ConditionalCheckFailedException
	return errors.As(err, &c)
}

func isCancelled(err error) bool {
	var c *types.TransactionCanceledException
	var k *types.TransactionConflictException
	return errors.As(err, &c) || errors.As(err, &k)
}

func (st *Store) createPlayer(ctx context.Context, p Player) error {
	it := record("PLAYER#"+p.ID, "PROFILE", p)
	it["board"] = s("ALL")
	return st.put(ctx, it, "attribute_not_exists(PK)")
}

func (st *Store) player(ctx context.Context, id string) (p Player, err error) {
	err = st.get(ctx, "PLAYER#"+id, "PROFILE", &p)
	return
}

func (st *Store) match(ctx context.Context, id string) (m Match, err error) {
	err = st.get(ctx, "MATCH#"+id, "MATCH", &m)
	return
}

func (st *Store) ticket(ctx context.Context, id string) (t Ticket, err error) {
	err = st.get(ctx, "TICKET#"+id, "TICKET", &t)
	return
}

func (st *Store) leaderboard(ctx context.Context, limit int32) ([]Player, error) {
	r, err := st.db.Query(ctx, &dynamodb.QueryInput{
		TableName: &st.cfg.Table, IndexName: aws.String("board"),
		KeyConditionExpression:    aws.String("board = :b"),
		ExpressionAttributeValues: item{":b": s("ALL")},
		ScanIndexForward:          aws.Bool(false), Limit: &limit,
	})
	if err != nil {
		return nil, err
	}
	out := []Player{}
	return out, attributevalue.UnmarshalListOfMaps(r.Items, &out)
}

// enqueue is idempotent. A player who is waiting gets the same ticket, and a
// player whose match is still on gets the ticket of that match, so a client
// that lost the reply, or crashed, can simply ask again.
func (st *Store) enqueue(ctx context.Context, player, name string) (Ticket, error) {
	for attempt := 0; ; attempt++ {
		var cur struct {
			Ticket string `dynamodbav:"ticket"`
		}
		err := st.get(ctx, "PLAYER#"+player, "CURRENT", &cur)
		if err == nil {
			t, usable, err := st.stillValid(ctx, cur.Ticket, player)
			if err != nil || usable {
				return t, err
			}
		} else if !errors.Is(err, errNotFound) {
			return Ticket{}, err
		}
		now := time.Now().UnixMilli()
		t := Ticket{ID: newID(), Player: player, Name: name, Status: "waiting"}
		e := QueueEntry{Player: player, Name: name, Ticket: t.ID, Enqueued: now, Seen: now}
		tb := &st.cfg.Table
		_, err = st.db.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: []types.TransactWriteItem{
			{Put: &types.Put{TableName: tb, Item: record("QUEUE", player, e),
				ConditionExpression: aws.String("attribute_not_exists(PK)")}},
			{Put: &types.Put{TableName: tb, Item: record("TICKET#"+t.ID, "TICKET", t)}},
			{Put: &types.Put{TableName: tb, Item: record("PLAYER#"+player, "CURRENT", map[string]string{"ticket": t.ID})}},
		}})
		// Cancelled means another call by the same player got in first.
		if err == nil || !isCancelled(err) || attempt == 4 {
			return t, err
		}
	}
}

// stillValid tells whether the player's last ticket is waiting in the queue
// or belongs to a match that has not ended.
func (st *Store) stillValid(ctx context.Context, id, player string) (Ticket, bool, error) {
	t, err := st.ticket(ctx, id)
	if err != nil {
		return t, false, err
	}
	if t.Status == "waiting" {
		var e QueueEntry
		err := st.get(ctx, "QUEUE", player, &e)
		if errors.Is(err, errNotFound) {
			// Either they left the queue or were matched just now.
			if t, err = st.ticket(ctx, id); err != nil || t.Status == "waiting" {
				return t, false, err
			}
		} else {
			return t, err == nil && e.Ticket == id, err
		}
	}
	m, err := st.match(ctx, t.Match)
	return t, err == nil && m.Status == "active", err
}

func (st *Store) leaveQueue(ctx context.Context, player string) error {
	_, err := st.db.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &st.cfg.Table, Key: key("QUEUE", player)})
	return err
}

// touch keeps a queue entry alive. A player who stops polling is skipped by
// the matchmaker, so nobody is paired with someone who closed the game.
func (st *Store) touch(ctx context.Context, player string) error {
	_, err := st.db.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &st.cfg.Table, Key: key("QUEUE", player),
		ConditionExpression:       aws.String("attribute_exists(PK)"),
		UpdateExpression:          aws.String("SET seen = :n"),
		ExpressionAttributeValues: vals(map[string]any{":n": time.Now().UnixMilli()}),
	})
	if isConditional(err) || isCancelled(err) { // being matched right now
		return nil
	}
	return err
}

// tryMatch pairs the ticket with another waiting player, if there is one and
// a server has room. Losing a race is normal: the caller simply polls again.
func (st *Store) tryMatch(ctx context.Context, t Ticket) error {
	for attempt := 0; attempt < 3; attempt++ {
		var queue []QueueEntry
		if err := st.queryAll(ctx, "QUEUE", &queue); err != nil {
			return err
		}
		me, foe := choosePair(queue, t.ID, time.Now().UnixMilli(), st.cfg.QueueEntryTTL.Milliseconds())
		if foe == nil {
			return nil
		}
		srv, err := st.pickServer(ctx)
		if err != nil || srv == nil {
			return err
		}
		if fault("match_race") {
			return st.pairWithoutTransaction(ctx, *me, *foe, *srv)
		}
		err = st.pair(ctx, *me, *foe, *srv)
		if err == nil || !isCancelled(err) {
			return err
		}
		time.Sleep(time.Duration(5+rand.IntN(20)) * time.Millisecond)
	}
	return nil
}

// patience is how long a player lets the other half of the pair take the lead.
const patience = 2000

// choosePair lines the queue up by arrival and cuts it in twos. The older one
// of each pair makes the move, so players who poll at the same time work on
// different pairs instead of fighting for the same opponent. If the older one
// has stopped polling, the younger one moves after a short wait.
func choosePair(queue []QueueEntry, ticket string, now, ttl int64) (me, foe *QueueEntry) {
	live := make([]QueueEntry, 0, len(queue))
	for _, e := range queue {
		if e.Ticket == ticket || now-e.Seen < ttl {
			live = append(live, e)
		}
	}
	sort.Slice(live, func(i, j int) bool {
		if live[i].Enqueued != live[j].Enqueued {
			return live[i].Enqueued < live[j].Enqueued
		}
		return live[i].Player < live[j].Player
	})
	for i := range live {
		if live[i].Ticket != ticket {
			continue
		}
		other := i ^ 1
		if other >= len(live) || (i%2 == 1 && now-live[i].Enqueued < patience) {
			return &live[i], nil
		}
		return &live[i], &live[other]
	}
	return nil, nil
}

func (st *Store) pickServer(ctx context.Context) (*Server, error) {
	var all []Server
	if err := st.queryAll(ctx, "SERVERS", &all); err != nil {
		return nil, err
	}
	var best *Server
	oldest := time.Now().Add(-st.cfg.ServerTimeout).UnixMilli()
	for i, v := range all {
		if v.Draining || v.Seen < oldest || v.Active >= v.Capacity {
			continue
		}
		if best == nil || v.Active < best.Active {
			best = &all[i]
		}
	}
	return best, nil
}

func (st *Store) pairWrites(a, b QueueEntry, srv Server) []types.TransactWriteItem {
	tb := &st.cfg.Table
	m := Match{ID: newID(), Players: []string{a.Player, b.Player}, Server: srv.ID,
		Slot: rand.IntN(srv.Capacity), Status: "active", Created: time.Now().UnixMilli()}
	leave := func(e QueueEntry) types.TransactWriteItem {
		return types.TransactWriteItem{Delete: &types.Delete{TableName: tb, Key: key("QUEUE", e.Player),
			ConditionExpression: aws.String("ticket = :t"), ExpressionAttributeValues: item{":t": s(e.Ticket)}}}
	}
	seat := func(e QueueEntry, n int) types.TransactWriteItem {
		t := Ticket{ID: e.Ticket, Player: e.Player, Name: e.Name, Status: "matched", Match: m.ID, Seat: n, Addr: srv.Addr}
		return types.TransactWriteItem{Put: &types.Put{TableName: tb, Item: record("TICKET#"+t.ID, "TICKET", t)}}
	}
	return []types.TransactWriteItem{
		leave(a), leave(b), seat(a, 0), seat(b, 1),
		{Put: &types.Put{TableName: tb, Item: record("MATCH#"+m.ID, "MATCH", m)}},
		// Fails if the slot is taken, so a server never goes over capacity.
		{Put: &types.Put{TableName: tb, Item: record("SLOT#"+srv.ID, slotKey(m.Slot), m),
			ConditionExpression: aws.String("attribute_not_exists(PK)")}},
	}
}

func slotKey(n int) string { return fmt.Sprintf("%05d", n) }

func (st *Store) pair(ctx context.Context, a, b QueueEntry, srv Server) error {
	_, err := st.db.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: st.pairWrites(a, b, srv)})
	return err
}

// heartbeat registers the server on the first call and refreshes it after.
// It returns how many matches the API still considers assigned to it, which
// is what a draining server waits on before it exits.
func (st *Store) heartbeat(ctx context.Context, v Server) (int, error) {
	var slots []Match
	if err := st.queryAll(ctx, "SLOT#"+v.ID, &slots); err != nil {
		return 0, err
	}
	v.Active, v.Seen = len(slots), time.Now().UnixMilli()
	return v.Active, st.put(ctx, record("SERVERS", v.ID, v), "")
}
