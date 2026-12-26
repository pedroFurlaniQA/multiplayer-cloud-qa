package main

import (
	"log"
	"os"
	"strconv"
	"time"
)

type Config struct {
	Table, QueueURL                string
	AWSEndpoint, SQSEndpoint       string
	SigningKey, JoinKey, ServerKey string
	AccessTTL, JoinTTL             time.Duration
	ServerTimeout, MatchMaxAge     time.Duration
	QueueEntryTTL                  time.Duration
	CreateTable                    bool
}

func loadConfig() Config {
	c := Config{
		Table:         env("TABLE", "game"),
		QueueURL:      must("RESULTS_QUEUE_URL"),
		AWSEndpoint:   os.Getenv("DYNAMODB_ENDPOINT"),
		SQSEndpoint:   os.Getenv("SQS_ENDPOINT"),
		SigningKey:    must("SIGNING_KEY"),
		JoinKey:       must("JOIN_KEY"),
		ServerKey:     must("SERVER_KEY"),
		AccessTTL:     seconds("ACCESS_TTL", 3600),
		JoinTTL:       seconds("JOIN_TTL", 60),
		ServerTimeout: seconds("SERVER_TIMEOUT", 6),
		MatchMaxAge:   seconds("MATCH_MAX_AGE", 90),
		QueueEntryTTL: seconds("QUEUE_ENTRY_TTL", 10),
		CreateTable:   os.Getenv("CREATE_TABLE") == "1",
	}
	if c.SigningKey == c.JoinKey {
		log.Fatal("SIGNING_KEY and JOIN_KEY must differ: game servers only get JOIN_KEY")
	}
	return c
}

// fault reports whether a planted bug is switched on. See docs/faults.md.
// Outside the lab the variable is not set and every check is false.
func fault(name string) bool { return os.Getenv("FAULT") == name }

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func must(k string) string {
	v := os.Getenv(k)
	if v == "" {
		log.Fatalf("%s is required", k)
	}
	return v
}

func seconds(k string, def int) time.Duration {
	n, err := strconv.Atoi(env(k, strconv.Itoa(def)))
	if err != nil || n <= 0 {
		log.Fatalf("%s must be a positive number of seconds", k)
	}
	return time.Duration(n) * time.Second
}
