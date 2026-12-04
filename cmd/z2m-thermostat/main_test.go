package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"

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
				"-stale-after", "20m", "-interval", "1m", "-auto-off", "15m",
				"-username", "thermostat", "-password-file", "/run/secrets/mqtt_password"),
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

				username:     "thermostat",
				passwordFile: "/run/secrets/mqtt_password",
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

func TestBrokerPassword(t *testing.T) {
	files := map[string]string{
		"/run/secrets/newline": "s3cret\n",
		"/run/secrets/crlf":    "s3cret\r\n",
		"/run/secrets/spaces":  "pass word \n",
		"/run/secrets/empty":   "\n",
		"/run/secrets/two-lf":  "s3cret\n\n",
		"/run/secrets/bare-cr": "s3cret\r",
		"/run/secrets/no-eol":  "s3cret",
	}
	readFile := func(path string) ([]byte, error) {
		content, ok := files[path]
		if !ok {
			return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
		}
		return []byte(content), nil
	}

	tests := []struct {
		name         string
		username     string
		envPassword  string
		passwordFile string
		want         string
		wantErr      string
	}{
		{name: "no login"},
		{name: "username only", username: "thermostat"},
		{name: "password from the environment", username: "thermostat", envPassword: "s3cret", want: "s3cret"},
		{name: "file with newline", username: "thermostat", passwordFile: "/run/secrets/newline", want: "s3cret"},
		{name: "file with CRLF", username: "thermostat", passwordFile: "/run/secrets/crlf", want: "s3cret"},
		{name: "spaces are part of the password", username: "thermostat", passwordFile: "/run/secrets/spaces", want: "pass word "},
		// Only one line ending is removed. Other bytes are part of the password.
		{name: "second newline is kept", username: "thermostat", passwordFile: "/run/secrets/two-lf", want: "s3cret\n"},
		{name: "bare CR is kept", username: "thermostat", passwordFile: "/run/secrets/bare-cr", want: "s3cret\r"},
		{name: "file without line ending", username: "thermostat", passwordFile: "/run/secrets/no-eol", want: "s3cret"},
		{
			name:         "both sources",
			username:     "thermostat",
			envPassword:  "s3cret",
			passwordFile: "/run/secrets/newline",
			wantErr:      "set the MQTT password in MQTT_PASSWORD or with -password-file, not both",
		},
		{
			name:         "missing file",
			username:     "thermostat",
			passwordFile: "/run/secrets/missing",
			wantErr:      "read -password-file: open /run/secrets/missing: file does not exist",
		},
		{
			name:         "empty file",
			username:     "thermostat",
			passwordFile: "/run/secrets/empty",
			wantErr:      "-password-file /run/secrets/empty is empty, write the MQTT password into it",
		},
		{
			name:        "password without username",
			envPassword: "s3cret",
			wantErr:     "an MQTT password needs a username, set -username",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := brokerPassword(tt.username, tt.envPassword, tt.passwordFile, readFile)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("brokerPassword() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("brokerPassword() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("brokerPassword() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPasswordSource(t *testing.T) {
	tests := []struct {
		envPassword  string
		passwordFile string
		want         string
	}{
		{want: "none"},
		{envPassword: "s3cret", want: "from MQTT_PASSWORD"},
		{passwordFile: "/run/secrets/mqtt_password", want: "from file /run/secrets/mqtt_password"},
	}
	for _, tt := range tests {
		if got := passwordSource(tt.envPassword, tt.passwordFile); got != tt.want {
			t.Errorf("passwordSource(%q, %q) = %q, want %q", tt.envPassword, tt.passwordFile, got, tt.want)
		}
	}
}

func TestConnectHint(t *testing.T) {
	const loginHint = "make sure that -username and the password (MQTT_PASSWORD or -password-file) match a user of the broker"
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "not authorized", err: packets.ErrorRefusedNotAuthorised, want: loginHint},
		{name: "bad username or password", err: packets.ErrorRefusedBadUsernameOrPassword, want: loginHint},
		{name: "wrapped refusal", err: fmt.Errorf("%w : %w", packets.ErrorRefusedNotAuthorised, io.EOF), want: loginHint},
		{name: "network error", err: errors.New("dial tcp 127.0.0.1:1883: connect: connection refused")},
		{name: "other refusal", err: packets.ErrorRefusedServerUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := connectHint(tt.err); got != tt.want {
				t.Errorf("connectHint(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}
