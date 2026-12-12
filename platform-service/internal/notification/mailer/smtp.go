package mailer

import (
	"context"
	"fmt"

	"gopkg.in/gomail.v2"
)

// GmailSMTPConfig holds the settings needed to send mail through Gmail's
// SMTP relay (smtp.gmail.com:587). Username/Password must be a Google
// account email + an app password (console: Google Account > Security > App
// passwords) — Gmail rejects the account's normal login password here.
type GmailSMTPConfig struct {
	Host     string // defaults to smtp.gmail.com
	Port     int    // defaults to 587
	Username string // the sending Gmail address
	Password string // app password, not the account password
	From     string // From: header; defaults to Username
}

type smtpSender struct {
	dialer *gomail.Dialer
	from   string
}

// NewGmailSender builds a Sender backed by Gmail's SMTP relay.
func NewGmailSender(cfg GmailSMTPConfig) Sender {
	host := cfg.Host
	if host == "" {
		host = "smtp.gmail.com"
	}
	port := cfg.Port
	if port == 0 {
		port = 587
	}
	from := cfg.From
	if from == "" {
		from = cfg.Username
	}

	return &smtpSender{
		dialer: gomail.NewDialer(host, port, cfg.Username, cfg.Password),
		from:   from,
	}
}

func (s *smtpSender) SendOTPEmail(ctx context.Context, to, code string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	msg := gomail.NewMessage()
	msg.SetHeader("From", s.from)
	msg.SetHeader("To", to)
	msg.SetHeader("Subject", "Your verification code")
	msg.SetBody("text/plain", fmt.Sprintf("Your verification code is %s. It expires shortly — do not share it with anyone.", code))

	if err := s.dialer.DialAndSend(msg); err != nil {
		return fmt.Errorf("mailer: send otp email: %w", err)
	}
	return nil
}

func (s *smtpSender) SendPasswordResetEmail(ctx context.Context, to, code string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	msg := gomail.NewMessage()
	msg.SetHeader("From", s.from)
	msg.SetHeader("To", to)
	msg.SetHeader("Subject", "Your password reset code")
	msg.SetBody("text/plain", fmt.Sprintf("Your password reset code is %s. It expires shortly — if you didn't request this, ignore this email and do not share the code.", code))

	if err := s.dialer.DialAndSend(msg); err != nil {
		return fmt.Errorf("mailer: send password reset email: %w", err)
	}
	return nil
}
