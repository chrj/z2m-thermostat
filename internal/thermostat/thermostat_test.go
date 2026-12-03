package thermostat

import (
	"errors"
	"math"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func testConfig() Config {
	return Config{OnAt: 5, OffAt: 8, StaleAfter: 90 * time.Minute}
}

func TestNewRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name   string
		cfg    Config
		reason string
	}{
		{
			name:   "on equals off",
			cfg:    Config{OnAt: 5, OffAt: 5, StaleAfter: time.Minute},
			reason: "on temperature (5) must be lower than off temperature (5)",
		},
		{
			name:   "on above off",
			cfg:    Config{OnAt: 8, OffAt: 5, StaleAfter: time.Minute},
			reason: "on temperature (8) must be lower than off temperature (5)",
		},
		{
			name:   "zero config",
			cfg:    Config{},
			reason: "on temperature (0) must be lower than off temperature (0)",
		},
		{
			name:   "NaN off",
			cfg:    Config{OnAt: 5, OffAt: math.NaN(), StaleAfter: time.Minute},
			reason: "off temperature (NaN) must be a finite number",
		},
		{
			name:   "infinite off",
			cfg:    Config{OnAt: 5, OffAt: math.Inf(1), StaleAfter: time.Minute},
			reason: "off temperature (+Inf) must be a finite number",
		},
		{
			name:   "NaN on",
			cfg:    Config{OnAt: math.NaN(), OffAt: 8, StaleAfter: time.Minute},
			reason: "on temperature (NaN) must be a finite number",
		},
		{
			name:   "negative infinite on",
			cfg:    Config{OnAt: math.Inf(-1), OffAt: 8, StaleAfter: time.Minute},
			reason: "on temperature (-Inf) must be a finite number",
		},
		{
			name:   "no stale duration",
			cfg:    Config{OnAt: 5, OffAt: 8},
			reason: "stale-after duration (0s) must be more than zero",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.cfg)
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) {
				t.Fatalf("New() error = %v, want *ConfigError", err)
			}
			if cfgErr.Reason != tt.reason {
				t.Errorf("Reason = %q, want %q", cfgErr.Reason, tt.reason)
			}
		})
	}
}

func TestObserveHysteresis(t *testing.T) {
	tests := []struct {
		name  string
		temps []float64
		want  []State
	}{
		{
			name:  "starts off between thresholds",
			temps: []float64{6.5},
			want:  []State{Off},
		},
		{
			name:  "switches on at the on threshold",
			temps: []float64{5},
			want:  []State{On},
		},
		{
			name:  "switches off at the off threshold",
			temps: []float64{4, 8},
			want:  []State{On, Off},
		},
		{
			name:  "stays on while warming between thresholds",
			temps: []float64{4.9, 5.5, 6.8, 7.9, 8.1},
			want:  []State{On, On, On, On, Off},
		},
		{
			name:  "stays off while cooling between thresholds",
			temps: []float64{9, 7.9, 6, 5.1, 5},
			want:  []State{Off, Off, Off, Off, On},
		},
		{
			name:  "below freezing switches on",
			temps: []float64{-12.5},
			want:  []State{On},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			th, err := New(testConfig())
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			for i, temp := range tt.temps {
				at := t0.Add(time.Duration(i) * time.Minute)
				got, ok := th.Observe(at, at, temp)
				if got != tt.want[i] || !ok {
					t.Errorf("reading %d (%g °C): Observe() = (%s, %t), want (%s, true)", i, temp, got, ok, tt.want[i])
				}
			}
		})
	}
}

func TestCheckStaleness(t *testing.T) {
	tests := []struct {
		name      string
		readings  []float64 // one reading per minute, starting at t0
		checkAt   time.Duration
		wantState State
		wantStale bool
	}{
		{
			name:      "no reading yet is stale and off",
			checkAt:   0,
			wantState: Off,
			wantStale: true,
		},
		{
			name:      "fresh reading keeps the heater on",
			readings:  []float64{4},
			checkAt:   89 * time.Minute,
			wantState: On,
			wantStale: false,
		},
		{
			name:      "reading exactly at the limit is not stale",
			readings:  []float64{4},
			checkAt:   90 * time.Minute,
			wantState: On,
			wantStale: false,
		},
		{
			name:      "old reading forces the heater off",
			readings:  []float64{4},
			checkAt:   90*time.Minute + time.Second,
			wantState: Off,
			wantStale: true,
		},
		{
			name:      "stale while off stays off",
			readings:  []float64{10},
			checkAt:   3 * time.Hour,
			wantState: Off,
			wantStale: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			th, err := New(testConfig())
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			for i, temp := range tt.readings {
				at := t0.Add(time.Duration(i) * time.Minute)
				th.Observe(at, at, temp)
			}
			gotState, gotStale := th.Check(t0.Add(tt.checkAt))
			if gotState != tt.wantState || gotStale != tt.wantStale {
				t.Errorf("Check() = (%s, %t), want (%s, %t)", gotState, gotStale, tt.wantState, tt.wantStale)
			}
		})
	}
}

func TestReadingAfterStaleResumesHysteresis(t *testing.T) {
	th, err := New(testConfig())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	th.Observe(t0, t0, 4)
	if s, stale := th.Check(t0.Add(2 * time.Hour)); s != Off || !stale {
		t.Fatalf("Check() after 2h = (%s, %t), want (OFF, true)", s, stale)
	}

	// Between the thresholds, the state stays at the forced Off. It does not
	// go back to the On from before the gap.
	at := t0.Add(2*time.Hour + time.Minute)
	if got, _ := th.Observe(at, at, 6); got != Off {
		t.Errorf("Observe(6) after stale = %s, want OFF", got)
	}
	at = t0.Add(2*time.Hour + 2*time.Minute)
	if got, _ := th.Observe(at, at, 4.5); got != On {
		t.Errorf("Observe(4.5) after stale = %s, want ON", got)
	}
	if s, stale := th.Check(t0.Add(2*time.Hour + 3*time.Minute)); s != On || stale {
		t.Errorf("Check() after new reading = (%s, %t), want (ON, false)", s, stale)
	}
}

func TestObserveIgnoresExpiredReading(t *testing.T) {
	th, err := New(testConfig())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	th.Observe(t0, t0, 4)
	if s, stale := th.Check(t0.Add(91 * time.Minute)); s != Off || !stale {
		t.Fatalf("Check() at 91m = (%s, %t), want (OFF, true)", s, stale)
	}

	// A cold reading that arrived at 1m and waited in a queue until 91m10s
	// is 90m10s old. It must not switch the heater on.
	if s, ok := th.Observe(t0.Add(91*time.Minute+10*time.Second), t0.Add(time.Minute), 3); s != Off || ok {
		t.Errorf("Observe(expired) = (%s, %t), want (OFF, false)", s, ok)
	}
	// The expired reading does not count as a reading, so the state stays
	// stale.
	if s, stale := th.Check(t0.Add(91*time.Minute + 20*time.Second)); s != Off || !stale {
		t.Errorf("Check() after expired reading = (%s, %t), want (OFF, true)", s, stale)
	}

	// A reading exactly StaleAfter old is not expired, the same as in Check.
	if s, ok := th.Observe(t0.Add(92*time.Minute), t0.Add(2*time.Minute), 3); s != On || !ok {
		t.Errorf("Observe(at the limit) = (%s, %t), want (ON, true)", s, ok)
	}
}

func TestObserveAfterGapStartsFromOff(t *testing.T) {
	tests := []struct {
		name string
		gap  time.Duration
		want State
	}{
		// A reading between the thresholds keeps the state. After a gap, the
		// state is Off, the same as when a check runs before the reading.
		{name: "within the stale-after period", gap: 90 * time.Minute, want: On},
		{name: "after the stale-after period", gap: 90*time.Minute + 10*time.Second, want: Off},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			th, err := New(testConfig())
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			th.Observe(t0, t0, 4)
			at := t0.Add(tt.gap)
			if s, ok := th.Observe(at, at, 6); s != tt.want || !ok {
				t.Errorf("Observe(6) after %s = (%s, %t), want (%s, true)", tt.gap, s, ok, tt.want)
			}
		})
	}
}

func TestStateString(t *testing.T) {
	if got := On.String(); got != "ON" {
		t.Errorf("On.String() = %q, want %q", got, "ON")
	}
	if got := Off.String(); got != "OFF" {
		t.Errorf("Off.String() = %q, want %q", got, "OFF")
	}
	var zero State
	if zero != Off {
		t.Errorf("zero State = %s, want OFF", zero)
	}
}
