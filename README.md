# z2m-thermostat

[![CI](https://github.com/chrj/z2m-thermostat/actions/workflows/go.yml/badge.svg)](https://github.com/chrj/z2m-thermostat/actions/workflows/go.yml)
[![Release](https://img.shields.io/github/v/release/chrj/z2m-thermostat)](https://github.com/chrj/z2m-thermostat/releases/latest)
[![Image](https://img.shields.io/badge/ghcr.io-chrj%2Fz2m--thermostat-blue?logo=docker&logoColor=white)](https://github.com/chrj/z2m-thermostat/pkgs/container/z2m-thermostat)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

z2m-thermostat switches a zigbee2mqtt plug on and off from a value of a
zigbee2mqtt sensor. It uses two thresholds (hysteresis). The value can be any
number in the messages of the sensor, for example `temperature` or `humidity`.

Some uses:

- A heater that switches on at 5 °C and off at 8 °C.
- A dehumidifier that switches on at 60 % humidity and off at 50 %.
- A fan that switches on at 28 °C and off at 25 °C.

The controller runs as a container next to zigbee2mqtt. The image
`ghcr.io/chrj/z2m-thermostat` is for `linux/amd64`, `linux/arm64`, and
`linux/arm/v7`, so it also runs on a Raspberry Pi.

## Install

### Before you connect a device

Do these steps first:

1. Stop zigbee2mqtt from caching the value of the sensor. Send this message,
   with the friendly name of your sensor and the name of your property:

   ```sh
   mosquitto_pub -t zigbee2mqtt/bridge/request/device/options \
     -m '{"id":"garage","options":{"filtered_cache":["^temperature$"]}}'
   ```

   zigbee2mqtt adds cached values to each message of a device. Without this
   setting, a report of a different property also carries the last value of
   `-property`. That report then counts as a new reading, and the stale check
   cannot work.
2. Set `power_on_behavior` of the plug to `off`. Then the device stays off
   after a power failure.
3. Make sure that the plug can carry the current of the device. For example, a
   1500 W heater at 120 V uses 12.5 A.
4. Keep the safety features of the device on. For example, keep the
   thermostat, the tip-over switch, and the overheat cutoff of a heater on.

### Run with Docker Compose

1. Add this service to the `docker-compose.yaml` of zigbee2mqtt:

   ```yaml
   z2m-thermostat:
     image: ghcr.io/chrj/z2m-thermostat:0.1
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

   `mqtt` is the name of the broker service in the same compose file. If the
   broker is on a different host, use its address, for example
   `-broker=tcp://192.168.1.10:1883`. Then also remove `depends_on`, because
   Docker Compose rejects a dependency on a service that the file does not
   have.

2. Start the service:

   ```sh
   docker compose up -d z2m-thermostat
   ```

3. Read the log:

   ```sh
   docker compose logs -f z2m-thermostat
   ```

   The log shows the version, `connected to broker`, and the switching rule,
   for example `rule="on at or below 5, off at or above 8"`. Then it shows one
   `reading` line for each sensor message that has the property.

### Run with docker run

```sh
docker run -d --name z2m-thermostat --restart unless-stopped --stop-timeout 45 \
  ghcr.io/chrj/z2m-thermostat:0.1 \
  -broker=tcp://192.168.1.10:1883 \
  -sensor=garage -plug=garage-heater -on=5 -off=8 -auto-off=15m
```

In a container, `localhost` is the container itself. Use the address of the
host that runs the broker.

### Image tags

| Tag | Image |
|---|---|
| `0.1.0` | One release. This tag does not change. |
| `0.1` | The newest `0.1.x` release. It gets bug fixes, but no new features. |
| `latest` | The newest release. |

From version 1.0, a major tag such as `1` holds the newest `1.x` release.
The changes of each release are in [CHANGELOG.md](CHANGELOG.md).

Releases after 0.1.0 have a signed build provenance attestation. It shows the
repository, the workflow, and the commit that built the image. To make sure
that an image comes from this repository, use the GitHub CLI:

```sh
gh attestation verify oci://ghcr.io/chrj/z2m-thermostat:latest --owner chrj
```

Releases after 0.1.1 also have a signed SBOM attestation in SPDX format. The
SBOM lists the Go modules of the binary and the packages of the base image. To
make sure of the SBOM and to show it:

```sh
gh attestation verify oci://ghcr.io/chrj/z2m-thermostat:latest --owner chrj \
  --predicate-type https://spdx.dev/Document/v2.3 \
  --format json --jq '.[0].verificationResult.statement.predicate'
```

### Build from source

To build the image yourself, clone this repository next to your
`docker-compose.yaml`:

```sh
git clone https://github.com/chrj/z2m-thermostat.git
```

Then use `build: ./z2m-thermostat` instead of `image:` in the service, and
start it with `docker compose up -d --build z2m-thermostat`.

## How it works

The controller subscribes to the topic of the sensor, for example
`zigbee2mqtt/garage`. It reads the `-property` field of each message.

The controller compares numbers and has no units. Give `-on`, `-off`, `-min`,
and `-max` in the unit of the values that the sensor sends. zigbee2mqtt sends
`temperature` in °C, and the device page in the zigbee2mqtt frontend shows the
unit of each value. For example, to switch a heater on at 41 °F and off at
46.4 °F, use `-on=5 -off=8`. To change °F to °C, subtract 32, then multiply by
5/9.

The order of `-on` and `-off` sets the direction:

| Thresholds | The plug switches on | The plug switches off | Example devices |
|---|---|---|---|
| `-on` less than `-off` | at or below `-on` | at or above `-off` | heater, humidifier |
| `-on` more than `-off` | at or above `-on` | at or below `-off` | fan, dehumidifier |

Between the two thresholds, the plug keeps its state. This gap prevents fast
on-off cycles of the plug relay.

The controller sends the state to `zigbee2mqtt/<plug>/set` after each reading
and after each change of state. If the state does not change, the controller
sends it again when `-interval` passed since the last send. The repeated sends
correct a lost command.

One controller switches one plug. For more plugs, run more controllers, each
with a different `-client-id`.

## Failsafes

A device that runs without control can cause damage. For example, a heater can
cause a fire. When something fails, the controller switches the plug off:

- **Start:** The plug is off until the first reading arrives.
- **No readings:** If no reading arrives in the `-stale-after` period, the
  plug switches off. The controller checks this every 30 seconds. This period
  must be longer than the maximum report interval of the sensor.
- **Retained messages:** The controller ignores retained sensor messages. A
  retained message has no time of measurement, so it can be hours old.
- **Expired readings:** If a reading waited in the queue for longer than the
  `-stale-after` period, the controller ignores it. For example, a slow send
  can block the queue.
- **Bad readings:** The controller ignores values outside of the range from
  `-min` to `-max`. A sensor fault can cause such values.
- **Stop:** When the controller gets SIGTERM or SIGINT, it switches the plug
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

WARNING: Do not use z2m-thermostat for a device that must continue to run when
a failure occurs, for example a freezer or a sump pump. Every failsafe switches
the plug off.

## Flags

| Flag | Default | Description |
|---|---|---|
| `-sensor` | (required) | Friendly name of the sensor. |
| `-plug` | (required) | Friendly name of the plug. |
| `-on` | (required) | Switch the plug on when the value gets to this. Must be from `-min` to `-max`. |
| `-off` | (required) | Switch the plug off when the value gets to this. Must be from `-min` to `-max`, and different from `-on`. |
| `-property` | `temperature` | Numeric property of the sensor to read, for example `humidity`. |
| `-min` | `-50` | Lowest plausible value. The controller ignores a lower value. |
| `-max` | `100` | Highest plausible value. The controller ignores a higher value. |
| `-broker` | `tcp://mqtt:1883` | MQTT broker URL. |
| `-client-id` | `z2m-thermostat` | MQTT client ID. Each running controller needs a different ID. |
| `-base-topic` | `zigbee2mqtt` | zigbee2mqtt base topic. |
| `-stale-after` | `90m` | Switch the plug off when the last reading is older than this. Must be at least `1m`. |
| `-interval` | `5m` | Time between two sends of an unchanged state. Must be at least `30s`. |
| `-auto-off` | `0` (off) | Countdown for the plug, sent with each ON command. Must be longer than `-interval` plus 30 seconds. |
| `-username` | (none) | MQTT username, if the broker requires a login. |
| `-password-file` | (none) | File that holds the MQTT password. See [Broker login](#broker-login). |

The defaults of `-stale-after` and `-interval` fit a sensor that reports at
least one time each hour. Use an `-auto-off` of three times the `-interval`.
Then two lost commands in sequence do not switch the plug off.

The defaults of `-min` and `-max` fit temperatures in °C and humidity in
percent. For a different property, set a range that the sensor can really
measure.

## Broker login

If the broker requires a login, set `-username`. Then give the password in one
of two ways:

- **In a file**, with `-password-file`. A Docker Compose secret is such a file:

  ```yaml
  services:
    z2m-thermostat:
      # The image and the other settings of the service
      command:
        - -username=thermostat
        - -password-file=/run/secrets/mqtt_password
        # The other flags
      secrets:
        - mqtt_password

  secrets:
    mqtt_password:
      file: ./mqtt_password.txt
  ```

  The container runs as user 65532, so this user must be able to read the
  file.
- **In the environment variable `MQTT_PASSWORD`:**

  ```yaml
      environment:
        MQTT_PASSWORD: ${MQTT_PASSWORD}
  ```

  Docker Compose reads `${MQTT_PASSWORD}` from the `.env` file next to
  `docker-compose.yaml`.

There is no flag for the password, because other users of the host can read
the command line of a process. `docker inspect` shows the environment
variables of a container, so the file is the safer choice.

The broker user needs permission to read the sensor topic and to write the set
topic of the plug. For example, in a Mosquitto ACL file:

```text
user thermostat
topic read zigbee2mqtt/garage
topic write zigbee2mqtt/garage-heater/set
```

For TLS, use an `ssl://` URL, for example
`-broker=ssl://broker.example.com:8883`. The controller checks the certificate
of the broker against the CA certificates in the image. A self-signed
certificate does not work yet.

## Examples

A heater that switches on at 5 °C and off at 8 °C:

```yaml
command:
  - -sensor=garage
  - -plug=garage-heater
  - -on=5
  - -off=8
  - -auto-off=15m
```

A dehumidifier that switches on at 60 % humidity and off at 50 %:

```yaml
command:
  - -sensor=basement
  - -plug=dehumidifier-plug
  - -property=humidity
  - -min=0
  - -max=100
  - -on=60
  - -off=50
  - -client-id=z2m-thermostat-basement
```

A fan that switches on at 28 °C and off at 25 °C:

```yaml
command:
  - -sensor=office
  - -plug=office-fan
  - -on=28
  - -off=25
  - -client-id=z2m-thermostat-office
```

## Development

```sh
make test    # go test -race ./...
make lint    # golangci-lint run ./...
make docker  # build the container image
```

Commit messages and pull request titles use
[Conventional Commits](https://www.conventionalcommits.org/), for example
`feat: ...` or `fix: ...`.
[release-please](https://github.com/googleapis/release-please) uses them to
keep a release pull request and [CHANGELOG.md](CHANGELOG.md) up to date. When
the release pull request is merged, release-please tags the release. The tag
starts the Release workflow, which publishes the image for all platforms.

## License

MIT. See [LICENSE](LICENSE).
