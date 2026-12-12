package discord

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func restError(status int) error {
	return fmt.Errorf("wrapped: %w", &discordgo.RESTError{Response: &http.Response{StatusCode: status}})
}

func noBackoff(int) time.Duration { return 0 }

func TestRetryable(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"500 はやり直す", restError(http.StatusInternalServerError), true},
		{"502 はやり直す", restError(http.StatusBadGateway), true},
		{"503 はやり直す", restError(http.StatusServiceUnavailable), true},
		{"400 はやり直さない", restError(http.StatusBadRequest), false},
		{"403 はやり直さない", restError(http.StatusForbidden), false},
		{"429 は discordgo に任せるのでやり直さない", restError(http.StatusTooManyRequests), false},
		{"タイムアウトはやり直す", context.DeadlineExceeded, true},
		{"接続のエラーはやり直す", errors.New("connection reset by peer"), true},
		{"キャンセルはやり直さない", context.Canceled, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := retryable(tt.err); got != tt.want {
				t.Errorf("retryable = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRetry(t *testing.T) {
	tests := []struct {
		name      string
		errs      []error
		wantCalls int
		wantErr   bool
	}{
		{"1回目で成功", []error{nil}, 1, false},
		{"2回失敗して3回目で成功", []error{restError(502), restError(503), nil}, 3, false},
		{"上限まで失敗", []error{restError(502), restError(502), restError(502), nil}, 3, true},
		{"やり直せないエラーはすぐ返す", []error{restError(403), nil}, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			err := retry(t.Context(), postAttempts, noBackoff, func() error {
				calls++
				return tt.errs[calls-1]
			})
			if calls != tt.wantCalls {
				t.Errorf("calls = %d, want %d", calls, tt.wantCalls)
			}
			if (err != nil) != tt.wantErr {
				t.Errorf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestRetryStopsWhenContextIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	err := retry(ctx, postAttempts, func(int) time.Duration { return time.Hour }, func() error {
		calls++
		cancel()
		return restError(502)
	})
	if calls != 1 || err == nil {
		t.Errorf("calls = %d, err = %v, want 1 call and an error", calls, err)
	}
}

func TestPostBackoffGrows(t *testing.T) {
	for attempt, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second} {
		got := postBackoff(attempt)
		if got < want || got >= want+want/2 {
			t.Errorf("postBackoff(%d) = %s, want [%s, %s)", attempt, got, want, want+want/2)
		}
	}
}
