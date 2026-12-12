package notification

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/db"
)

// Handler processes one job's payload. An error causes the job to be
// retried (with backoff) until max_attempts, per internal/postgres's
// FailJob query.
type Handler func(ctx context.Context, payload json.RawMessage) error

type Worker struct {
	Query  db.Querier
	Logger *zap.Logger

	// PollInterval is how often to check for runnable jobs when the queue
	// is empty. Defaults to 2s.
	PollInterval time.Duration
	// BatchSize is how many jobs to claim per poll. Defaults to 10.
	BatchSize int32
	// BackoffStep scales how far a failed job's next attempt is pushed out
	// (BackoffStep * attempt count). Defaults to 30s.
	BackoffStep time.Duration

	handlers map[string]Handler
	tasks    []*task
}

// task is a periodic job run by the worker itself ("cron"): it needs no queue
// row because it is idempotent and any worker may run it.
type task struct {
	name  string
	every time.Duration
	fn    func(ctx context.Context) error
	next  time.Time
}

func New(query db.Querier, logger *zap.Logger) *Worker {
	return &Worker{
		Query:        query,
		Logger:       logger,
		PollInterval: 2 * time.Second,
		BatchSize:    10,
		BackoffStep:  30 * time.Second,
		handlers:     make(map[string]Handler),
	}
}

// Register wires a job type to the function that processes it. Call this
// before Run; it's not safe to call concurrently with a running worker.
func (w *Worker) Register(jobType string, h Handler) {
	w.handlers[jobType] = h
}

// Every registers a periodic task, first run after one period. Like Register,
// call it before Run.
func (w *Worker) Every(name string, every time.Duration, fn func(ctx context.Context) error) {
	w.tasks = append(w.tasks, &task{name: name, every: every, fn: fn, next: time.Now().Add(every)})
}

// Run polls until ctx is cancelled (e.g. on SIGTERM from the pod): it drains
// whatever is runnable, runs due periodic tasks, then waits PollInterval.
func (w *Worker) Run(ctx context.Context) error {
	ticker := time.NewTicker(w.PollInterval)
	defer ticker.Stop()

	for {
		n, err := w.processBatch(ctx)
		if err != nil {
			w.Logger.Error("job batch failed", zap.Error(err))
		}
		w.runDueTasks(ctx)

		// Jobs were found: check again immediately instead of waiting out
		// the rest of the poll interval, so a backlog drains quickly.
		if n > 0 {
			select {
			case <-ctx.Done():
				return nil
			default:
				continue
			}
		}

		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (w *Worker) runDueTasks(ctx context.Context) {
	now := time.Now()
	for _, t := range w.tasks {
		if now.Before(t.next) {
			continue
		}
		t.next = now.Add(t.every)
		if err := t.fn(ctx); err != nil {
			w.Logger.Error("periodic task failed", zap.String("task", t.name), zap.Error(err))
		}
	}
}

func (w *Worker) processBatch(ctx context.Context) (int, error) {
	jobs, err := w.Query.ClaimJobs(ctx, w.BatchSize)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}

	for _, job := range jobs {
		w.runJob(ctx, job)
	}
	return len(jobs), nil
}

func (w *Worker) runJob(ctx context.Context, job db.Job) {
	log := w.Logger.With(
		zap.String("job_id", job.ID.String()),
		zap.String("job_type", job.JobType),
	)

	handler, ok := w.handlers[job.JobType]
	if !ok {
		log.Error("no handler registered for job type")
		w.failJob(ctx, job.ID, "no handler registered for job type")
		return
	}

	if err := handler(ctx, job.Payload); err != nil {
		log.Warn("job failed", zap.Error(err))
		w.failJob(ctx, job.ID, err.Error())
		return
	}

	if err := w.Query.CompleteJob(ctx, job.ID); err != nil {
		log.Error("failed to mark job done", zap.Error(err))
		return
	}
	log.Info("job completed")
}

func (w *Worker) failJob(ctx context.Context, id pgtype.UUID, lastError string) {
	// Postgres TEXT has no practical limit, but the column itself caps at
	// 2000 chars (see migrations/000002_jobs.up.sql) — truncate so a huge
	// error message doesn't fail the UPDATE.
	if len(lastError) > 2000 {
		lastError = lastError[:2000]
	}

	err := w.Query.FailJob(ctx, db.FailJobParams{
		ID:          id,
		LastError:   pgtype.Text{String: lastError, Valid: true},
		BackoffStep: pgtype.Interval{Microseconds: w.BackoffStep.Microseconds(), Valid: true},
	})
	if err != nil {
		w.Logger.Error("failed to record job failure", zap.Error(err))
	}
}
