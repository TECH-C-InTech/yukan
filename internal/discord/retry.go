package discord

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/bwmarrin/discordgo"
)

const postAttempts = 3

func retryable(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	var restErr *discordgo.RESTError
	if errors.As(err, &restErr) && restErr.Response != nil {
		return restErr.Response.StatusCode >= http.StatusInternalServerError
	}
	return true
}

func postBackoff(attempt int) time.Duration {
	base := time.Second << (attempt - 1)
	return base + time.Duration(rand.Int64N(int64(base/2))) //nolint:gosec // リトライ分散用の乱数で暗号用途ではない
}

func retry(ctx context.Context, attempts int, backoff func(attempt int) time.Duration, do func() error) error {
	for attempt := 1; ; attempt++ {
		err := do()
		if err == nil || attempt >= attempts || !retryable(err) {
			return err
		}
		select {
		case <-time.After(backoff(attempt)):
		case <-ctx.Done():
			return err
		}
	}
}
