// Command z2m-thermostat switches a zigbee2mqtt plug on and off from a numeric
// value of a zigbee2mqtt sensor, for example a temperature or a humidity.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"

	"github.com/chrj/z2m-thermostat/internal/thermostat"
)

const (
	// mqttTimeout is the maximum time to wait for the broker to accept a
	// subscribe or a publish.
	mqttTimeout = 10 * time.Second
	// connectRetry is the time between two connection attempts at the start.
	connectRetry = 10 * time.Second
	// subackFailure is the SUBACK return code for a rejected subscription.
	subackFailure = 0x80
	// minStaleAfter is the shortest -stale-after. It is two check periods.
	minStaleAfter = 2 * checkPeriod
	// maxAutoOff is the longest countdown that zigbee2mqtt accepts for
	// countdown_to_turn_off (65535 seconds).
	maxAutoOff = 65535 * time.Second
	// passwordEnv is the environment variable that can hold the MQTT
	// password. There is no password flag, because the command line of a
	// process is visible to other users of the host.
	passwordEnv = "MQTT_PASSWORD"
)

// version is the release version. The image build sets it with -ldflags.
var version = "dev"

type config struct {
	broker     string
	clientID   string
	baseTopic  string
	sensor     string
	plug       string
	property   string
	min        float64
	max        float64
	onAt       float64
	offAt      float64
	staleAfter time.Duration
	interval   time.Duration
	autoOff    time.Duration
	// username and passwordFile are for a broker that requires a login.
	username     string
	passwordFile string
}

func (c config) sensorTopic() string { return c.baseTopic + "/" + c.sensor }
func (c config) plugTopic() string   { return c.baseTopic + "/" + c.plug + "/set" }

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(logger, os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		logger.Error("z2m-thermostat stopped", "error", err)
		os.Exit(1)
	}
}

func parseFlags(args []string, output io.Writer) (config, error) {
	var c config
	fs := flag.NewFlagSet("z2m-thermostat", flag.ContinueOnError)
	fs.SetOutput(output)
	fs.StringVar(&c.broker, "broker", "tcp://mqtt:1883", "MQTT broker URL")
	fs.StringVar(&c.clientID, "client-id", "z2m-thermostat", "MQTT client ID, unique for each running controller")
	fs.StringVar(&c.baseTopic, "base-topic", "zigbee2mqtt", "zigbee2mqtt base topic")
	fs.StringVar(&c.sensor, "sensor", "", "friendly name of the sensor (required)")
	fs.StringVar(&c.plug, "plug", "", "friendly name of the plug (required)")
	fs.StringVar(&c.property, "property", "temperature", "numeric property of the sensor to read, for example temperature or humidity")
	fs.Float64Var(&c.min, "min", -50, "lowest plausible value; a lower value is a sensor fault")
	fs.Float64Var(&c.max, "max", 100, "highest plausible value; a higher value is a sensor fault")
	fs.Float64Var(&c.onAt, "on", 0, "switch the plug on when the value gets to this (required)")
	fs.Float64Var(&c.offAt, "off", 0, "switch the plug off when the value gets to this (required)")
	fs.DurationVar(&c.staleAfter, "stale-after", 90*time.Minute, "switch the plug off when the last reading is older than this")
	fs.DurationVar(&c.interval, "interval", 5*time.Minute, "time between two sends of an unchanged plug state")
	fs.DurationVar(&c.autoOff, "auto-off", 0, "countdown_to_turn_off sent with each ON command (0 disables it)")
	fs.StringVar(&c.username, "username", "", "MQTT username, if the broker requires a login")
	fs.StringVar(&c.passwordFile, "password-file", "", "file that holds the MQTT password, for example a Docker secret (or set "+passwordEnv+")")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}

	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	for _, name := range []string{"sensor", "plug", "on", "off"} {
		if !set[name] {
			return config{}, fmt.Errorf("flag -%s is required, run with -h for a description", name)
		}
	}
	for name, v := range map[string]string{"sensor": c.sensor, "plug": c.plug, "base-topic": c.baseTopic} {
		if v == "" || strings.ContainsAny(v, "+#") {
			return config{}, fmt.Errorf("flag -%s (%q) must not be empty and must not contain the MQTT wildcards + or #", name, v)
		}
	}
	if c.property == "" {
		return config{}, errors.New("flag -property must not be empty, use the name of a numeric property of the sensor, for example temperature")
	}
	if math.IsNaN(c.min) || math.IsNaN(c.max) || math.IsInf(c.min, 0) || math.IsInf(c.max, 0) || c.min >= c.max {
		return config{}, fmt.Errorf("flag -min (%g) must be less than -max (%g), and both must be finite numbers", c.min, c.max)
	}
	for name, v := range map[string]float64{"on": c.onAt, "off": c.offAt} {
		if math.IsNaN(v) || v < c.min || v > c.max {
			return config{}, fmt.Errorf("flag -%s (%g) must be from -min (%g) to -max (%g), the plausible range of the sensor", name, v, c.min, c.max)
		}
	}
	if c.interval < checkPeriod {
		return config{}, fmt.Errorf("flag -interval (%s) must be at least %s, the time between two checks", c.interval, checkPeriod)
	}
	if c.staleAfter < minStaleAfter {
		return config{}, fmt.Errorf("flag -stale-after (%s) must be at least %s", c.staleAfter, minStaleAfter)
	}
	if err := validateAutoOff(c.autoOff, c.interval); err != nil {
		return config{}, err
	}
	return c, nil
}

func validateAutoOff(autoOff, interval time.Duration) error {
	switch {
	case autoOff == 0:
		return nil
	case autoOff < 0:
		return fmt.Errorf("flag -auto-off (%s) must not be negative, use 0 to disable it", autoOff)
	case autoOff%time.Second != 0:
		return fmt.Errorf("flag -auto-off (%s) must be whole seconds", autoOff)
	case autoOff > maxAutoOff:
		return fmt.Errorf("flag -auto-off (%s) must be at most %s, the longest countdown of the plug", autoOff, maxAutoOff)
	case autoOff <= interval+checkPeriod:
		// A resend waits for the next check, so it can come checkPeriod
		// after interval.
		return fmt.Errorf("flag -auto-off (%s) must be longer than -interval (%s) plus %s, so that each new countdown starts before the last one ends", autoOff, interval, checkPeriod)
	}
	return nil
}

func run(logger *slog.Logger, args []string) error {
	cfg, err := parseFlags(args, os.Stderr)
	if err != nil {
		return err
	}
	thCfg := thermostat.Config{OnAt: cfg.onAt, OffAt: cfg.offAt, StaleAfter: cfg.staleAfter}
	th, err := thermostat.New(thCfg)
	if err != nil {
		return err
	}
	sens := sensor{property: cfg.property, min: cfg.min, max: cfg.max}
	envPassword := os.Getenv(passwordEnv)
	password, err := brokerPassword(cfg.username, envPassword, cfg.passwordFile, os.ReadFile)
	if err != nil {
		return err
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// fail stops the controller with a cause. The process then exits with an
	// error, and the container runtime restarts it.
	ctx, fail := context.WithCancelCause(sigCtx)
	defer fail(nil)

	logger.Info("starting",
		"version", version,
		"broker", cfg.broker,
		"sensor_topic", cfg.sensorTopic(),
		"plug_topic", cfg.plugTopic(),
		"property", cfg.property,
		"rule", thCfg.String(),
		"plausible_min", cfg.min,
		"plausible_max", cfg.max,
		"stale_after", cfg.staleAfter,
		"interval", cfg.interval,
		"auto_off", cfg.autoOff,
		"username", cfg.username,
		"password", passwordSource(envPassword, cfg.passwordFile),
	)

	// The buffer holds many readings. The sensor sends a few readings each
	// hour, so the buffer is never full in normal operation.
	readings := make(chan reading, 16)
	onMessage := func(_ mqtt.Client, m mqtt.Message) {
		r, err := sens.reading(m.Payload(), m.Retained(), time.Now())
		switch {
		case errors.Is(err, errNoValue):
			logger.Debug("sensor message has no value for the property", "topic", m.Topic(), "property", cfg.property)
			return
		case errors.Is(err, errRetained):
			logger.Info("retained sensor message ignored, its age is not known", "topic", m.Topic())
			return
		case err != nil:
			logger.Warn("sensor message ignored", "topic", m.Topic(), "error", err)
			return
		}
		select {
		case readings <- r:
		default:
			logger.Warn("reading dropped, the controller is busy", "topic", m.Topic(), "value", r.value)
		}
	}

	opts := mqtt.NewClientOptions().
		AddBroker(cfg.broker).
		SetClientID(cfg.clientID).
		// The write timeout also limits how long Publish waits to queue a
		// message. Without it, paho waits 30 s and network writes have no
		// limit, so a stalled broker blocks the control loop.
		SetWriteTimeout(mqttTimeout).
		SetUsername(cfg.username).
		SetPassword(password).
		SetAutoReconnect(true).
		SetMaxReconnectInterval(time.Minute).
		SetOnConnectHandler(func(c mqtt.Client) {
			// The session is clean, so each new connection must subscribe
			// again.
			tok := c.Subscribe(cfg.sensorTopic(), 0, onMessage)
			if !tok.WaitTimeout(mqttTimeout) {
				fail(fmt.Errorf("subscribe to %s: no answer from %s in %s", cfg.sensorTopic(), cfg.broker, mqttTimeout))
				return
			}
			if err := tok.Error(); err != nil {
				fail(fmt.Errorf("subscribe to %s: %w", cfg.sensorTopic(), err))
				return
			}
			// paho does not set an error when the broker rejects a
			// subscription. The rejection is only in the per-topic result.
			st, ok := tok.(*mqtt.SubscribeToken)
			if !ok {
				fail(fmt.Errorf("subscribe to %s: unexpected token type %T", cfg.sensorTopic(), tok))
				return
			}
			if err := subackError(cfg.sensorTopic(), st.Result()); err != nil {
				fail(err)
				return
			}
			logger.Info("connected to broker", "broker", cfg.broker, "subscribed", cfg.sensorTopic())
		}).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			logger.Warn("connection to broker lost, reconnecting", "broker", cfg.broker, "error", err)
		})
	client := mqtt.NewClient(opts)

	if err := connect(ctx, logger, client, cfg.broker); err != nil {
		if ctx.Err() != nil {
			return stopCause(sigCtx, ctx)
		}
		return err
	}
	defer client.Disconnect(250)

	ticker := time.NewTicker(checkPeriod)
	defer ticker.Stop()
	c := &controller{
		logger:   logger,
		th:       th,
		interval: cfg.interval,
		send:     publisher(client, cfg.plugTopic(), cfg.autoOff),
		now:      time.Now,
	}
	c.run(ctx, readings, ticker.C)
	return stopCause(sigCtx, ctx)
}

// brokerPassword returns the MQTT password. It comes from envPassword, the
// value of MQTT_PASSWORD, or from the file at passwordFile. Only one of the two
// can be set, and a password needs a username. The error never holds the
// password.
func brokerPassword(username, envPassword, passwordFile string, readFile func(string) ([]byte, error)) (string, error) {
	if envPassword != "" && passwordFile != "" {
		return "", fmt.Errorf("set the MQTT password in %s or with -password-file, not both", passwordEnv)
	}
	password := envPassword
	if passwordFile != "" {
		b, err := readFile(passwordFile)
		if err != nil {
			return "", fmt.Errorf("read -password-file: %w", err)
		}
		// A password file often ends with a line ending, for example when
		// echo wrote it. Remove one "\n" or "\r\n". All other bytes are part
		// of the password.
		password = string(b)
		if p, ok := strings.CutSuffix(password, "\r\n"); ok {
			password = p
		} else {
			password = strings.TrimSuffix(password, "\n")
		}
		if password == "" {
			return "", fmt.Errorf("-password-file %s is empty, write the MQTT password into it", passwordFile)
		}
	}
	if password != "" && username == "" {
		return "", errors.New("an MQTT password needs a username, set -username")
	}
	return password, nil
}

// passwordSource tells where the MQTT password comes from, for the log. It
// never returns the password.
func passwordSource(envPassword, passwordFile string) string {
	switch {
	case passwordFile != "":
		return "from file " + passwordFile
	case envPassword != "":
		return "from " + passwordEnv
	}
	return "none"
}

// connectHint returns the next step for a refused login, or "" for other
// connection errors.
func connectHint(err error) string {
	if errors.Is(err, packets.ErrorRefusedNotAuthorised) || errors.Is(err, packets.ErrorRefusedBadUsernameOrPassword) {
		return "make sure that -username and the password (" + passwordEnv + " or -password-file) match a user of the broker"
	}
	return ""
}

// connect tries to connect to the broker until it succeeds or ctx ends. It logs
// each failed attempt. After the first connection, the client reconnects by
// itself.
func connect(ctx context.Context, logger *slog.Logger, client mqtt.Client, broker string) error {
	for {
		tok := client.Connect()
		select {
		case <-tok.Done():
		case <-ctx.Done():
			return ctx.Err()
		}
		err := tok.Error()
		if err == nil {
			return nil
		}
		attrs := []any{"broker", broker, "retry_in", connectRetry, "error", err}
		if hint := connectHint(err); hint != "" {
			attrs = append(attrs, "hint", hint)
		}
		logger.Warn("connect to broker failed, trying again", attrs...)
		select {
		case <-time.After(connectRetry):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// subackError returns an error when the broker did not grant the subscription
// to topic. result is the per-topic result of a SUBACK.
func subackError(topic string, result map[string]byte) error {
	code, ok := result[topic]
	if !ok {
		return fmt.Errorf("broker sent no SUBACK result for %s", topic)
	}
	if code == subackFailure {
		return fmt.Errorf("broker rejected the subscription to %s (SUBACK 0x%02x), make sure that the broker ACL lets this client read the topic", topic, code)
	}
	return nil
}

// stopCause returns nil after a signal, and the failure cause otherwise.
func stopCause(sigCtx, ctx context.Context) error {
	if sigCtx.Err() != nil {
		return nil
	}
	return context.Cause(ctx)
}

// errNotConnected means that the client has no open connection to the broker.
var errNotConnected = errors.New("no open connection to the broker")

// mqttPublisher is the part of mqtt.Client that publisher uses.
type mqttPublisher interface {
	IsConnectionOpen() bool
	Publish(topic string, qos byte, retained bool, payload any) mqtt.Token
}

// publisher returns a send function for a controller. It publishes with QoS 0. A
// command that the broker does not get is not queued. This prevents an old
// command from arriving after a newer one. After a failed send, the next check
// sends the state again.
func publisher(client mqttPublisher, topic string, autoOff time.Duration) func(thermostat.State) error {
	return func(s thermostat.State) error {
		// While paho reconnects, it drops a QoS 0 message and reports no
		// error. Return an error instead, so that the next check sends again.
		if !client.IsConnectionOpen() {
			return fmt.Errorf("publish %s to %s: %w", s, topic, errNotConnected)
		}
		tok := client.Publish(topic, 0, false, plugCommand(s, autoOff))
		if !tok.WaitTimeout(mqttTimeout) {
			return fmt.Errorf("publish %s to %s: no answer in %s", s, topic, mqttTimeout)
		}
		if err := tok.Error(); err != nil {
			return fmt.Errorf("publish %s to %s: %w", s, topic, err)
		}
		return nil
	}
}
