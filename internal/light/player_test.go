package light

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"twitter_read_play/internal/model"
)

func waitStatus(t *testing.T, p *Player, want string, timeout time.Duration) PlayerState {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st := p.Snapshot()
		if st.Status == want {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("status = %q, want %q (snapshot %+v)", p.Snapshot().Status, want, p.Snapshot())
	return PlayerState{}
}

func TestPlayerPlaysInOrder(t *testing.T) {
	p := &Player{status: statusIdle, index: -1}
	var mu sync.Mutex
	var got []string
	p.playFn = func(ctx context.Context, machineID, text string) error {
		mu.Lock()
		got = append(got, text)
		mu.Unlock()
		return nil
	}

	tweets := []model.Tweet{
		{ID: "3", Text: "newest"},
		{ID: "2", Text: "middle"},
		{ID: "1", Text: "oldest"},
	}
	p.Play(tweets, "m1")
	waitStatus(t, p, statusDone, 5*time.Second)

	mu.Lock()
	defer mu.Unlock()
	want := []string{"newest", "middle", "oldest"}
	if len(got) != len(want) {
		t.Fatalf("played %d items, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("played[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestPlayerPlayFrom(t *testing.T) {
	p := &Player{status: statusIdle, index: -1}
	var mu sync.Mutex
	var got []string
	p.playFn = func(ctx context.Context, machineID, text string) error {
		mu.Lock()
		got = append(got, text)
		mu.Unlock()
		return nil
	}
	tweets := []model.Tweet{
		{ID: "3", Text: "newest"},
		{ID: "2", Text: "middle"},
		{ID: "1", Text: "oldest"},
	}
	p.PlayFrom(tweets, "m1", 1)
	waitStatus(t, p, statusDone, 5*time.Second)

	mu.Lock()
	defer mu.Unlock()
	want := []string{"middle", "oldest"}
	if len(got) != len(want) {
		t.Fatalf("played %d items, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("played[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestPlayerStop(t *testing.T) {
	p := &Player{status: statusIdle, index: -1}
	started := make(chan struct{})
	p.playFn = func(ctx context.Context, machineID, text string) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}

	p.Play([]model.Tweet{{ID: "1", Text: "hello"}}, "m1")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("playback did not start")
	}
	p.Stop()
	waitStatus(t, p, statusStopped, 2*time.Second)
}

func TestPlayerErrorStopsRound(t *testing.T) {
	p := &Player{status: statusIdle, index: -1}
	p.playFn = func(ctx context.Context, machineID, text string) error {
		return errors.New("device offline")
	}
	p.Play([]model.Tweet{{ID: "1", Text: "hello"}}, "m1")
	st := waitStatus(t, p, statusError, 2*time.Second)
	if st.Error != "device offline" {
		t.Fatalf("error = %q", st.Error)
	}
}

func TestPlayerSkipsEmptyText(t *testing.T) {
	p := &Player{status: statusIdle, index: -1}
	var played int
	p.playFn = func(ctx context.Context, machineID, text string) error {
		played++
		return nil
	}
	// 纯媒体推文（无可读文本）应跳过，不阻塞后续条目。
	p.Play([]model.Tweet{{ID: "2"}, {ID: "1", Text: "readable"}}, "m1")
	waitStatus(t, p, statusDone, 5*time.Second)
	if played != 1 {
		t.Fatalf("played %d items, want 1", played)
	}
}
