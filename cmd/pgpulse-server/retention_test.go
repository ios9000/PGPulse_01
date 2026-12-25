package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunRetention(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("not positive keeps everything", func(t *testing.T) {
		for _, days := range []int{0, -1} {
			var calls atomic.Int32
			done := make(chan struct{})
			go func() {
				runRetention(context.Background(), logger, "test", days, time.Millisecond,
					func(context.Context, time.Duration) (int64, error) {
						calls.Add(1)
						return 0, nil
					})
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatalf("days=%d: runRetention did not return", days)
			}
			if n := calls.Load(); n != 0 {
				t.Errorf("days=%d: cleanup called %d times, want 0", days, n)
			}
		}
	})

	t.Run("runs at startup, repeats, survives errors, stops on cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var calls atomic.Int32
		var gotOlderThan atomic.Int64
		third := make(chan struct{})
		done := make(chan struct{})
		go func() {
			runRetention(ctx, logger, "test", 90, time.Millisecond,
				func(_ context.Context, olderThan time.Duration) (int64, error) {
					gotOlderThan.Store(int64(olderThan))
					switch calls.Add(1) {
					case 1:
						return 0, errors.New("boom")
					case 3:
						close(third)
					}
					return 1, nil
				})
			close(done)
		}()

		select {
		case <-third:
		case <-time.After(2 * time.Second):
			t.Fatal("cleanup was not called three times")
		}
		if got, want := time.Duration(gotOlderThan.Load()), 90*24*time.Hour; got != want {
			t.Errorf("olderThan = %v, want %v", got, want)
		}

		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("runRetention did not stop after cancel")
		}
	})
}
