// Package config loads and validates all environment configuration once at
// startup, so a missing required var fails fast instead of panicking three
// requests later.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Port        string
	DatabaseURL string
	JWTSecret   string
	OTPSecret   string
	// OTPDebugEcho, when true, includes the raw OTP code in /v1/otp/send's
	// response body instead of only delivering it via SMS/email. Never set
	// this in a real deployment — it exists purely so local dev/CI can drive
	// the login flow without a real SMS provider wired up yet.
	OTPDebugEcho bool
	// RedisURL (REDIS_URL) points at the platform Redis: queue wake-ups, chat
	// pub/sub and presence. Optional; empty means Postgres polling and
	// in-process delivery only.
	RedisURL string
	// InternalToken (INTERNAL_API_TOKEN) is the shared secret for
	// service-to-service calls (API -> chat binding sync). Empty disables them.
	InternalToken string
	// ChatInternalURL (CHAT_INTERNAL_URL) is where the API reaches the chat
	// service for that sync, e.g. http://chat:10083. Empty disables the sync.
	ChatInternalURL string
	// LogLevel is zap's level string ("debug"/"info"/"warn"/"error").
	// Optional — defaults to "info" when unset, so no fail-fast check here.
	LogLevel string

	// Gmail SMTP relay settings for sending OTP/transactional email.
	// SMTPPassword must be a Google App Password, not the account password.
	SMTPHost     string
	SMTPPort     int
	SMTPUsername string
	SMTPPassword string
	SMTPFrom     string

	// GoogleClientIDs are the OAuth client ids whose ID tokens /auth/google
	// accepts (web, iOS, Android: comma-separated in GOOGLE_CLIENT_IDS). Empty
	// means Google sign-in rejects every token.
	GoogleClientIDs []string
}

// Load reads the API's configuration. The worker uses LoadWorker instead, so
// it never needs (or holds) the token-signing and OTP secrets.
func Load() (Config, error) {
	cfg := load()
	if cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}
	if cfg.JWTSecret == "" {
		return Config{}, fmt.Errorf("JWT_SECRET is required")
	}
	if cfg.OTPSecret == "" {
		return Config{}, fmt.Errorf("OTP_SECRET is required")
	}
	return cfg, nil
}

// LoadWorker reads the worker's configuration: the database and SMTP only.
func LoadWorker() (Config, error) {
	cfg := load()
	if cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}
	return cfg, nil
}

// LoadChat reads the chat service's configuration: its own database, the JWT
// secret to *verify* tokens with (the API issues them), and a default port.
func LoadChat() (Config, error) {
	cfg := load()
	if os.Getenv("PORT") == "" {
		cfg.Port = "10083"
	}
	if cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}
	if cfg.JWTSecret == "" {
		return Config{}, fmt.Errorf("JWT_SECRET is required")
	}
	return cfg, nil
}

func load() Config {
	return Config{
		Port:         getenvDefault("PORT", "10081"),
		DatabaseURL:  os.Getenv("DATABASE_URL"),
		JWTSecret:    os.Getenv("JWT_SECRET"),
		OTPSecret:    os.Getenv("OTP_SECRET"),
		OTPDebugEcho: os.Getenv("OTP_DEBUG_ECHO") == "true",
		LogLevel:     getenvDefault("LOG_LEVEL", "info"),
		RedisURL:     os.Getenv("REDIS_URL"),

		InternalToken:   os.Getenv("INTERNAL_API_TOKEN"),
		ChatInternalURL: os.Getenv("CHAT_INTERNAL_URL"),

		SMTPHost:     getenvDefault("SMTP_HOST", "smtp.gmail.com"),
		SMTPPort:     getenvIntDefault("SMTP_PORT", 587),
		SMTPUsername: os.Getenv("SMTP_USERNAME"),
		SMTPPassword: os.Getenv("SMTP_PASSWORD"),
		SMTPFrom:     getenvDefault("SMTP_FROM", os.Getenv("SMTP_USERNAME")),

		GoogleClientIDs: splitCSV(os.Getenv("GOOGLE_CLIENT_IDS")),
	}

}

func splitCSV(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func getenvDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getenvIntDefault(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}
