// Package thermostat decides when a heater is on or off. It uses two
// temperature thresholds (hysteresis) and switches off when the readings stop.
package thermostat

import (
	"fmt"
	"math"
	"time"
)

// State is the state that the heater must have. The zero value is Off.
type State int

const (
	Off State = iota
	On
)

// String returns the zigbee2mqtt name of the state: "ON" or "OFF".
func (s State) String() string {
	if s == On {
		return "ON"
	}
	return "OFF"
}

// Config holds the thresholds of a Thermostat.
type Config struct {
	// OnAt is the temperature at or below which the heater switches on.
	OnAt float64
	// OffAt is the temperature at or above which the heater switches off.
	OffAt float64
	// StaleAfter is the maximum age of the last reading. When the last
	// reading is older, the heater switches off.
	StaleAfter time.Duration
}

// ConfigError tells why a Config is not valid.
type ConfigError struct {
	Reason string
}

func (e *ConfigError) Error() string {
	return "invalid thermostat config: " + e.Reason
}

// Validate returns a *ConfigError when a value is not valid.
func (c Config) Validate() error {
	// NaN fails every comparison, and an infinite OffAt is never reached. With
	// such a value the heater does not switch off at a high temperature.
	if !finite(c.OnAt) {
		return &ConfigError{Reason: fmt.Sprintf("on temperature (%g) must be a finite number", c.OnAt)}
	}
	if !finite(c.OffAt) {
		return &ConfigError{Reason: fmt.Sprintf("off temperature (%g) must be a finite number", c.OffAt)}
	}
	if c.OnAt >= c.OffAt {
		return &ConfigError{Reason: fmt.Sprintf("on temperature (%g) must be lower than off temperature (%g)", c.OnAt, c.OffAt)}
	}
	if c.StaleAfter <= 0 {
		return &ConfigError{Reason: fmt.Sprintf("stale-after duration (%s) must be more than zero", c.StaleAfter)}
	}
	return nil
}

func finite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// Thermostat holds the state of the heater between readings. Use New to make
// one. A Thermostat is not safe for concurrent use.
type Thermostat struct {
	cfg   Config
	state State
	// last is the time of the last reading. The zero time means that no
	// reading arrived yet.
	last time.Time
}

// New returns a Thermostat that starts in the Off state with no readings.
func New(cfg Config) (*Thermostat, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Thermostat{cfg: cfg}, nil
}

// Observe records a temperature reading that arrived at `at`, and returns the
// new state. now is the current time. Between the two thresholds, the state
// does not change.
//
// Observe runs the stale check of Check before it applies the reading. After a
// gap in the readings, the state then starts from Off, the same as when a check
// runs before the reading.
//
// A reading that is older than StaleAfter at now is expired. Observe ignores
// it and returns the current state with ok false. This prevents an old reading
// that waited in a queue from switching the heater on after a stale shutdown.
func (t *Thermostat) Observe(now, at time.Time, temp float64) (s State, ok bool) {
	t.Check(now)
	if now.Sub(at) > t.cfg.StaleAfter {
		return t.state, false
	}
	t.last = at
	switch {
	case temp <= t.cfg.OnAt:
		t.state = On
	case temp >= t.cfg.OffAt:
		t.state = Off
	}
	return t.state, true
}

// Check returns the state at now. If no reading arrived in the last
// StaleAfter, or no reading arrived at all, the state changes to Off and
// stale is true.
func (t *Thermostat) Check(now time.Time) (s State, stale bool) {
	if t.last.IsZero() || now.Sub(t.last) > t.cfg.StaleAfter {
		t.state = Off
		return t.state, true
	}
	return t.state, false
}
