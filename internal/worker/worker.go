package worker

import (
	"context"
	"errors"
	"log"
	"os"
	"sync"
	"time"

	"listingboard/internal/board"
)

type Store interface {
	RunningJobs(ctx context.Context) ([]board.Job, error)
	Job(ctx context.Context, id string) (board.Job, error)
	SaveRun(ctx context.Context, job board.Job) error
}

type Worker struct {
	Store   Store
	DataDir string
	Pause   time.Duration
	Poll    time.Duration
}

func (w *Worker) Run(ctx context.Context) {
	var (
		mu     sync.Mutex
		active = map[string]bool{}
		wg     sync.WaitGroup
	)
	defer wg.Wait()
	for {
		jobs, err := w.Store.RunningJobs(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("worker: list running sheets: %v", err)
		}
		for _, job := range jobs {
			mu.Lock()
			busy := active[job.ID]
			active[job.ID] = true
			mu.Unlock()
			if busy {
				continue
			}
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				if err := w.Process(ctx, id); err != nil && ctx.Err() == nil {
					log.Printf("worker: sheet %s: %v", id, err)
				}
				mu.Lock()
				delete(active, id)
				mu.Unlock()
			}(job.ID)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.Poll):
		}
	}
}

func (w *Worker) Process(ctx context.Context, id string) error {
	for {
		job, err := w.Store.Job(ctx, id)
		if err != nil {
			return err
		}
		if job.Status != board.StatusRunning {
			return nil
		}
		if _, err := os.ReadFile(board.BrochurePath(w.DataDir, job.UserID, job.ID)); err != nil {
			job.Status = board.StatusFailed
			job.Error = board.ErrBrochureMissing
			return w.save(ctx, job)
		}
		next := firstPending(job.Checklist)
		if next >= 0 {
			job.Checklist[next].State = board.StepDone
			if err := w.save(ctx, job); err != nil {
				return err
			}
		}
		if firstPending(job.Checklist) < 0 {
			job.Status = board.StatusSuccess
			return w.save(ctx, job)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(w.Pause):
		}
	}
}

func (w *Worker) save(ctx context.Context, job board.Job) error {
	job.UpdatedAt = time.Now().UTC()
	err := w.Store.SaveRun(ctx, job)
	if errors.Is(err, board.ErrConflict) {
		return nil
	}
	return err
}

func firstPending(steps []board.Step) int {
	for i, step := range steps {
		if step.State != board.StepDone {
			return i
		}
	}
	return -1
}
