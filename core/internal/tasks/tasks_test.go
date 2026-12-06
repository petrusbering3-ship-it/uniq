package tasks

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// A job cut off by shutdown goes back in the queue, so it runs after a restart.
func TestShutdownRequeues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	started := make(chan struct{})
	q, _ := Open(path, func(ctx context.Context, _ Task, _ func(string)) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { q.Run(ctx); close(done) }()
	added, err := q.Add(Task{Kind: "command", Command: "sleep 100"})
	if err != nil || added.Status != Queued {
		t.Fatalf("add: %+v %v", added, err)
	}
	<-started
	stop()
	<-done
	q2, _ := Open(path, nil)
	if l := q2.List(); len(l) != 1 || l[0].Status != Queued {
		t.Fatalf("after restart: %+v", l)
	}
}

func TestCancelRunning(t *testing.T) {
	started := make(chan struct{})
	q, _ := Open(filepath.Join(t.TempDir(), "tasks.json"), func(ctx context.Context, _ Task, out func(string)) error {
		out("hi")
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go q.Run(ctx)
	a, _ := q.Add(Task{Kind: "prompt", Prompt: "x"})
	<-started
	if err := q.Cancel(a.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if l := q.List(); l[0].Status == Cancelled {
			if l[0].Output != "hi" {
				t.Fatalf("output %q", l[0].Output)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("not cancelled")
}
