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

// control runs the control loop until ctx ends. It sends the state of the
// heater at the start, after each reading, and at each tick. The repeated
// sends correct a lost command and restart the countdown on the plug. When ctx
// ends, control sends Off, so that a stopped controller leaves the heater off.
//
// A failed send does not stop the loop. control logs the error, and the next
// reading or tick sends the state again.
func control(ctx context.Context, logger *slog.Logger, th *thermostat.Thermostat, readings <-chan reading, ticks <-chan time.Time, send func(thermostat.State) error) {
	want := thermostat.Off
	// At the start there is no reading. This is not a fault, so stale starts
	// as true and the first Check does not log a warning.
	stale := true

	apply := func(s thermostat.State, attrs ...any) {
		if s != want {
			logger.Info("heater state changed", append([]any{"from", want, "to", s}, attrs...)...)
			want = s
		}
		if err := send(want); err != nil {
			logger.Error("send heater state", "state", want, "error", err)
		}
	}

	logger.Info("heater is off until the first temperature reading")
	apply(thermostat.Off)

	for {
		select {
		case <-ctx.Done():
			if err := send(thermostat.Off); err != nil {
				logger.Error("send heater off at shutdown", "error", err)
				return
			}
			logger.Info("controller stopped, heater is off")
			return

		case r := <-readings:
			if stale {
				logger.Info("temperature readings arrive", "temperature", r.temp)
				stale = false
			}
			s := th.Observe(r.at, r.temp)
			logger.Info("temperature reading", "temperature", r.temp, "state", s)
			apply(s, "temperature", r.temp)

		case now := <-ticks:
			s, isStale := th.Check(now)
			if isStale && !stale {
				logger.Warn("no temperature reading in the stale-after period, heater forced off")
			}
			stale = isStale
			apply(s, "stale", isStale)
		}
	}
}
