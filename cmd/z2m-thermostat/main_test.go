package main

import (
	"errors"
	"flag"
	"io"
	"testing"
	"time"
)

func TestParseFlags(t *testing.T) {
	required := []string{"-sensor", "garage", "-plug", "garage-heater", "-on", "5", "-off", "8"}
	with := func(extra ...string) []string {
		return append(append([]string{}, required...), extra...)
	}

	tests := []struct {
		name    string
		args    []string
		want    config
		wantErr string
	}{
		{
			name: "required flags and defaults",
			args: required,
			want: config{
				broker:     "tcp://mqtt:1883",
				clientID:   "z2m-thermostat",
				baseTopic:  "zigbee2mqtt",
				sensor:     "garage",
				plug:       "garage-heater",
				onAt:       5,
				offAt:      8,
				staleAfter: 90 * time.Minute,
				interval:   5 * time.Minute,
			},
		},
		{
			name: "all flags",
			args: with("-broker", "tcp://10.0.0.1:1883", "-client-id", "heater-2", "-base-topic", "z2m",
				"-stale-after", "20m", "-interval", "1m", "-auto-off", "15m"),
			want: config{
				broker:     "tcp://10.0.0.1:1883",
				clientID:   "heater-2",
				baseTopic:  "z2m",
				sensor:     "garage",
				plug:       "garage-heater",
				onAt:       5,
				offAt:      8,
				staleAfter: 20 * time.Minute,
				interval:   time.Minute,
				autoOff:    15 * time.Minute,
			},
		},
		{
			name:    "missing on",
			args:    []string{"-sensor", "garage", "-plug", "garage-heater", "-off", "8"},
			wantErr: "flag -on is required, run with -h for a description",
		},
		{
			name:    "missing sensor",
			args:    []string{"-plug", "garage-heater", "-on", "5", "-off", "8"},
			wantErr: "flag -sensor is required, run with -h for a description",
		},
		{
			name:    "wildcard in sensor",
			args:    []string{"-sensor", "+", "-plug", "garage-heater", "-on", "5", "-off", "8"},
			wantErr: `flag -sensor ("+") must not be empty and must not contain the MQTT wildcards + or #`,
		},
		{
			name:    "empty plug",
			args:    []string{"-sensor", "garage", "-plug", "", "-on", "5", "-off", "8"},
			wantErr: `flag -plug ("") must not be empty and must not contain the MQTT wildcards + or #`,
		},
		{
			name:    "NaN off",
			args:    []string{"-sensor", "garage", "-plug", "garage-heater", "-on", "5", "-off", "NaN"},
			wantErr: "flag -off (NaN) must be between -50 and 100 °C, the plausible range of a sensor",
		},
		{
			name:    "infinite off",
			args:    []string{"-sensor", "garage", "-plug", "garage-heater", "-on", "5", "-off", "+Inf"},
			wantErr: "flag -off (+Inf) must be between -50 and 100 °C, the plausible range of a sensor",
		},
		{
			name:    "on below the plausible range",
			args:    []string{"-sensor", "garage", "-plug", "garage-heater", "-on", "-60", "-off", "8"},
			wantErr: "flag -on (-60) must be between -50 and 100 °C, the plausible range of a sensor",
		},
		{
			name:    "zero interval",
			args:    with("-interval", "0s"),
			wantErr: "flag -interval (0s) must be at least 30s, the time between two checks",
		},
		{
			name:    "interval shorter than the check period",
			args:    with("-interval", "10s"),
			wantErr: "flag -interval (10s) must be at least 30s, the time between two checks",
		},
		{
			name:    "stale-after too short",
			args:    with("-stale-after", "45s"),
			wantErr: "flag -stale-after (45s) must be at least 1m0s",
		},
		{
			name:    "auto-off not longer than interval",
			args:    with("-auto-off", "5m"),
			wantErr: "flag -auto-off (5m0s) must be longer than -interval (5m0s) plus 30s, so that each new countdown starts before the last one ends",
		},
		{
			name:    "auto-off not longer than interval plus the check period",
			args:    with("-auto-off", "5m30s"),
			wantErr: "flag -auto-off (5m30s) must be longer than -interval (5m0s) plus 30s, so that each new countdown starts before the last one ends",
		},
		{
			name:    "negative auto-off",
			args:    with("-auto-off", "-1m"),
			wantErr: "flag -auto-off (-1m0s) must not be negative, use 0 to disable it",
		},
		{
			name:    "fractional auto-off",
			args:    with("-auto-off", "900.5s"),
			wantErr: "flag -auto-off (15m0.5s) must be whole seconds",
		},
		{
			name:    "auto-off longer than the plug accepts",
			args:    with("-auto-off", "19h"),
			wantErr: "flag -auto-off (19h0m0s) must be at most 18h12m15s, the longest countdown of the plug",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseFlags(tt.args, io.Discard)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("parseFlags() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseFlags() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("parseFlags() =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

func TestParseFlagsHelp(t *testing.T) {
	_, err := parseFlags([]string{"-h"}, io.Discard)
	if !errors.Is(err, flag.ErrHelp) {
		t.Errorf("parseFlags(-h) error = %v, want flag.ErrHelp", err)
	}
}

func TestSubackError(t *testing.T) {
	tests := []struct {
		name    string
		result  map[string]byte
		wantErr string
	}{
		{name: "granted QoS 0", result: map[string]byte{"zigbee2mqtt/garage": 0}},
		{name: "granted QoS 1", result: map[string]byte{"zigbee2mqtt/garage": 1}},
		{
			name:    "rejected",
			result:  map[string]byte{"zigbee2mqtt/garage": 0x80},
			wantErr: "broker rejected the subscription to zigbee2mqtt/garage (SUBACK 0x80), make sure that the broker ACL lets this client read the topic",
		},
		{
			name:    "no result for the topic",
			result:  map[string]byte{"zigbee2mqtt/office": 0},
			wantErr: "broker sent no SUBACK result for zigbee2mqtt/garage",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := subackError("zigbee2mqtt/garage", tt.result)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("subackError() = %v, want nil", err)
				}
				return
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("subackError() = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestTopics(t *testing.T) {
	c := config{baseTopic: "zigbee2mqtt", sensor: "garage", plug: "garage-heater"}
	if got := c.sensorTopic(); got != "zigbee2mqtt/garage" {
		t.Errorf("sensorTopic() = %q, want %q", got, "zigbee2mqtt/garage")
	}
	if got := c.plugTopic(); got != "zigbee2mqtt/garage-heater/set" {
		t.Errorf("plugTopic() = %q, want %q", got, "zigbee2mqtt/garage-heater/set")
	}
}
