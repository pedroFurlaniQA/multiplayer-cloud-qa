package main

import (
	"context"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
)

// pairWithoutTransaction is the planted bug "match_race": check-then-act with
// no conditions, the way matchmaking is often first written. The pause stands
// in for the network time to a real database and widens the race window.
func (st *Store) pairWithoutTransaction(ctx context.Context, a, b QueueEntry, srv Server) error {
	time.Sleep(50 * time.Millisecond)
	for _, w := range st.pairWrites(a, b, srv) {
		var err error
		switch {
		case w.Put != nil:
			_, err = st.db.PutItem(ctx, &dynamodb.PutItemInput{TableName: w.Put.TableName, Item: w.Put.Item})
		case w.Delete != nil:
			_, err = st.db.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: w.Delete.TableName, Key: w.Delete.Key})
		}
		if err != nil {
			return err
		}
	}
	return nil
}
