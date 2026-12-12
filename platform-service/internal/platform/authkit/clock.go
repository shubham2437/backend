package authkit

import "time"

// Clock exists so expiry/rate-limit logic can be tested without sleeping
// for real or manipulating the system clock — tests inject a FixedClock,
// production uses RealClock.
type Clock interface {
	Now() time.Time
}

type RealClock struct{}

func (RealClock) Now() time.Time { return time.Now() }

// FixedClock always returns the same instant — advance it manually between
// test steps to simulate time passing.
type FixedClock struct {
	T time.Time
}

func (f FixedClock) Now() time.Time { return f.T }
