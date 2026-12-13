// Package jobs keeps track of print jobs: RFC 8011 states, the in-memory
// history used by Get-Jobs, and one-at-a-time processing (PRD F-I6).
package jobs

import (
	"context"
	"errors"
	"sync"
	"time"
)

// State is the IPP job-state enum (RFC 8011 §5.3.7).
type State int

const (
	Pending           State = 3
	PendingHeld       State = 4
	Processing        State = 5
	ProcessingStopped State = 6
	Canceled          State = 7
	Aborted           State = 8
	Completed         State = 9
)

// Terminal reports whether the job can't change state anymore.
func (s State) Terminal() bool { return s >= Canceled }

func (s State) String() string {
	switch s {
	case Pending:
		return "pending"
	case PendingHeld:
		return "pending-held"
	case Processing:
		return "processing"
	case ProcessingStopped:
		return "processing-stopped"
	case Canceled:
		return "canceled"
	case Aborted:
		return "aborted"
	case Completed:
		return "completed"
	}
	return "unknown"
}

// HistorySize is how many finished jobs Get-Jobs can still report.
const HistorySize = 100

// DocumentTimeout aborts a Create-Job that never receives its document.
var DocumentTimeout = 5 * time.Minute

// Job is a snapshot of one print job.
type Job struct {
	ID         int
	Name       string
	User       string
	ClientAddr string
	Format     string // detected format of the received document
	State      State
	Reasons    []string // job-state-reasons
	Message    string   // job-state-message
	Created    time.Time
	Processing time.Time
	Completed  time.Time
	Pages      int   // pages in the saved PDF, 0 if unknown
	Size       int64 // bytes received
	File       string
	HasDoc     bool // a document was received (or is being received)
}

type entry struct {
	Job
	cancel context.CancelFunc
	timer  *time.Timer
}

// Errors returned by Manager.
var (
	ErrNotFound    = errors.New("job not found")
	ErrNotPossible = errors.New("not possible in the job's current state")
	ErrClosed      = errors.New("printer is shutting down")
)

// Manager owns all jobs.
type Manager struct {
	mu     sync.Mutex
	nextID int
	order  []int // job ids, oldest first
	byID   map[int]*entry
	closed bool

	proc     sync.Mutex // serializes document processing
	inFlight sync.WaitGroup

	// OnChange, if set, is called (without locks held) after a job changes
	// state. Used for console logging.
	OnChange func(Job)
}

// NewManager returns an empty manager.
func NewManager() *Manager {
	return &Manager{nextID: 1, byID: map[int]*entry{}}
}

// Create adds a pending job without a document yet.
func (m *Manager) Create(name, user, clientAddr string) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return Job{}, ErrClosed
	}
	e := &entry{Job: Job{
		ID:         m.nextID,
		Name:       name,
		User:       user,
		ClientAddr: clientAddr,
		State:      Pending,
		Reasons:    []string{"job-incoming"},
		Created:    time.Now(),
	}}
	m.nextID++
	m.byID[e.ID] = e
	m.order = append(m.order, e.ID)
	id := e.ID
	e.timer = time.AfterFunc(DocumentTimeout, func() {
		m.finish(id, Aborted, []string{"aborted-by-system"}, "no document received")
	})
	m.trim()
	return e.Job, nil
}

// trim drops the oldest finished jobs beyond HistorySize. Caller holds mu.
func (m *Manager) trim() {
	finished := 0
	for _, id := range m.order {
		if m.byID[id].State.Terminal() {
			finished++
		}
	}
	keep := m.order[:0]
	for _, id := range m.order {
		if finished > HistorySize && m.byID[id].State.Terminal() {
			delete(m.byID, id)
			finished--
			continue
		}
		keep = append(keep, id)
	}
	m.order = keep
}

// Get returns a snapshot of job id.
func (m *Manager) Get(id int) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.byID[id]
	if !ok {
		return Job{}, ErrNotFound
	}
	return e.Job, nil
}

// List returns jobs for Get-Jobs, newest first. which is "completed",
// "not-completed" or "all".
func (m *Manager) List(which string) []Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Job
	for i := len(m.order) - 1; i >= 0; i-- {
		j := m.byID[m.order[i]].Job
		switch which {
		case "completed":
			if !j.State.Terminal() {
				continue
			}
		case "all":
		default: // not-completed
			if j.State.Terminal() {
				continue
			}
		}
		out = append(out, j)
	}
	return out
}

// Counts returns the number of jobs waiting or processing, and whether one
// is processing right now.
func (m *Manager) Counts() (queued int, processing bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.byID {
		if !e.State.Terminal() {
			queued++
		}
		if e.State == Processing {
			processing = true
		}
	}
	return queued, processing
}

// Process runs fn as the job's document processing step: one job at a time,
// cancellable through Cancel. The job must be pending and must not have a
// document yet. fn returns the result that finishes the job.
func (m *Manager) Process(id int, fn func(ctx context.Context) Result) (Job, error) {
	m.mu.Lock()
	e, ok := m.byID[id]
	switch {
	case !ok:
		m.mu.Unlock()
		return Job{}, ErrNotFound
	case e.State.Terminal() || e.HasDoc:
		m.mu.Unlock()
		return e.Job, ErrNotPossible
	case m.closed:
		m.mu.Unlock()
		return e.Job, ErrClosed
	}
	if e.timer != nil {
		e.timer.Stop()
	}
	e.HasDoc = true
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	m.inFlight.Add(1)
	m.mu.Unlock()
	defer m.inFlight.Done()
	defer cancel()

	m.proc.Lock()
	defer m.proc.Unlock()
	if ctx.Err() != nil { // canceled while waiting for its turn
		return m.finishWith(id, canceledResult), nil
	}
	m.update(id, func(j *Job) {
		if !j.State.Terminal() {
			j.State = Processing
			j.Reasons = []string{"job-printing"}
			j.Processing = time.Now()
		}
	})
	r := fn(ctx)
	if ctx.Err() != nil && r.State != Completed {
		r = canceledResult
	}
	return m.finishWith(id, r), nil
}

var canceledResult = Result{State: Canceled, Reasons: []string{"job-canceled-by-user"}, Message: "canceled"}

// Result is the outcome of processing a document.
type Result struct {
	State   State // Completed, Aborted or Canceled
	Reasons []string
	Message string
	Format  string
	Pages   int
	Size    int64
	File    string
}

func (m *Manager) finishWith(id int, r Result) Job {
	var snap Job
	m.update(id, func(j *Job) {
		if j.State.Terminal() {
			snap = *j
			return
		}
		j.State = r.State
		j.Reasons = r.Reasons
		j.Message = r.Message
		j.Format = r.Format
		j.Pages = r.Pages
		j.Size = r.Size
		j.File = r.File
		j.Completed = time.Now()
		snap = *j
	})
	return snap
}

// SetFormat records the detected format while the job is still processing.
func (m *Manager) SetFormat(id int, format string) {
	m.update(id, func(j *Job) { j.Format = format })
}

// Close finishes a pending job that has no document (Close-Job, or
// Send-Document with last-document=true and no data).
func (m *Manager) Close(id int) (Job, error) {
	m.mu.Lock()
	e, ok := m.byID[id]
	if !ok {
		m.mu.Unlock()
		return Job{}, ErrNotFound
	}
	hasDoc, state := e.HasDoc, e.State
	m.mu.Unlock()
	if hasDoc || state.Terminal() {
		return m.Get(id)
	}
	j := m.finish(id, Aborted, []string{"aborted-by-system"}, "job closed without a document")
	return j, nil
}

// Cancel cancels a job that hasn't finished yet.
func (m *Manager) Cancel(id int) (Job, error) {
	m.mu.Lock()
	e, ok := m.byID[id]
	if !ok {
		m.mu.Unlock()
		return Job{}, ErrNotFound
	}
	if e.State.Terminal() {
		j := e.Job
		m.mu.Unlock()
		return j, ErrNotPossible
	}
	if e.cancel != nil {
		// Processing: its fn sees ctx canceled and cleans up; Process then
		// records the canceled state.
		e.cancel()
		j := e.Job
		m.mu.Unlock()
		return j, nil
	}
	m.mu.Unlock()
	return m.finish(id, Canceled, []string{"job-canceled-by-user"}, "canceled"), nil
}

func (m *Manager) finish(id int, s State, reasons []string, msg string) Job {
	return m.finishWith(id, Result{State: s, Reasons: reasons, Message: msg})
}

// update applies fn to job id under the lock, then reports the change.
func (m *Manager) update(id int, fn func(*Job)) {
	m.mu.Lock()
	e, ok := m.byID[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	before := e.State
	fn(&e.Job)
	after := e.Job
	if after.State.Terminal() {
		if e.timer != nil {
			e.timer.Stop()
		}
		m.trim()
	}
	m.mu.Unlock()
	if m.OnChange != nil && before != after.State {
		m.OnChange(after)
	}
}

// Shutdown stops accepting new jobs and waits up to grace for jobs that are
// being processed. Pending jobs without a document are aborted. It reports
// whether everything finished in time.
func (m *Manager) Shutdown(grace time.Duration) bool {
	m.mu.Lock()
	m.closed = true
	var pending []int
	for id, e := range m.byID {
		if !e.State.Terminal() && !e.HasDoc {
			pending = append(pending, id)
		}
	}
	m.mu.Unlock()
	for _, id := range pending {
		m.finish(id, Aborted, []string{"aborted-by-system"}, "printer shut down")
	}
	done := make(chan struct{})
	go func() {
		m.inFlight.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(grace):
		return false
	}
}

// Closed reports whether Shutdown was called.
func (m *Manager) Closed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}
