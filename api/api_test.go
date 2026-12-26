package main

import (
	"strings"
	"testing"
	"time"
)

func TestTokenRoundTripAndRejections(t *testing.T) {
	key, now := []byte("k1"), time.Unix(1000, 0)
	good := signToken(key, Claims{Typ: "access", Sub: "p", Exp: 1010})
	if c, err := verifyToken(key, good, "access", now); err != nil || c.Sub != "p" {
		t.Fatalf("valid token refused: %v", err)
	}
	body, sig, _ := strings.Cut(good, ".")
	other, _, _ := strings.Cut(signToken(key, Claims{Typ: "access", Sub: "q", Exp: 1010}), ".")
	cases := map[string]struct {
		key        []byte
		token, typ string
		now        time.Time
	}{
		"wrong key":       {[]byte("k2"), good, "access", now},
		"wrong type":      {key, good, "join", now},
		"swapped payload": {key, other + "." + sig, "access", now},
		"no signature":    {key, body, "access", now},
		"empty signature": {key, body + ".", "access", now},
		"empty":           {key, "", "access", now},
		"expires now":     {key, good, "access", time.Unix(1010, 0)},
	}
	for name, c := range cases {
		if _, err := verifyToken(c.key, c.token, c.typ, c.now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOutcome(t *testing.T) {
	ps := []string{"a", "b"}
	cases := []struct {
		name           string
		scores         map[string]int
		winner, reason string
	}{
		{"higher score", map[string]int{"a": 3, "b": 2}, "a", "score"},
		{"second seat", map[string]int{"a": 1, "b": 2}, "b", "score"},
		{"draw", map[string]int{"a": 2, "b": 2}, "", "draw"},
		{"only a came", map[string]int{"a": 0}, "a", "no_show"},
		{"only b came", map[string]int{"b": 0}, "b", "no_show"},
	}
	for _, c := range cases {
		if w, r := (Result{Scores: c.scores}).outcome(ps); w != c.winner || r != c.reason {
			t.Errorf("%s: got %q %q", c.name, w, r)
		}
	}
}

func TestResultMustMatchTheMatch(t *testing.T) {
	m := Match{Players: []string{"a", "b"}, Server: "s1"}
	ok := Result{Server: "s1", Scores: map[string]int{"a": 1, "b": 2}}
	if err := ok.check(m); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]Result{
		"stranger":     {Server: "s1", Scores: map[string]int{"a": 1, "z": 2}},
		"other server": {Server: "s2", Scores: map[string]int{"a": 1, "b": 2}},
		"no score":     {Server: "s1"},
	} {
		if r.check(m) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestChoosePair(t *testing.T) {
	q := []QueueEntry{
		{Player: "c", Ticket: "c", Enqueued: 30, Seen: 100}, {Player: "a", Ticket: "a", Enqueued: 10, Seen: 100},
		{Player: "b", Ticket: "b", Enqueued: 20, Seen: 100}, {Player: "d", Ticket: "d", Enqueued: 40, Seen: 100},
		{Player: "gone", Ticket: "gone", Enqueued: 5, Seen: -9999},
	}
	pick := func(ticket string, now int64) string {
		if _, foe := choosePair(q, ticket, now, 1000); foe != nil {
			return foe.Player
		}
		return "-"
	}
	for _, c := range []struct {
		ticket string
		now    int64
		want   string
	}{
		{"a", 100, "b"}, {"c", 100, "d"}, // the older of each pair moves
		{"b", 100, "-"}, {"d", 100, "-"}, // the younger waits
		{"nobody", 100, "-"},
	} {
		if got := pick(c.ticket, c.now); got != c.want {
			t.Errorf("%s at %d: got %s, want %s", c.ticket, c.now, got, c.want)
		}
	}
	for i := range q {
		q[i].Seen += patience
	}
	if got := pick("b", patience+100); got != "a" {
		t.Errorf("the younger one must move after waiting, got %s", got)
	}
}
