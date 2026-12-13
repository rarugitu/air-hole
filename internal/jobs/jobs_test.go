package jobs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestProcessCompletes(t *testing.T) {
	m := NewManager()
	var changes []State
	m.OnChange = func(j Job) { changes = append(changes, j.State) }
	j, _ := m.Create("Doc", "me", "10.0.0.2")
	if j.ID != 1 || j.State != Pending {
		t.Fatalf("unexpected new job %+v", j)
	}
	got, err := m.Process(j.ID, func(ctx context.Context) Result {
		return Result{State: Completed, Reasons: []string{"job-completed-successfully"}, Pages: 2, File: "/x.pdf"}
	})
	if err != nil || got.State != Completed || got.Pages != 2 || got.Completed.IsZero() {
		t.Fatalf("Process = %+v, %v", got, err)
	}
	if want := []State{Processing, Completed}; len(changes) != 2 || changes[0] != want[0] || changes[1] != want[1] {
		t.Errorf("state changes = %v, want %v", changes, want)
	}
	if _, err := m.Process(j.ID, func(context.Context) Result { return Result{} }); !errors.Is(err, ErrNotPossible) {
		t.Errorf("second document: err = %v, want ErrNotPossible", err)
	}
}

func TestCancelWhileProcessing(t *testing.T) {
	m := NewManager()
	j, _ := m.Create("Doc", "me", "")
	started := make(chan struct{})
	var res Job
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		res, _ = m.Process(j.ID, func(ctx context.Context) Result {
			close(started)
			<-ctx.Done()
			return Result{State: Aborted}
		})
	}()
	<-started
	if _, err := m.Cancel(j.ID); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if res.State != Canceled {
		t.Errorf("state = %v, want canceled", res.State)
	}
	if _, err := m.Cancel(j.ID); !errors.Is(err, ErrNotPossible) {
		t.Errorf("cancel finished job: err = %v", err)
	}
}

func TestCancelPendingAndClose(t *testing.T) {
	m := NewManager()
	a, _ := m.Create("a", "", "")
	b, _ := m.Create("b", "", "")
	if j, _ := m.Cancel(a.ID); j.State != Canceled {
		t.Errorf("cancel pending: %v", j.State)
	}
	if j, _ := m.Close(b.ID); j.State != Aborted {
		t.Errorf("close without document: %v", j.State)
	}
	if _, err := m.Get(99); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get(99) err = %v", err)
	}
}

func TestListAndHistory(t *testing.T) {
	m := NewManager()
	for i := 0; i < HistorySize+5; i++ {
		j, _ := m.Create("x", "", "")
		m.Process(j.ID, func(context.Context) Result { return Result{State: Completed} })
	}
	open, _ := m.Create("open", "", "")
	if got := len(m.List("completed")); got != HistorySize {
		t.Errorf("completed history = %d, want %d", got, HistorySize)
	}
	nc := m.List("not-completed")
	if len(nc) != 1 || nc[0].ID != open.ID {
		t.Errorf("not-completed = %+v", nc)
	}
	all := m.List("all")
	if all[0].ID != open.ID {
		t.Error("List must return newest first")
	}
	if q, p := m.Counts(); q != 1 || p {
		t.Errorf("Counts = %d, %v", q, p)
	}
}

func TestDocumentTimeout(t *testing.T) {
	old := DocumentTimeout
	DocumentTimeout = 20 * time.Millisecond
	defer func() { DocumentTimeout = old }()
	m := NewManager()
	j, _ := m.Create("late", "", "")
	time.Sleep(100 * time.Millisecond)
	if got, _ := m.Get(j.ID); got.State != Aborted {
		t.Errorf("state = %v, want aborted", got.State)
	}
}

func TestShutdown(t *testing.T) {
	m := NewManager()
	pending, _ := m.Create("p", "", "")
	busy, _ := m.Create("b", "", "")
	release := make(chan struct{})
	started := make(chan struct{})
	go m.Process(busy.ID, func(ctx context.Context) Result {
		close(started)
		<-release
		return Result{State: Completed}
	})
	<-started
	if m.Shutdown(30 * time.Millisecond) {
		t.Error("Shutdown should time out while a job is processing")
	}
	close(release)
	if !m.Shutdown(time.Second) {
		t.Error("Shutdown should finish once the job is done")
	}
	if j, _ := m.Get(pending.ID); j.State != Aborted {
		t.Errorf("pending job state = %v, want aborted", j.State)
	}
	if _, err := m.Create("new", "", ""); !errors.Is(err, ErrClosed) {
		t.Errorf("Create after shutdown: err = %v", err)
	}
}
