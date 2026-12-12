package notification

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/localbizconnect/platform-service/internal/notification/mailer"
)

// RegisterDefaultHandlers wires every known job type to its handler. Call
// this once after New, before Run.
func RegisterDefaultHandlers(w *Worker, sender mailer.Sender) {
	w.Register(JobSendOTPEmail, sendOTPEmailHandler(sender))
	w.Register(JobSendPasswordResetEmail, sendPasswordResetEmailHandler(sender))
}

func sendPasswordResetEmailHandler(sender mailer.Sender) Handler {
	return func(ctx context.Context, payload json.RawMessage) error {
		var p SendOTPEmailPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return fmt.Errorf("decode send_password_reset_email payload: %w", err)
		}
		return sender.SendPasswordResetEmail(ctx, p.To, p.Code)
	}
}

func sendOTPEmailHandler(sender mailer.Sender) Handler {
	return func(ctx context.Context, payload json.RawMessage) error {
		var p SendOTPEmailPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return fmt.Errorf("decode send_otp_email payload: %w", err)
		}
		return sender.SendOTPEmail(ctx, p.To, p.Code)
	}
}
