// Command api is the backend of the game. The same binary runs as the HTTP
// API or, with "worker", as the consumer of match results.
package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

func main() {
	mode := "api"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	if mode == "healthcheck" { // the image has no shell and no curl
		r, err := http.Get("http://127.0.0.1:8080/healthz")
		if err != nil || r.StatusCode != 200 {
			os.Exit(1)
		}
		return
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if f := os.Getenv("FAULT"); f != "" {
		slog.Warn("PLANTED BUG ACTIVE", "fault", f)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	cfg := loadConfig()
	awsCfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		log.Fatal(err)
	}
	// Empty endpoints mean the real AWS. Locally they point at the emulators.
	st := &Store{cfg: cfg, db: dynamodb.NewFromConfig(awsCfg, func(o *dynamodb.Options) {
		if cfg.AWSEndpoint != "" {
			o.BaseEndpoint = &cfg.AWSEndpoint
		}
	})}
	q := sqs.NewFromConfig(awsCfg, func(o *sqs.Options) {
		if cfg.SQSEndpoint != "" {
			o.BaseEndpoint = &cfg.SQSEndpoint
		}
	})

	if cfg.CreateTable {
		for i := 0; ; i++ {
			if err = st.createTable(ctx); err == nil {
				break
			}
			if i == 20 {
				log.Fatal(err)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	if mode == "worker" {
		slog.Info("worker started")
		runWorker(ctx, st, q)
		return
	}

	srv := &http.Server{Addr: ":8080", Handler: newHandler(st, func(c context.Context, body string) error {
		_, err := q.SendMessage(c, &sqs.SendMessageInput{QueueUrl: aws.String(cfg.QueueURL), MessageBody: &body})
		return err
	}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()
	slog.Info("api started", "addr", srv.Addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
