// Package notification owns outbound messaging. Producers (the auth module)
// enqueue jobs here; the worker binary (cmd/worker) is the only thing that
// sends email.
//
// The queue is a Postgres table (jobs) shared by the API (enqueues) and the
// worker (processes). They run as separate containers and never call each
// other directly — that table is the entire channel. Enqueueing inside the
// caller's DB transaction (NewJob + db.Store.ExecTx) is what makes this an
// outbox: the job exists if and only if the business write committed.
// Handlers are idempotent-by-construction only for send-email jobs, so
// delivery is at-least-once.
package notification

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/localbizconnect/platform-service/internal/platform/db"
)

// Job type names. A worker Handler is registered per type (see worker.go).
const (
	JobSendOTPEmail           = "send_otp_email"
	JobSendPasswordResetEmail = "send_password_reset_email"
)

// SendOTPEmailPayload is the payload for JobSendOTPEmail and
// JobSendPasswordResetEmail.
type SendOTPEmailPayload struct {
	To   string `json:"to"`
	Code string `json:"code"`
}

// NewJob builds the insert params for a job, for callers that enqueue it
// inside a db.Store transaction (e.g. db.RegisterUserTxParams.Job).
func NewJob(jobType string, payload any) (db.EnqueueJobParams, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return db.EnqueueJobParams{}, fmt.Errorf("notification: marshal payload for %s: %w", jobType, err)
	}
	return db.EnqueueJobParams{JobType: jobType, Payload: raw}, nil
}

// Enqueue inserts a job row. Prefer NewJob + a Store transaction when the job
// belongs to other writes, so it is only queued if that work commits.
func Enqueue(ctx context.Context, query db.Querier, jobType string, payload any) error {
	job, err := NewJob(jobType, payload)
	if err != nil {
		return err
	}
	if _, err := query.EnqueueJob(ctx, job); err != nil {
		return fmt.Errorf("notification: enqueue %s: %w", jobType, err)
	}
	return nil
}
