package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/chrj/z2m-thermostat/internal/thermostat"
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
				property:   "temperature",
				min:        -50,
				max:        100,
				onAt:       5,
				offAt:      8,
				staleAfter: 90 * time.Minute,
				interval:   5 * time.Minute,
			},
		},
		{
			name: "all flags",
			args: with("-broker", "tcp://10.0.0.1:1883", "-client-id", "heater-2", "-base-topic", "z2m",
				"-property", "humidity", "-min", "0", "-max", "95",
				"-stale-after", "20m", "-interval", "1m", "-auto-off", "15m"),
			want: config{
				broker:     "tcp://10.0.0.1:1883",
				clientID:   "heater-2",
				baseTopic:  "z2m",
				sensor:     "garage",
				plug:       "garage-heater",
				property:   "humidity",
				min:        0,
				max:        95,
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
			wantErr: "flag -off (NaN) must be from -min (-50) to -max (100), the plausible range of the sensor",
		},
		{
			name:    "infinite off",
			args:    []string{"-sensor", "garage", "-plug", "garage-heater", "-on", "5", "-off", "+Inf"},
			wantErr: "flag -off (+Inf) must be from -min (-50) to -max (100), the plausible range of the sensor",
		},
		{
			name:    "on below the plausible range",
			args:    []string{"-sensor", "garage", "-plug", "garage-heater", "-on", "-60", "-off", "8"},
			wantErr: "flag -on (-60) must be from -min (-50) to -max (100), the plausible range of the sensor",
		},
		{
			name:    "on outside a custom range",
			args:    []string{"-sensor", "basement", "-plug", "dehumidifier", "-property", "humidity", "-min", "0", "-max", "100", "-on", "60", "-off", "-5"},
			wantErr: "flag -off (-5) must be from -min (0) to -max (100), the plausible range of the sensor",
		},
		{
			name:    "empty property",
			args:    with("-property", ""),
			wantErr: "flag -property must not be empty, use the name of a numeric property of the sensor, for example temperature",
		},
		{
			name:    "min not less than max",
			args:    with("-min", "100", "-max", "0"),
			wantErr: "flag -min (100) must be less than -max (0), and both must be finite numbers",
		},
		{
			name:    "infinite max",
			args:    with("-max", "+Inf"),
			wantErr: "flag -min (-50) must be less than -max (+Inf), and both must be finite numbers",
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

// fakeToken is an mqtt.Token that is complete at once, or never when timeout
// is true.
type fakeToken struct {
	err     error
	timeout bool
}

func (t fakeToken) Wait() bool                     { return !t.timeout }
func (t fakeToken) WaitTimeout(time.Duration) bool { return !t.timeout }
func (t fakeToken) Error() error                   { return t.err }
func (t fakeToken) Done() <-chan struct{} {
	ch := make(chan struct{})
	if !t.timeout {
		close(ch)
	}
	return ch
}

// fakeClient records each publish and returns token.
type fakeClient struct {
	open      bool
	token     fakeToken
	published []string
}

func (c *fakeClient) IsConnectionOpen() bool { return c.open }

func (c *fakeClient) Publish(topic string, qos byte, retained bool, payload any) mqtt.Token {
	c.published = append(c.published, fmt.Sprintf("%s qos=%d retained=%t %s", topic, qos, retained, payload))
	return c.token
}

func TestPublisher(t *testing.T) {
	const topic = "zigbee2mqtt/garage-heater/set"
	tests := []struct {
		name          string
		client        fakeClient
		wantErr       string
		wantPublished []string
	}{
		{
			name:          "connected",
			client:        fakeClient{open: true},
			wantPublished: []string{`zigbee2mqtt/garage-heater/set qos=0 retained=false {"state":"ON","countdown_to_turn_off":900}`},
		},
		{
			// paho drops a QoS 0 message while it reconnects and reports
			// no error, so publisher must not publish at all.
			name:    "reconnecting",
			client:  fakeClient{open: false},
			wantErr: "publish ON to zigbee2mqtt/garage-heater/set: no open connection to the broker",
		},
		{
			name:          "broker error",
			client:        fakeClient{open: true, token: fakeToken{err: errors.New("connection reset")}},
			wantErr:       "publish ON to zigbee2mqtt/garage-heater/set: connection reset",
			wantPublished: []string{`zigbee2mqtt/garage-heater/set qos=0 retained=false {"state":"ON","countdown_to_turn_off":900}`},
		},
		{
			name:          "no answer",
			client:        fakeClient{open: true, token: fakeToken{timeout: true}},
			wantErr:       "publish ON to zigbee2mqtt/garage-heater/set: no answer in 10s",
			wantPublished: []string{`zigbee2mqtt/garage-heater/set qos=0 retained=false {"state":"ON","countdown_to_turn_off":900}`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := tt.client
			err := publisher(&c, topic, 15*time.Minute)(thermostat.On)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("send error = %v, want nil", err)
			case tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr):
				t.Fatalf("send error = %v, want %q", err, tt.wantErr)
			}
			if fmt.Sprint(c.published) != fmt.Sprint(tt.wantPublished) {
				t.Errorf("published %q, want %q", c.published, tt.wantPublished)
			}
		})
	}
}
