package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chrj/z2m-thermostat/internal/thermostat"
)

var t0 = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

var tempSensor = sensor{property: "temperature", min: -50, max: 100}

func TestSensorValue(t *testing.T) {
	humidity := sensor{property: "humidity", min: 0, max: 100}
	tests := []struct {
		name    string
		sensor  sensor
		payload string
		want    float64
		wantErr string
	}{
		{
			name:    "temperature in a full zigbee2mqtt message",
			sensor:  tempSensor,
			payload: `{"battery":100,"humidity":44.6,"linkquality":152,"temperature":15.3,"temperature_calibration":0}`,
			want:    15.3,
		},
		{
			name:    "humidity in the same message",
			sensor:  humidity,
			payload: `{"battery":100,"humidity":44.6,"linkquality":152,"temperature":15.3}`,
			want:    44.6,
		},
		{
			name:    "whole number",
			sensor:  tempSensor,
			payload: `{"temperature":16}`,
			want:    16,
		},
		{
			name:    "below freezing",
			sensor:  tempSensor,
			payload: `{"temperature":-12.4}`,
			want:    -12.4,
		},
		{
			name:    "no value for the property",
			sensor:  tempSensor,
			payload: `{"battery":100,"humidity":44.6}`,
			wantErr: "sensor message has no value for the property",
		},
		{
			name:    "null value",
			sensor:  tempSensor,
			payload: `{"temperature":null}`,
			wantErr: "sensor message has no value for the property",
		},
		{
			name:    "invalid sensor value too low",
			sensor:  tempSensor,
			payload: `{"temperature":-327.68}`,
			wantErr: "temperature -327.68 is not usable: outside of the plausible range -50 to 100",
		},
		{
			name:    "humidity above its range",
			sensor:  humidity,
			payload: `{"humidity":100.5}`,
			wantErr: "humidity 100.5 is not usable: outside of the plausible range 0 to 100",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.sensor.value([]byte(tt.payload))
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("value() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("value() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("value() = %g, want %g", got, tt.want)
			}
		})
	}
}

func TestSensorValueErrorTypes(t *testing.T) {
	_, err := tempSensor.value([]byte(`{"linkquality":152}`))
	if !errors.Is(err, errNoValue) {
		t.Errorf("missing field: error = %v, want errNoValue", err)
	}

	_, err = tempSensor.value([]byte(`{"temperature":-327.68}`))
	var valErr *ValueError
	if !errors.As(err, &valErr) || valErr.Property != "temperature" || valErr.Value != -327.68 {
		t.Errorf("out of range: error = %v, want *ValueError for temperature -327.68", err)
	}

	_, err = tempSensor.value([]byte(`not json`))
	if err == nil || !strings.HasPrefix(err.Error(), "decode sensor message: ") {
		t.Errorf("not JSON: error = %v, want a decode error", err)
	}

	_, err = sensor{property: "state", min: 0, max: 1}.value([]byte(`{"state":"ON"}`))
	if err == nil || !strings.HasPrefix(err.Error(), "state is not a number: ") {
		t.Errorf("string value: error = %v, want a not-a-number error", err)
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
			want:    reading{value: 4.2, at: t0},
		},
		{
			name:     "retained message is not a reading",
			payload:  `{"temperature":4.2}`,
			retained: true,
			wantErr:  errRetained,
		},
		{
			name:    "message without the property",
			payload: `{"linkquality":152}`,
			wantErr: errNoValue,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tempSensor.reading([]byte(tt.payload), tt.retained, t0)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("reading() error = %v, want %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("reading() = %+v, want %+v", got, tt.want)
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

// recorder holds the states that a test controller sends.
type recorder struct {
	sent []string
	errs []error
}

// send records s. It returns the next error from errs, or nil when errs is
// empty.
func (r *recorder) send(s thermostat.State) error {
	r.sent = append(r.sent, s.String())
	if len(r.errs) == 0 {
		return nil
	}
	err := r.errs[0]
	r.errs = r.errs[1:]
	return err
}

// take returns the states sent since the last call, joined with spaces.
func (r *recorder) take() string {
	got := strings.Join(r.sent, " ")
	r.sent = nil
	return got
}

// newController returns a controller with the thresholds 5 °C and 8 °C, a
// stale-after period of 90 minutes, and the given resend interval. The first
// sends return the errors in sendErrs, in sequence.
func newController(t *testing.T, interval time.Duration, sendErrs ...error) (*controller, *recorder, *bytes.Buffer) {
	t.Helper()
	th, err := thermostat.New(thermostat.Config{OnAt: 5, OffAt: 8, StaleAfter: 90 * time.Minute})
	if err != nil {
		t.Fatalf("thermostat.New() error = %v", err)
	}
	rec := &recorder{errs: sendErrs}
	logs := &bytes.Buffer{}
	c := &controller{
		logger:   slog.New(slog.NewTextHandler(logs, nil)),
		th:       th,
		interval: interval,
		send:     rec.send,
	}
	return c, rec, logs
}

// event is one reading or one tick, and the sends that it must cause.
type event struct {
	tick  bool
	value float64       // reading only
	at    time.Duration // when the reading arrived, or when the tick ran
	late  time.Duration // reading only: the time it waited before processing
	want  string        // the states sent, or "" for no send
}

func TestController(t *testing.T) {
	tests := []struct {
		name     string
		interval time.Duration
		sendErrs []error
		events   []event
	}{
		{
			name: "follows the hysteresis",
			events: []event{
				{value: 6, at: 0, want: "OFF"},
				{value: 4.8, at: time.Minute, want: "ON"},
				{value: 7, at: 2 * time.Minute, want: "ON"},
				{value: 8, at: 3 * time.Minute, want: "OFF"},
				{value: 6, at: 4 * time.Minute, want: "OFF"},
			},
		},
		{
			name: "tick sends an unchanged state only after the interval",
			events: []event{
				{value: 4, at: 0, want: "ON"},
				{tick: true, at: 30 * time.Second},
				{tick: true, at: 4*time.Minute + 30*time.Second},
				{tick: true, at: 5 * time.Minute, want: "ON"},
				{tick: true, at: 9 * time.Minute},
				{tick: true, at: 10 * time.Minute, want: "ON"},
			},
		},
		{
			name: "a reading resets the resend interval",
			events: []event{
				{value: 4, at: 0, want: "ON"},
				{value: 6, at: 4 * time.Minute, want: "ON"},
				{tick: true, at: 5 * time.Minute},
				{tick: true, at: 9 * time.Minute, want: "ON"},
			},
		},
		{
			name: "tick before the first reading sends off after the interval",
			events: []event{
				{tick: true, at: 30 * time.Second},
				{tick: true, at: 5 * time.Minute, want: "OFF"},
			},
		},
		{
			name: "stale readings force the heater off",
			events: []event{
				{value: 4, at: 0, want: "ON"},
				{tick: true, at: 90 * time.Minute, want: "ON"},
				{tick: true, at: 90*time.Minute + 30*time.Second, want: "OFF"},
				{value: 6, at: 95 * time.Minute, want: "OFF"},
				{value: 5, at: 96 * time.Minute, want: "ON"},
			},
		},
		{
			name: "reading after a gap starts from off without a tick first",
			events: []event{
				{value: 4, at: 0, want: "ON"},
				{value: 6, at: 90*time.Minute + 10*time.Second, want: "OFF"},
				{value: 5, at: 91 * time.Minute, want: "ON"},
			},
		},
		{
			name: "expired reading after a gap still sends off",
			events: []event{
				{value: 4, at: 0, want: "ON"},
				{value: 3, at: time.Minute, late: 90*time.Minute + 10*time.Second, want: "OFF"},
			},
		},
		{
			name:     "stale shutdown does not wait for the interval",
			interval: 2 * time.Hour,
			events: []event{
				{value: 4, at: 0, want: "ON"},
				{tick: true, at: 30 * time.Second},
				{tick: true, at: 90*time.Minute + 30*time.Second, want: "OFF"},
			},
		},
		{
			name: "expired queued reading does not switch the heater on",
			events: []event{
				{value: 4, at: 0, want: "ON"},
				{tick: true, at: 91 * time.Minute, want: "OFF"},
				// Arrived at 1m, processed at 91m10s after a slow send.
				{value: 3, at: time.Minute, late: 90*time.Minute + 10*time.Second},
				{tick: true, at: 91*time.Minute + 30*time.Second},
				{value: 3, at: 92 * time.Minute, want: "ON"},
			},
		},
		{
			name:     "failed send is retried at the next tick",
			sendErrs: []error{errors.New("broker unreachable")}, // the start send
			events: []event{
				{tick: true, at: 30 * time.Second, want: "OFF"},
				{tick: true, at: time.Minute},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			interval := tt.interval
			if interval == 0 {
				interval = 5 * time.Minute
			}
			c, rec, logs := newController(t, interval, tt.sendErrs...)
			c.start(t0)
			if got := rec.take(); got != "OFF" {
				t.Fatalf("start sent %q, want %q", got, "OFF")
			}
			for i, e := range tt.events {
				if e.tick {
					c.tick(t0.Add(e.at))
				} else {
					c.reading(t0.Add(e.at+e.late), reading{value: e.value, at: t0.Add(e.at)})
				}
				if got := rec.take(); got != e.want {
					t.Fatalf("event %d %+v: sent %q, want %q\nlogs:\n%s", i, e, got, e.want, logs)
				}
			}
			c.stop()
			if got := rec.take(); got != "OFF" {
				t.Errorf("stop sent %q, want %q", got, "OFF")
			}
		})
	}
}

func TestControllerHighOn(t *testing.T) {
	// A dehumidifier: on at 60 %, off at 50 %.
	c, rec, _ := newController(t, 5*time.Minute)
	th, err := thermostat.New(thermostat.Config{OnAt: 60, OffAt: 50, StaleAfter: 90 * time.Minute})
	if err != nil {
		t.Fatalf("thermostat.New() error = %v", err)
	}
	c.th = th
	c.start(t0)
	rec.take()

	for i, e := range []struct {
		value float64
		want  string
	}{
		{value: 55, want: "OFF"},
		{value: 60, want: "ON"},
		{value: 52, want: "ON"},
		{value: 50, want: "OFF"},
		{value: 58, want: "OFF"},
	} {
		at := t0.Add(time.Duration(i) * time.Minute)
		c.reading(at, reading{value: e.value, at: at})
		if got := rec.take(); got != e.want {
			t.Errorf("reading %d (%g): sent %q, want %q", i, e.value, got, e.want)
		}
	}
}

func TestControllerLogs(t *testing.T) {
	tests := []struct {
		name     string
		sendErrs []error
		run      func(c *controller)
		want     []string // each must appear exactly once
	}{
		{
			name: "stale warning once per gap",
			run: func(c *controller) {
				c.start(t0)
				c.tick(t0.Add(5 * time.Minute)) // before the first reading: no warning
				c.reading(t0.Add(6*time.Minute), reading{value: 4, at: t0.Add(6 * time.Minute)})
				c.tick(t0.Add(97 * time.Minute))
				c.tick(t0.Add(102 * time.Minute))
				c.tick(t0.Add(107 * time.Minute))
			},
			want: []string{`level=WARN msg="no reading in the stale-after period, plug forced off"`},
		},
		{
			name: "gap found by a reading",
			run: func(c *controller) {
				c.start(t0)
				c.reading(t0, reading{value: 4, at: t0})
				at := t0.Add(90*time.Minute + 10*time.Second)
				c.reading(at, reading{value: 6, at: at})
			},
			want: []string{
				`level=WARN msg="no reading in the stale-after period, plug forced off"`,
				`msg="plug state changed" from=ON to=OFF stale=true`,
			},
		},
		{
			name: "expired reading",
			run: func(c *controller) {
				c.start(t0)
				c.reading(t0.Add(91*time.Minute+10*time.Second), reading{value: 3, at: t0.Add(time.Minute)})
			},
			want: []string{`level=WARN msg="reading expired before it was processed, ignored" value=3 age=1h30m10s`},
		},
		{
			name: "state change",
			run: func(c *controller) {
				c.start(t0)
				c.reading(t0, reading{value: 4, at: t0})
			},
			want: []string{`msg="plug state changed" from=OFF to=ON value=4`},
		},
		{
			name:     "send error",
			sendErrs: []error{errors.New("broker unreachable")},
			run: func(c *controller) {
				c.start(t0)
				c.stop()
			},
			want: []string{
				`level=ERROR msg="send plug state" state=OFF error="broker unreachable"`,
				`msg="controller stopped, plug is off"`,
			},
		},
		{
			name:     "failed send at shutdown",
			sendErrs: []error{nil, errors.New("connection lost")},
			run: func(c *controller) {
				c.start(t0)
				c.stop()
			},
			want: []string{`level=ERROR msg="send plug off at shutdown" error="connection lost"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _, logs := newController(t, 5*time.Minute, tt.sendErrs...)
			tt.run(c)
			for _, w := range tt.want {
				if n := strings.Count(logs.String(), w); n != 1 {
					t.Errorf("log line %q appears %d times, want 1\nlogs:\n%s", w, n, logs)
				}
			}
		})
	}
}

// TestControllerRunUsesClock makes sure that run gives each event the time
// from now, and not the time that a tick carries.
func TestControllerRunUsesClock(t *testing.T) {
	c, _, _ := newController(t, 2*time.Hour)
	sent := make(chan string, 8)
	c.send = func(s thermostat.State) error {
		sent <- s.String()
		return nil
	}
	var clock atomic.Int64
	clock.Store(t0.UnixNano())
	c.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }

	readings := make(chan reading)
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.run(ctx, readings, ticks)
	}()
	defer func() {
		cancel()
		<-done
	}()

	expect := func(want string) {
		t.Helper()
		select {
		case got := <-sent:
			if got != want {
				t.Fatalf("sent %s, want %s", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no send within 2s, want %s", want)
		}
	}

	expect("OFF")
	readings <- reading{value: 4, at: t0}
	expect("ON")

	// The clock moves only after the send, so run has read it already.
	clock.Store(t0.Add(91 * time.Minute).UnixNano())
	ticks <- t0 // an old tick time: by it, the reading is still fresh
	expect("OFF")

	cancel()
	expect("OFF")
	<-done
	if n := len(sent); n != 0 {
		t.Fatalf("%d unexpected sends", n)
	}
}
