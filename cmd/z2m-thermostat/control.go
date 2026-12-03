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

// The plausible range of a sensor temperature in °C. A value outside of this
// range is a sensor or decode fault. Such a value must not switch the heater
// on.
const (
	minPlausibleTemp = -50.0
	maxPlausibleTemp = 100.0
)

// errNoTemperature means that a sensor message has no temperature field.
// zigbee2mqtt sends such messages for availability and other events.
var errNoTemperature = errors.New("sensor message has no temperature")

// errRetained means that a sensor message is a retained message. A retained
// message has no time of measurement. It can be hours old, so it is not a
// reading.
var errRetained = errors.New("sensor message is retained, its age is not known")

// TemperatureError tells why a temperature from the sensor is not usable.
type TemperatureError struct {
	Value  float64
	Reason string
}

func (e *TemperatureError) Error() string {
	return fmt.Sprintf("temperature %g °C is not usable: %s", e.Value, e.Reason)
}

// reading is one temperature from the sensor and the time it arrived.
type reading struct {
	temp float64
	at   time.Time
}

// parseTemperature returns the temperature from a zigbee2mqtt device message,
// for example {"temperature":15.3,"humidity":44.6}.
func parseTemperature(payload []byte) (float64, error) {
	var msg struct {
		Temperature *float64 `json:"temperature"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		return 0, fmt.Errorf("decode sensor message: %w", err)
	}
	if msg.Temperature == nil {
		return 0, errNoTemperature
	}
	t := *msg.Temperature
	if t < minPlausibleTemp || t > maxPlausibleTemp {
		return 0, &TemperatureError{
			Value:  t,
			Reason: fmt.Sprintf("outside of the plausible range %g to %g °C", minPlausibleTemp, maxPlausibleTemp),
		}
	}
	return t, nil
}

// sensorReading returns the reading in a sensor message that arrived at now.
func sensorReading(payload []byte, retained bool, now time.Time) (reading, error) {
	if retained {
		return reading{}, errRetained
	}
	temp, err := parseTemperature(payload)
	if err != nil {
		return reading{}, err
	}
	return reading{temp: temp, at: now}, nil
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

// controller switches the heater from the readings and ticks that run gets.
type controller struct {
	logger *slog.Logger
	th     *thermostat.Thermostat
	// interval is the time between two sends of an unchanged state.
	interval time.Duration
	send     func(thermostat.State) error
}

// run runs the control loop until ctx ends. start is the time at which run
// starts.
//
// run sends the state of the heater at the start, after each reading, and at a
// tick when the state changed. If the state does not change, run sends it again
// when interval passed since the last send. The repeated sends correct a lost
// command and restart the countdown on the plug. After a failed send, run logs
// the error and sends again at the next tick. When ctx ends, run sends Off, so
// that a stopped controller leaves the heater off.
func (c *controller) run(ctx context.Context, start time.Time, readings <-chan reading, ticks <-chan time.Time) {
	want := thermostat.Off
	// At the start there is no reading. This is not a fault, so stale starts
	// as true and the first check does not log a warning.
	stale := true
	// lastSent is the time of the last successful send. The zero time makes
	// the next tick send.
	var lastSent time.Time

	update := func(s thermostat.State, attrs ...any) bool {
		if s == want {
			return false
		}
		c.logger.Info("heater state changed", append([]any{"from", want, "to", s}, attrs...)...)
		want = s
		return true
	}
	sendAt := func(now time.Time) {
		if err := c.send(want); err != nil {
			c.logger.Error("send heater state", "state", want, "error", err)
			lastSent = time.Time{}
			return
		}
		lastSent = now
	}

	c.logger.Info("heater is off until the first temperature reading")
	sendAt(start)

	for {
		select {
		case <-ctx.Done():
			if err := c.send(thermostat.Off); err != nil {
				c.logger.Error("send heater off at shutdown", "error", err)
				return
			}
			c.logger.Info("controller stopped, heater is off")
			return

		case r := <-readings:
			if stale {
				c.logger.Info("temperature readings arrive", "temperature", r.temp)
				stale = false
			}
			s := c.th.Observe(r.at, r.temp)
			c.logger.Info("temperature reading", "temperature", r.temp, "state", s)
			update(s, "temperature", r.temp)
			sendAt(r.at)

		case now := <-ticks:
			s, isStale := c.th.Check(now)
			if isStale && !stale {
				c.logger.Warn("no temperature reading in the stale-after period, heater forced off")
			}
			stale = isStale
			changed := update(s, "stale", isStale)
			if changed || lastSent.IsZero() || now.Sub(lastSent) >= c.interval {
				sendAt(now)
			}
		}
	}
}
