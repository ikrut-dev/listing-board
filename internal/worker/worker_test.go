package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"listingboard/internal/board"
)

func TestProcessTicksOneStepPerSaveThenSucceeds(t *testing.T) {
	w, st := newTestWorker(t, 20*time.Millisecond)
	job := st.add(t, w.DataDir, "run-1", true)

	began := time.Now()
	if err := w.Process(context.Background(), job.ID); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(began); elapsed < 2*w.Pause {
		t.Fatalf("took %s, want at least two pauses of %s", elapsed, w.Pause)
	}
	want := []struct {
		status string
		states [3]string
	}{
		{"running", [3]string{"done", "pending", "pending"}},
		{"running", [3]string{"done", "done", "pending"}},
		{"running", [3]string{"done", "done", "done"}},
		{"success", [3]string{"done", "done", "done"}},
	}
	saves := st.saved()
	if len(saves) != len(want) {
		t.Fatalf("%d saves, want %d", len(saves), len(want))
	}
	for i, save := range saves {
		if save.Status != want[i].status || states(save) != want[i].states || save.RunID != "run-1" {
			t.Fatalf("save %d is %s %v runId %q, want %s %v runId run-1", i, save.Status, states(save), save.RunID, want[i].status, want[i].states)
		}
	}
}

func TestProcessContinuesFromTheFirstPendingStep(t *testing.T) {
	w, st := newTestWorker(t, time.Millisecond)
	job := st.add(t, w.DataDir, "run-1", true)
	job.Checklist[0].State = board.StepDone
	st.put(job)

	if err := w.Process(context.Background(), job.ID); err != nil {
		t.Fatal(err)
	}
	saves := st.saved()
	if len(saves) != 3 {
		t.Fatalf("%d saves, want 3 (two steps and success)", len(saves))
	}
	if got := states(saves[0]); got != [3]string{"done", "done", "pending"} {
		t.Fatalf("first save %v, want the second step ticked", got)
	}
	if final := st.get(job.ID); final.Status != "success" || final.RunID != "run-1" {
		t.Fatalf("final %s runId %q", final.Status, final.RunID)
	}
}

func TestProcessFailsWhenTheBrochureIsMissing(t *testing.T) {
	w, st := newTestWorker(t, time.Millisecond)
	job := st.add(t, w.DataDir, "run-1", false)

	if err := w.Process(context.Background(), job.ID); err != nil {
		t.Fatal(err)
	}
	final := st.get(job.ID)
	if final.Status != "failed" || final.Error != "Brochure is missing" {
		t.Fatalf("final %s %q, want failed with Brochure is missing", final.Status, final.Error)
	}
	if got := states(final); got != [3]string{"pending", "pending", "pending"} {
		t.Fatalf("steps %v, want none ticked", got)
	}
}

func TestProcessFailsWhenTheBrochureDisappearsMidRun(t *testing.T) {
	w, st := newTestWorker(t, 50*time.Millisecond)
	job := st.add(t, w.DataDir, "run-1", true)
	st.afterSave = func(saved board.Job) {
		if saved.Checklist[0].State == board.StepDone {
			_ = os.Remove(board.BrochurePath(w.DataDir, saved.UserID, saved.ID))
		}
	}

	if err := w.Process(context.Background(), job.ID); err != nil {
		t.Fatal(err)
	}
	final := st.get(job.ID)
	if final.Status != "failed" || final.Error != "Brochure is missing" {
		t.Fatalf("final %s %q", final.Status, final.Error)
	}
	if got := states(final); got != [3]string{"done", "pending", "pending"} {
		t.Fatalf("steps %v", got)
	}
}

func TestStoppingMidRunLeavesTheSheetRunningAndARestartFinishesIt(t *testing.T) {
	w, st := newTestWorker(t, time.Hour)
	job := st.add(t, w.DataDir, "run-1", true)

	ctx, cancel := context.WithCancel(context.Background())
	st.afterSave = func(board.Job) { cancel() }
	if err := w.Process(ctx, job.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled", err)
	}
	stopped := st.get(job.ID)
	if stopped.Status != "running" || states(stopped) != [3]string{"done", "pending", "pending"} {
		t.Fatalf("after stop %s %v", stopped.Status, states(stopped))
	}

	st.afterSave = nil
	w.Pause = time.Millisecond
	if err := w.Process(context.Background(), job.ID); err != nil {
		t.Fatal(err)
	}
	final := st.get(job.ID)
	if final.Status != "success" || final.RunID != "run-1" {
		t.Fatalf("final %s runId %q", final.Status, final.RunID)
	}
	if n := len(st.saved()); n != 4 {
		t.Fatalf("%d saves across both runs, want 4", n)
	}
}

func TestProcessIgnoresSheetsThatAreNotRunning(t *testing.T) {
	w, st := newTestWorker(t, time.Millisecond)
	for _, status := range []string{"draft", "success", "failed"} {
		job := st.add(t, w.DataDir, "run-"+status, true)
		job.Status = status
		st.put(job)
		if err := w.Process(context.Background(), job.ID); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(st.saved()); n != 0 {
		t.Fatalf("%d saves, want 0", n)
	}
}

func TestRunPicksUpRunningSheets(t *testing.T) {
	w, st := newTestWorker(t, time.Millisecond)
	first := st.add(t, w.DataDir, "run-1", true)
	second := st.add(t, w.DataDir, "run-2", false)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for st.get(first.ID).Status == "running" || st.get(second.ID).Status == "running" {
		if time.Now().After(deadline) {
			t.Fatal("sheets were not processed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if got := st.get(first.ID).Status; got != "success" {
		t.Fatalf("first is %s", got)
	}
	if got := st.get(second.ID).Status; got != "failed" {
		t.Fatalf("second is %s", got)
	}
}

func newTestWorker(t *testing.T, pause time.Duration) (*Worker, *fakeStore) {
	t.Helper()
	st := &fakeStore{jobs: map[string]board.Job{}}
	return &Worker{Store: st, DataDir: t.TempDir(), Pause: pause, Poll: time.Millisecond}, st
}

func states(job board.Job) [3]string {
	var out [3]string
	for i := range out {
		out[i] = job.Checklist[i].State
	}
	return out
}

type fakeStore struct {
	mu        sync.Mutex
	jobs      map[string]board.Job
	saves     []board.Job
	afterSave func(board.Job)
}

func (f *fakeStore) add(t *testing.T, dataDir, runID string, withBrochure bool) board.Job {
	t.Helper()
	job := board.Job{
		ID:        board.NewID(),
		UserID:    board.NewID(),
		Title:     "Market loft",
		Address:   "10 Market Street",
		Status:    board.StatusRunning,
		RunID:     runID,
		Filename:  "brochure.txt",
		Checklist: board.NewChecklist(),
	}
	if withBrochure {
		path := board.BrochurePath(dataDir, job.UserID, job.ID)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("A loft."), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.put(job)
	return job
}

func (f *fakeStore) put(job board.Job) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs[job.ID] = clone(job)
}

func (f *fakeStore) get(id string) board.Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	return clone(f.jobs[id])
}

func (f *fakeStore) saved() []board.Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]board.Job(nil), f.saves...)
}

func (f *fakeStore) RunningJobs(context.Context) ([]board.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []board.Job
	for _, job := range f.jobs {
		if job.Status == board.StatusRunning {
			out = append(out, clone(job))
		}
	}
	return out, nil
}

func (f *fakeStore) Job(_ context.Context, id string) (board.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	job, ok := f.jobs[id]
	if !ok {
		return board.Job{}, board.ErrNotFound
	}
	return clone(job), nil
}

func (f *fakeStore) SaveRun(_ context.Context, job board.Job) error {
	f.mu.Lock()
	current, ok := f.jobs[job.ID]
	if !ok {
		f.mu.Unlock()
		return board.ErrNotFound
	}
	if current.Status != board.StatusRunning || current.RunID != job.RunID {
		f.mu.Unlock()
		return board.ErrConflict
	}
	f.jobs[job.ID] = clone(job)
	f.saves = append(f.saves, clone(job))
	after := f.afterSave
	f.mu.Unlock()
	if after != nil {
		after(job)
	}
	return nil
}

func clone(job board.Job) board.Job {
	job.Checklist = append([]board.Step(nil), job.Checklist...)
	return job
}
