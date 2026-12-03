package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/chrj/z2m-thermostat/internal/thermostat"
)

var t0 = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func TestParseTemperature(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    float64
		wantErr string
	}{
		{
			name:    "full zigbee2mqtt message",
			payload: `{"battery":100,"humidity":44.6,"linkquality":152,"temperature":15.3,"temperature_calibration":0}`,
			want:    15.3,
		},
		{
			name:    "whole number",
			payload: `{"temperature":16}`,
			want:    16,
		},
		{
			name:    "below freezing",
			payload: `{"temperature":-12.4}`,
			want:    -12.4,
		},
		{
			name:    "no temperature field",
			payload: `{"battery":100,"linkquality":152}`,
			wantErr: "sensor message has no temperature",
		},
		{
			name:    "invalid sensor value too low",
			payload: `{"temperature":-327.68}`,
			wantErr: "temperature -327.68 °C is not usable: outside of the plausible range -50 to 100 °C",
		},
		{
			name:    "too high",
			payload: `{"temperature":100.5}`,
			wantErr: "temperature 100.5 °C is not usable: outside of the plausible range -50 to 100 °C",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseTemperature([]byte(tt.payload))
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("parseTemperature() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseTemperature() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("parseTemperature() = %g, want %g", got, tt.want)
			}
		})
	}
}

func TestParseTemperatureErrorTypes(t *testing.T) {
	_, err := parseTemperature([]byte(`{"linkquality":152}`))
	if !errors.Is(err, errNoTemperature) {
		t.Errorf("missing field: error = %v, want errNoTemperature", err)
	}

	_, err = parseTemperature([]byte(`{"temperature":-327.68}`))
	var tempErr *TemperatureError
	if !errors.As(err, &tempErr) || tempErr.Value != -327.68 {
		t.Errorf("out of range: error = %v, want *TemperatureError with Value -327.68", err)
	}

	_, err = parseTemperature([]byte(`not json`))
	if err == nil || !strings.HasPrefix(err.Error(), "decode sensor message: ") {
		t.Errorf("not JSON: error = %v, want a decode error", err)
	}
}

func TestSensorReading(t *testing.T) {
	tests := []struct {
		name     string
		payload  string
		retained bool
		want     reading
		wantErr  error
	}{
		{
			name:    "live message",
			payload: `{"temperature":4.2}`,
			want:    reading{temp: 4.2, at: t0},
		},
		{
			name:     "retained message is not a reading",
			payload:  `{"temperature":4.2}`,
			retained: true,
			wantErr:  errRetained,
		},
		{
			name:    "message without temperature",
			payload: `{"linkquality":152}`,
			wantErr: errNoTemperature,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := sensorReading([]byte(tt.payload), tt.retained, t0)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("sensorReading() error = %v, want %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("sensorReading() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestPlugCommand(t *testing.T) {
	tests := []struct {
		name    string
		state   thermostat.State
		autoOff time.Duration
		want    string
	}{
		{name: "on without countdown", state: thermostat.On, want: `{"state":"ON"}`},
		{name: "off without countdown", state: thermostat.Off, want: `{"state":"OFF"}`},
		{name: "on with countdown", state: thermostat.On, autoOff: 15 * time.Minute, want: `{"state":"ON","countdown_to_turn_off":900}`},
		{name: "off ignores countdown", state: thermostat.Off, autoOff: 15 * time.Minute, want: `{"state":"OFF"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(plugCommand(tt.state, tt.autoOff)); got != tt.want {
				t.Errorf("plugCommand() = %s, want %s", got, tt.want)
			}
		})
	}
}

// harness runs control in a goroutine and records each state that it sends.
type harness struct {
	readings chan reading
	ticks    chan time.Time
	sent     chan thermostat.State
	cancel   context.CancelFunc
	done     chan struct{}
	logs     *bytes.Buffer
}

// startControl starts a controller at t0 with the thresholds 5 °C and 8 °C, a
// stale-after period of 90 minutes, and the given resend interval. The first
// sends return the errors in sendErrs, in sequence. All later sends succeed.
func startControl(t *testing.T, interval time.Duration, sendErrs ...error) *harness {
	t.Helper()
	th, err := thermostat.New(thermostat.Config{OnAt: 5, OffAt: 8, StaleAfter: 90 * time.Minute})
	if err != nil {
		t.Fatalf("thermostat.New() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &harness{
		readings: make(chan reading),
		ticks:    make(chan time.Time),
		sent:     make(chan thermostat.State, 64),
		cancel:   cancel,
		done:     make(chan struct{}),
		logs:     &bytes.Buffer{},
	}
	logger := slog.New(slog.NewTextHandler(h.logs, nil))
	send := func(s thermostat.State) error {
		h.sent <- s
		if len(sendErrs) > 0 {
			err := sendErrs[0]
			sendErrs = sendErrs[1:]
			return err
		}
		return nil
	}
	c := &controller{logger: logger, th: th, interval: interval, send: send}
	go func() {
		defer close(h.done)
		c.run(ctx, t0, h.readings, h.ticks)
	}()
	t.Cleanup(func() {
		cancel()
		<-h.done
	})
	return h
}

func (h *harness) expectSent(t *testing.T, want thermostat.State) {
	t.Helper()
	select {
	case got := <-h.sent:
		if got != want {
			t.Fatalf("sent %s, want %s", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("no send within 2s, want %s", want)
	}
}

// stop ends the controller, makes sure that it sends Off, and returns the log
// output.
func (h *harness) stop(t *testing.T) string {
	t.Helper()
	h.cancel()
	h.expectSent(t, thermostat.Off)
	<-h.done
	if n := len(h.sent); n != 0 {
		t.Fatalf("%d unexpected sends after shutdown", n)
	}
	return h.logs.String()
}

type step struct {
	temp   float64       // used when tick is false
	at     time.Duration // offset from t0
	tick   bool
	wantTx thermostat.State
}

func TestControl(t *testing.T) {
	tests := []struct {
		name  string
		steps []step
	}{
		{
			name: "follows the hysteresis",
			steps: []step{
				{temp: 6, at: 0, wantTx: thermostat.Off},
				{temp: 4.8, at: time.Minute, wantTx: thermostat.On},
				{temp: 7, at: 2 * time.Minute, wantTx: thermostat.On},
				{temp: 8, at: 3 * time.Minute, wantTx: thermostat.Off},
				{temp: 6, at: 4 * time.Minute, wantTx: thermostat.Off},
			},
		},
		{
			name: "tick sends the state again",
			steps: []step{
				{temp: 4, at: 0, wantTx: thermostat.On},
				{tick: true, at: 5 * time.Minute, wantTx: thermostat.On},
				{tick: true, at: 10 * time.Minute, wantTx: thermostat.On},
			},
		},
		{
			name: "tick before the first reading sends off",
			steps: []step{
				{tick: true, at: 5 * time.Minute, wantTx: thermostat.Off},
			},
		},
		{
			name: "stale readings force the heater off",
			steps: []step{
				{temp: 4, at: 0, wantTx: thermostat.On},
				{tick: true, at: 91 * time.Minute, wantTx: thermostat.Off},
				{temp: 6, at: 95 * time.Minute, wantTx: thermostat.Off},
				{temp: 5, at: 96 * time.Minute, wantTx: thermostat.On},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := startControl(t, 5*time.Minute)
			h.expectSent(t, thermostat.Off)
			for i, s := range tt.steps {
				if s.tick {
					h.ticks <- t0.Add(s.at)
				} else {
					h.readings <- reading{temp: s.temp, at: t0.Add(s.at)}
				}
				t.Logf("step %d", i)
				h.expectSent(t, s.wantTx)
			}
			h.stop(t)
		})
	}
}

func TestControlLogsStaleWarningOnce(t *testing.T) {
	h := startControl(t, 5*time.Minute)
	h.expectSent(t, thermostat.Off)

	// Before the first reading, a stale tick is not a fault.
	h.ticks <- t0.Add(5 * time.Minute)
	h.expectSent(t, thermostat.Off)

	h.readings <- reading{temp: 4, at: t0.Add(6 * time.Minute)}
	h.expectSent(t, thermostat.On)
	for _, at := range []time.Duration{97, 102, 107} {
		h.ticks <- t0.Add(at * time.Minute)
		h.expectSent(t, thermostat.Off)
	}

	logs := h.stop(t)
	const warning = "no temperature reading in the stale-after period, heater forced off"
	if n := strings.Count(logs, warning); n != 1 {
		t.Errorf("stale warning logged %d times, want 1\nlogs:\n%s", n, logs)
	}
}

// In the tests below, a tick that must not send is followed by an event that
// sends a different state. If the tick sent, the test sees the wrong state.

func TestControlResendWaitsForInterval(t *testing.T) {
	h := startControl(t, 5*time.Minute)
	h.expectSent(t, thermostat.Off)

	h.readings <- reading{temp: 4, at: t0}
	h.expectSent(t, thermostat.On)

	h.ticks <- t0.Add(30 * time.Second)
	h.ticks <- t0.Add(4 * time.Minute)
	h.readings <- reading{temp: 9, at: t0.Add(4*time.Minute + 30*time.Second)}
	h.expectSent(t, thermostat.Off)

	// The last send was at 4m30s, so a tick at 5m does not send. The tick at
	// 9m30s does.
	h.ticks <- t0.Add(5 * time.Minute)
	h.readings <- reading{temp: 3, at: t0.Add(6 * time.Minute)}
	h.expectSent(t, thermostat.On)
	h.ticks <- t0.Add(11 * time.Minute)
	h.expectSent(t, thermostat.On)

	h.stop(t)
}

func TestControlStaleShutdownIgnoresInterval(t *testing.T) {
	// The interval is longer than the stale-after period.
	h := startControl(t, 2*time.Hour)
	h.expectSent(t, thermostat.Off)

	h.readings <- reading{temp: 4, at: t0}
	h.expectSent(t, thermostat.On)

	h.ticks <- t0.Add(30 * time.Second)
	h.ticks <- t0.Add(90*time.Minute + 30*time.Second)
	h.expectSent(t, thermostat.Off)

	h.stop(t)
}

func TestControlRetriesFailedSendAtNextTick(t *testing.T) {
	h := startControl(t, 5*time.Minute, errors.New("broker unreachable"))
	h.expectSent(t, thermostat.Off) // fails

	h.ticks <- t0.Add(30 * time.Second)
	h.expectSent(t, thermostat.Off)

	// The retry succeeded, so the next tick does not send.
	h.ticks <- t0.Add(time.Minute)
	h.readings <- reading{temp: 4, at: t0.Add(90 * time.Second)}
	h.expectSent(t, thermostat.On)

	h.stop(t)
}

func TestControlContinuesAfterSendError(t *testing.T) {
	h := startControl(t, 5*time.Minute, errors.New("broker unreachable"))
	h.expectSent(t, thermostat.Off) // fails

	h.readings <- reading{temp: 4, at: t0}
	h.expectSent(t, thermostat.On)

	logs := h.stop(t)
	if !strings.Contains(logs, `msg="send heater state" state=OFF error="broker unreachable"`) {
		t.Errorf("send error not logged\nlogs:\n%s", logs)
	}
	if !strings.Contains(logs, `msg="controller stopped, heater is off"`) {
		t.Errorf("shutdown not logged\nlogs:\n%s", logs)
	}
}

func TestControlLogsFailedShutdownSend(t *testing.T) {
	// The initial send succeeds. The send at shutdown fails.
	h := startControl(t, 5*time.Minute, nil, errors.New("connection lost"))
	h.expectSent(t, thermostat.Off)

	logs := h.stop(t)
	if !strings.Contains(logs, `msg="send heater off at shutdown" error="connection lost"`) {
		t.Errorf("failed shutdown send not logged\nlogs:\n%s", logs)
	}
}
