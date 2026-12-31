package backoff

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWaitUsesHookAndHonorsContext(t *testing.T) {
	var got time.Duration
	if err := Wait(context.Background(), func(d time.Duration) { got = d }, 2*time.Second); err != nil {
		t.Fatalf("Wait hook failed: %v", err)
	}
	if got != 2*time.Second {
		t.Fatalf("hook duration = %s, want 2s", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	if err := Wait(ctx, func(time.Duration) { called = true }, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if called {
		t.Fatal("hook ran after context cancellation")
	}

	if err := Wait(context.Background(), nil, time.Millisecond); err != nil {
		t.Fatalf("Wait without hook failed: %v", err)
	}
}

func TestSleepHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("cancelled sleep waited %s", elapsed)
	}
	if err := Sleep(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("short sleep failed: %v", err)
	}
}
