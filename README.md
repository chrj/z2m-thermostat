# z2m-thermostat

z2m-thermostat switches a zigbee2mqtt plug on and off from the readings of a
zigbee2mqtt temperature sensor. It controls a heater with two temperature
thresholds.

## How it works

The controller subscribes to the topic of the sensor, for example
`zigbee2mqtt/garage`. It reads the `temperature` field of each message.

- At or below the `-on` temperature, the heater switches on.
- At or above the `-off` temperature, the heater switches off.
- Between the two thresholds, the heater keeps its state. This gap
  (hysteresis) prevents fast on-off cycles of the plug relay.

The controller sends the state to `zigbee2mqtt/<plug>/set` after each reading
and after each change of state. If the state does not change, the controller
sends it again when `-interval` passed since the last send. The repeated sends
correct a lost command.

## Failsafes

A heater that stays on without control is a fire risk. The controller has
these failsafes:

- **Start:** The heater is off until the first reading arrives.
- **No readings:** If no reading arrives in the `-stale-after` period, the
  heater switches off. The controller checks this every 30 seconds. This period
  must be longer than the maximum report interval of the sensor.
- **Retained messages:** The controller ignores retained sensor messages. A
  retained message has no time of measurement, so it can be hours old.
- **Expired readings:** If a reading waited in the queue for longer than the
  `-stale-after` period, the controller ignores it. For example, a slow send
  can block the queue.
- **Bad readings:** The controller ignores temperatures less than -50 °C or
  more than 100 °C. A sensor fault can cause such values.
- **Stop:** When the controller gets SIGTERM or SIGINT, it switches the heater
  off.
- **Rejected subscription:** If the broker rejects the subscription to the
  sensor topic, the controller stops with an error. The container restart
  policy then starts it again.
- **Countdown on the plug:** With `-auto-off`, each ON command also sends
  `countdown_to_turn_off` to the plug. Each new command starts the countdown
  again. If the controller, the broker, or zigbee2mqtt stops, the plug
  switches off by itself when the countdown ends.

The countdown is the only failsafe that works when the host stops. Only some
plugs have the `countdown_to_turn_off` attribute, for example the Third
Reality 3RSP02064Z. This plug keeps the countdown value. As a result, the
countdown also starts after a manual ON, for example from the zigbee2mqtt
frontend. To use the plug for a different device, set
`countdown_to_turn_off` to 0.

## Flags

| Flag | Default | Description |
|---|---|---|
| `-sensor` | (required) | Friendly name of the temperature sensor. |
| `-plug` | (required) | Friendly name of the plug that powers the heater. |
| `-on` | (required) | Switch the heater on at or below this temperature in °C. Must be from -50 to 100. |
| `-off` | (required) | Switch the heater off at or above this temperature in °C. Must be from -50 to 100. |
| `-broker` | `tcp://mqtt:1883` | MQTT broker URL. |
| `-client-id` | `z2m-thermostat` | MQTT client ID. Each running controller needs a different ID. |
| `-base-topic` | `zigbee2mqtt` | zigbee2mqtt base topic. |
| `-stale-after` | `90m` | Switch the heater off when the last reading is older than this. Must be at least `1m`. |
| `-interval` | `5m` | Time between two sends of an unchanged state. Must be at least `30s`. |
| `-auto-off` | `0` (off) | Countdown for the plug, sent with each ON command. Must be longer than `-interval` plus 30 seconds. |

The defaults of `-stale-after` and `-interval` fit a sensor that reports at
least one time each hour. Use an `-auto-off` of three times the `-interval`.
Then two lost commands in sequence do not switch the heater off.

## Install with Docker Compose

Before you connect a heater, do these steps:

1. Stop zigbee2mqtt from caching the temperature of the sensor. Send this
   message, with the friendly name of your sensor:

   ```sh
   mosquitto_pub -t zigbee2mqtt/bridge/request/device/options \
     -m '{"id":"garage","options":{"filtered_cache":["^temperature$"]}}'
   ```

   zigbee2mqtt adds cached values to each message of a device. Without this
   setting, a humidity or battery report also carries the last temperature.
   That report then counts as a new reading, and the stale check cannot work.
2. Set `power_on_behavior` of the plug to `off`. Then the heater stays off
   after a power failure.
3. Make sure that the plug can carry the current of the heater. A 1500 W
   heater at 120 V uses 12.5 A.
4. Keep the protections of the heater on: its thermostat, its tip-over switch,
   and its overheat cutoff.

Then install the controller:

1. Put this repository next to the `docker-compose.yaml` of zigbee2mqtt.
2. Add this service to `docker-compose.yaml`:

   ```yaml
   z2m-thermostat:
     build: ./z2m-thermostat
     container_name: z2m-thermostat
     restart: unless-stopped
     # A send in progress and the OFF at shutdown can each take 20 s.
     # The default of 10 s can stop the process before the OFF.
     stop_grace_period: 45s
     depends_on:
       - mqtt
     command:
       - -broker=tcp://mqtt:1883
       - -sensor=garage
       - -plug=garage-heater
       - -on=5
       - -off=8
       - -auto-off=15m
   ```

3. Build and start the service:

   ```sh
   docker compose up -d --build z2m-thermostat
   ```

4. Read the log:

   ```sh
   docker compose logs -f z2m-thermostat
   ```

   The log shows `connected to broker`. Then it shows one `temperature reading`
   line for each message from the sensor.

## Development

```sh
make test    # go test -race ./...
make lint    # golangci-lint run ./...
make docker  # build the container image
```
