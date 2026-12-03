package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/chrj/z2m-thermostat/internal/thermostat"
)

// errNoValue means that a sensor message has no value for the property.
// zigbee2mqtt sends such messages for availability and other events, and for
// reports of other properties when filtered_cache holds the property.
var errNoValue = errors.New("sensor message has no value for the property")

// errRetained means that a sensor message is a retained message. A retained
// message has no time of measurement. It can be hours old, so it is not a
// reading.
var errRetained = errors.New("sensor message is retained, its age is not known")

// ValueError tells why a value from the sensor is not usable.
type ValueError struct {
	Property string
	Value    float64
	Reason   string
}

func (e *ValueError) Error() string {
	return fmt.Sprintf("%s %g is not usable: %s", e.Property, e.Value, e.Reason)
}

// reading is one value from the sensor and the time it arrived.
type reading struct {
	value float64
	at    time.Time
}

// sensor reads one numeric property from zigbee2mqtt device messages.
type sensor struct {
	property string
	// min and max are the plausible range of the value. A value outside of
	// this range is a sensor or decode fault, and it must not switch the plug.
	min, max float64
}

// value returns the value of the property in a zigbee2mqtt device message.
// For example, the temperature in {"temperature":15.3,"humidity":44.6} is
// 15.3.
func (s sensor) value(payload []byte) (float64, error) {
	var msg map[string]json.RawMessage
	if err := json.Unmarshal(payload, &msg); err != nil {
		return 0, fmt.Errorf("decode sensor message: %w", err)
	}
	raw, ok := msg[s.property]
	// JSON null decodes into a float64 without an error, so it needs its own
	// check.
	if !ok || string(raw) == "null" {
		return 0, errNoValue
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, fmt.Errorf("%s is not a number: %w", s.property, err)
	}
	if v < s.min || v > s.max {
		return 0, &ValueError{
			Property: s.property,
			Value:    v,
			Reason:   fmt.Sprintf("outside of the plausible range %g to %g", s.min, s.max),
		}
	}
	return v, nil
}

// reading returns the reading in a sensor message that arrived at now.
func (s sensor) reading(payload []byte, retained bool, now time.Time) (reading, error) {
	if retained {
		return reading{}, errRetained
	}
	v, err := s.value(payload)
	if err != nil {
		return reading{}, err
	}
	return reading{value: v, at: now}, nil
}

// plugCommand returns the zigbee2mqtt set payload for the plug. When autoOff
// is more than zero, an ON command also starts the countdown on the plug. The
// plug then switches off by itself if no new command arrives in time.
func plugCommand(s thermostat.State, autoOff time.Duration) []byte {
	if s == thermostat.On && autoOff > 0 {
		return fmt.Appendf(nil, `{"state":"ON","countdown_to_turn_off":%d}`, int(autoOff/time.Second))
	}
	return fmt.Appendf(nil, `{"state":"%s"}`, s)
}

// checkPeriod is the time between two checks of the thermostat. A stale
// shutdown is at most this late.
const checkPeriod = 30 * time.Second

// controller switches the plug from sensor readings and periodic checks. Its handlers take the current time as an argument, so that tests
// control the time. Use run to drive the handlers from channels.
type controller struct {
	logger *slog.Logger
	th     *thermostat.Thermostat
	// interval is the time between two sends of an unchanged state.
	interval time.Duration
	send     func(thermostat.State) error
	// now returns the current time for run. It is time.Now outside of tests.
	now func() time.Time

	want thermostat.State
	// fresh is true while readings arrive in time. At the start there is no
	// reading, so fresh is false, and the first check does not log a warning.
	fresh bool
	// lastSent is the time of the last successful send. The zero time makes
	// the next check send.
	lastSent time.Time
}

// run drives the controller until ctx ends. It takes the time of each event
// from now, never from a tick. A tick that waited while a send was slow
// carries an old time.
func (c *controller) run(ctx context.Context, readings <-chan reading, ticks <-chan time.Time) {
	c.start(c.now())
	for {
		select {
		case <-ctx.Done():
			c.stop()
			return
		case r := <-readings:
			c.reading(c.now(), r)
		case <-ticks:
			c.tick(c.now())
		}
	}
}

// start sends Off. The plug stays off until the first reading arrives.
func (c *controller) start(now time.Time) {
	c.logger.Info("plug is off until the first reading")
	c.sendAt(now)
}

// reading handles a sensor reading at now and sends the new state. It
// runs the stale check first, so that after a gap the result is the same
// whether a tick or a reading comes first. It ignores a reading that expired
// while it waited in the queue.
func (c *controller) reading(now time.Time, r reading) {
	changed := c.checkStale(now)
	s, ok := c.th.Observe(now, r.at, r.value)
	if !ok {
		c.logger.Warn("reading expired before it was processed, ignored", "value", r.value, "age", now.Sub(r.at))
		if changed {
			c.sendAt(now)
		}
		return
	}
	if !c.fresh {
		c.logger.Info("readings arrive", "value", r.value)
		c.fresh = true
	}
	c.logger.Info("reading", "value", r.value, "state", s)
	c.update(s, "value", r.value)
	c.sendAt(now)
}

// tick checks the thermostat at now. It sends the state when the state
// changed, when the last send failed, or when interval passed since the last
// send. The repeated sends correct a lost command and restart the countdown
// on the plug.
func (c *controller) tick(now time.Time) {
	changed := c.checkStale(now)
	if changed || c.lastSent.IsZero() || now.Sub(c.lastSent) >= c.interval {
		c.sendAt(now)
	}
}

// checkStale runs the stale check of the thermostat at now. It logs the start
// of a gap in the readings and updates the wanted state. It returns true when
// the state changed.
func (c *controller) checkStale(now time.Time) bool {
	s, stale := c.th.Check(now)
	if stale && c.fresh {
		c.logger.Warn("no reading in the stale-after period, plug forced off")
	}
	c.fresh = !stale
	return c.update(s, "stale", stale)
}

// stop sends Off, so that a stopped controller leaves the plug off.
func (c *controller) stop() {
	if err := c.send(thermostat.Off); err != nil {
		c.logger.Error("send plug off at shutdown", "error", err)
		return
	}
	c.logger.Info("controller stopped, plug is off")
}

// update sets the wanted state and logs a change. It returns true when the
// state changed.
func (c *controller) update(s thermostat.State, attrs ...any) bool {
	if s == c.want {
		return false
	}
	c.logger.Info("plug state changed", append([]any{"from", c.want, "to", s}, attrs...)...)
	c.want = s
	return true
}

// sendAt sends the wanted state. A failed send is logged, and the next tick
// sends again.
func (c *controller) sendAt(now time.Time) {
	if err := c.send(c.want); err != nil {
		c.logger.Error("send plug state", "state", c.want, "error", err)
		c.lastSent = time.Time{}
		return
	}
	c.lastSent = now
}
