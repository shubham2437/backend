// Package mailer sends transactional email (currently: OTP codes) through an
// SMTP provider. The Sender interface keeps internal/server depending on
// this small contract instead of the vendor SMTP client directly, so a
// different provider can be swapped in without touching call sites.
package mailer

import "context"

type Sender interface {
	// SendOTPEmail delivers a one-time code to to. code is never logged by
	// the caller — the same "never log the code" rule as the SMS path.
	SendOTPEmail(ctx context.Context, to, code string) error
	// SendPasswordResetEmail delivers a password-reset code to to.
	SendPasswordResetEmail(ctx context.Context, to, code string) error
}
