package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"listingboard/internal/store"
	"listingboard/internal/worker"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL is required")
	}
	pause, err := stepPause(os.Getenv("STEP_PAUSE"))
	if err != nil {
		log.Fatal(err)
	}
	st, err := store.OpenRetry(dsn, 60*time.Second)
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	w := &worker.Worker{
		Store:   st,
		DataDir: env("DATA_DIR", "data"),
		Pause:   pause,
		Poll:    500 * time.Millisecond,
	}
	log.Printf("worker started, step pause %s", pause)
	w.Run(ctx)
}

func stepPause(value string) (time.Duration, error) {
	if value == "" {
		return 2 * time.Second, nil
	}
	pause, err := time.ParseDuration(value)
	if err != nil {
		return 0, err
	}
	if pause < 0 {
		return 0, fmt.Errorf("STEP_PAUSE must not be negative: %s", value)
	}
	return pause, nil
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
