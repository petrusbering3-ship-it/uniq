// Package tasks is the job queue: give Uniq a job, close the app, get told when
// it is done. Jobs run one at a time, in order, and survive a restart.
package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	Queued    = "queued"
	Running   = "running"
	Done      = "done"
	Failed    = "failed"
	Cancelled = "cancelled"
)

type Task struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Kind     string    `json:"kind"` // "prompt" or "command"
	Prompt   string    `json:"prompt,omitempty"`
	Command  string    `json:"command,omitempty"`
	Machine  string    `json:"machine,omitempty"`
	Status   string    `json:"status"`
	Output   string    `json:"output,omitempty"`
	Error    string    `json:"error,omitempty"`
	Created  time.Time `json:"created"`
	Started  time.Time `json:"started,omitempty"`
	Finished time.Time `json:"finished,omitempty"`
}

// Worker does the actual job. append adds output as it arrives.
type Worker func(ctx context.Context, t Task, append func(string)) error

type Queue struct {
	path     string
	work     Worker
	OnChange func(Task)

	mu      sync.Mutex
	list    []*Task
	wake    chan struct{}
	cancel  map[string]context.CancelFunc
	counter int
}

func Open(path string, w Worker) (*Queue, error) {
	q := &Queue{path: path, work: w, wake: make(chan struct{}, 1), cancel: map[string]context.CancelFunc{}}
	os.MkdirAll(filepath.Dir(path), 0o755)
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &q.list)
	}
	for _, t := range q.list {
		if t.Status == Running { // was cut off by a restart
			t.Status, t.Error = Queued, ""
		}
	}
	return q, nil
}

func (q *Queue) save() {
	b, _ := json.MarshalIndent(q.list, "", " ")
	tmp := q.path + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, q.path)
	}
}

func (q *Queue) changed(t *Task) {
	q.save()
	if q.OnChange != nil {
		cp := *t
		go q.OnChange(cp)
	}
}

func (q *Queue) Add(t Task) (Task, error) {
	if t.Kind != "prompt" && t.Kind != "command" {
		return t, errors.New(`kind must be "prompt" or "command"`)
	}
	if t.Kind == "prompt" && t.Prompt == "" || t.Kind == "command" && t.Command == "" {
		return t, errors.New("nothing to do")
	}
	q.mu.Lock()
	q.counter++
	t.ID = fmt.Sprintf("t%d-%d", time.Now().Unix(), q.counter)
	t.Status, t.Created = Queued, time.Now()
	if t.Title == "" {
		t.Title = t.Prompt + t.Command
		if len(t.Title) > 60 {
			t.Title = strings.ToValidUTF8(t.Title[:60], "") + "…" // no half letters (æ, ø, å)
		}
	}
	stored := t // the worker changes the stored copy; t stays ours to return
	q.list = append(q.list, &stored)
	if len(q.list) > 200 { // keep the newest 200
		q.list = q.list[len(q.list)-200:]
	}
	q.changed(&stored)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return t, nil
}

func (q *Queue) List() []Task {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Task, len(q.list))
	for i, t := range q.list {
		out[len(q.list)-1-i] = *t // newest first
	}
	return out
}

func (q *Queue) Cancel(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, t := range q.list {
		if t.ID != id {
			continue
		}
		switch t.Status {
		case Queued:
			t.Status, t.Finished = Cancelled, time.Now()
			q.changed(t)
			return nil
		case Running:
			if c := q.cancel[id]; c != nil {
				c()
			}
			return nil
		}
		return fmt.Errorf("task %s is already %s", id, t.Status)
	}
	return fmt.Errorf("no task %s", id)
}

func (q *Queue) next() *Task {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, t := range q.list {
		if t.Status == Queued {
			t.Status, t.Started = Running, time.Now()
			q.changed(t)
			return t
		}
	}
	return nil
}

// Run processes jobs until ctx ends.
func (q *Queue) Run(ctx context.Context) {
	for {
		t := q.next()
		if t == nil {
			select {
			case <-ctx.Done():
				return
			case <-q.wake:
				continue
			case <-time.After(5 * time.Second):
				continue
			}
		}
		tctx, cancel := context.WithCancel(ctx)
		q.mu.Lock()
		q.cancel[t.ID] = cancel
		snapshot := *t
		q.mu.Unlock()
		err := q.work(tctx, snapshot, func(s string) {
			q.mu.Lock()
			t.Output += s
			if len(t.Output) > 200_000 {
				t.Output = strings.ToValidUTF8(t.Output[len(t.Output)-200_000:], "")
			}
			q.mu.Unlock()
		})
		q.mu.Lock()
		delete(q.cancel, t.ID)
		t.Finished = time.Now()
		switch {
		case ctx.Err() != nil:
			// Uniq is shutting down: run it again after the restart
			t.Status, t.Started, t.Finished, t.Output = Queued, time.Time{}, time.Time{}, ""
		case tctx.Err() != nil:
			t.Status = Cancelled
		case err != nil:
			t.Status, t.Error = Failed, err.Error()
		default:
			t.Status = Done
		}
		q.changed(t)
		q.mu.Unlock()
		cancel()
		if ctx.Err() != nil {
			return
		}
	}
}
