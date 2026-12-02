<h1 align="center">didban</h1>

<p align="center">
  <em>دیدبان — "the lookout". A small Go daemon that watches the house through a Raspberry Pi sensor HAT and reports to Prometheus.</em>
</p>

<p align="center">
  <a href="https://github.com/1995parham-me/didban/actions/workflows/test.yaml"><img alt="test" src="https://img.shields.io/github/actions/workflow/status/1995parham-me/didban/test.yaml?branch=main&style=flat-square&label=test"></a>
  <a href="https://github.com/1995parham-me/didban/releases"><img alt="release" src="https://img.shields.io/github/v/release/1995parham-me/didban?style=flat-square"></a>
  <img alt="go" src="https://img.shields.io/github/go-mod/go-version/1995parham-me/didban?style=flat-square">
  <img alt="license" src="https://img.shields.io/github/license/1995parham-me/didban?style=flat-square">
</p>

---

didban reads the sensors on a [Waveshare Pioneer600](https://www.waveshare.com/wiki/Pioneer600) HAT over I²C and shows them on a small status page and as Prometheus metrics: room temperature, air pressure, the real-time clock, and four analog inputs. It also draws a status screen on the HAT's OLED, shows a sing-box tunnel's state on LED1, sounds the buzzer, keeps the RTC set, and can drive an HD44780 character LCD when one is connected.

On a Pi that goes on a trip, didban is also the [travel node](#travel-node): a pocket router that joins a phone's hotspot or a saved Wi-Fi, carries its own LAN through a tunnel home, and shows its state and address on the OLED.

It is one static binary with no CGO and no external assets, so a `GOARCH=arm64` build copies straight onto the Pi. A dead or missing chip is logged and skipped; the other sensors keep reporting.

## Hardware

| Address | Chip | What didban does with it |
| --- | --- | --- |
| `0x77` | BMP180 | temperature (°C) and barometric pressure (Pa), with the datasheet's fixed-point compensation |
| `0x68` | DS3231 | the RTC's own die temperature, and the time it holds |
| `0x48` | PCF8591 | 4 × 8-bit ADC channels, raw and scaled to volts |
| `0x20` | PCF8574 | the **active-low buzzer** on bit 7, LED2 on bit 4 (the uplink light on a travel node), and the joystick's four directions on bits 0–3 (all active-low) |
| BCM 20 | GPIO | the joystick's centre press, with a pull-up |
| SPI0 CE0, BCM 16 (DC), BCM 19 (RST) | SSD1306 | the 128×64 OLED: clock, temperature, the tunnel (exit, delay, throughput, flows) and, on a travel node, the uplink and the page's address |
| BCM 26 | LED1 | the tunnel light (see [LED1](#led1)) |
| 1-Wire | DS18B20 | temperature probes, through the kernel's `w1-gpio` driver (optional; the board ships one loose) |

The PCF8574 and joystick wiring comes from Waveshare's own demo code (`PCF8574/python/pcf8574.py`, `KEY/python/key.py` in the Pioneer600 code archive). Versions before the joystick support used bit 0 for the buzzer, which is the joystick's "left" line, so the buzzer stayed silent.

> [!WARNING]
> On the Pioneer600, `0x20` is the buzzer, not an LCD backpack. Writing LCD frames to it makes the buzzer chatter, so the LCD is **off by default**. If it ever beeps without stopping: `i2cset -y 1 0x20 0xff`.

The OLED pins come from the pi4j project's Pioneer600 board config (Waveshare's wiki was unreachable). The OLED is on SPI, not I²C, so `i2cdetect` never shows it, and it needs `dtparam=spi=on` (or `sudo dtparam spi=on` until the next boot). SPI is write-only: didban cannot tell whether a panel is there, so it draws either way.

Enable I²C first (`dtparam=i2c_arm=on` in `config.txt`), and check the bus with `i2cdetect -y 1`. For the DS18B20 add `dtoverlay=w1-gpio-pullup`, and for the joystick centre `gpio=20=pu`; both take effect after a reboot. Probes then appear as `/sys/bus/w1/devices/28-*`.

The BMP180 sits right above the Pi's CPU, so it reads the board's heat (around 36 °C), not the room's. When a DS18B20 probe is attached, the status page shows the probe as the temperature.

## Install

Download a binary from [Releases](https://github.com/1995parham-me/didban/releases) (`linux_arm64` for a Pi 4/5, `linux_armv7`/`armv6` for older boards), or build it:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o didban ./cmd/didban
scp didban pi:/usr/local/bin/
```

## Usage

```console
$ didban read
rtc time    : 2026-11-09 04:12:51 +0330
temperature : 24.80 °C (bmp180)
rtc temp    : 25.25 °C (ds3231)
pressure    : 880.4 hPa
adc[0] ain0  : raw=212  2.744 V
...

$ didban read --json          # the same reading as JSON
$ didban beep --count 3        # three short beeps
$ didban serve                 # poll every 15 s; status page, API and /metrics on :9465
$ didban rtc                   # the RTC's time next to the system clock
$ sudo didban rtc sync         # set the RTC from the system clock (only when NTP has set it)
$ didban lcd -s 120 dinner is ready   # show a message on the LCD for 2 min (needs an LCD; see below)
```

`didban lcd` talks to the running daemon: `serve` accepts `POST /lcd` with a JSON body `{"text": "...", "seconds": 60}` (or `"lines": [...]`, one per row), so any other service can put a message on the display. Between messages the LCD shows the latest reading.

## Status page

`serve` answers on `/` with a status page in the [Naz](https://github.com/1995parham/naz.vim) palette. It shows the current readings, the pressure trend over three hours, the RTC's drift from the system clock, 24-hour temperature and pressure charts, the joystick (each key lights while held, with its press count and the latest presses), the DS18B20 probes, the ADC channels, which chips were found, and buttons that sound the buzzer.

The joystick is polled every 50 ms. Each press is counted once however long it is held, logged, exported as a metric, and answered with a short chirp (`[joystick] beep = false` turns that off). The page is embedded in the binary and loads nothing from the internet. It refreshes itself at the poll interval.

The charts are kept in memory, one point a minute, and start empty after a restart. Prometheus keeps the long history.

### OLED

The OLED is redrawn every second. Its four rows are the clock and temperature, the tunnel's exit and probe delay, the download rate, and the upload rate with the number of open flows. When the tunnel fails open or its API does not answer, the second row is a lit bar with dark text, so it shows from across the room. Without a tunnel, it shows the pressure instead. A message sent to `POST /lcd` replaces the screen while it lasts.

On a [travel node](#travel-node) the OLED has three screens, and the joystick's right and left keys step through them:

1. **Travel**: the clock and temperature; the uplink and its signal (`wifi Phone 72%`, a lit bar when the signal is weak, or a lit `SETUP WIFI` or `searching wifi`); the page's address and the number of devices (`web 10.81.0.1 3 dev`, the setup network's address while it is up); and the tunnel's exit with its delay (a lit `TUNNEL DOWN`, `NO EXIT ANSWERS` or `PORTAL 4m12s` when it does not carry the LAN).
2. **Tunnel**: the screen above, with the rates and the flows.
3. **Network**: the uplink's own address and gateway, the devices on the LAN and on the setup network, and what both lights show now. The whole screen moves by one pixel each minute, so that no pixel stays lit for days: OLEDs burn in.

### LED1 and LED2

LED1 shows the tunnel's state at a glance:

| LED1 | Means |
| --- | --- |
| steady on | the tunnel is up and idle |
| on, with short dark flickers | the tunnel is up and data moves; the more data, the faster it flickers |
| fast blink (0.2 s on, 0.2 s off) | the tunnel's API answers, but no exit passes its probe: nothing leaves |
| double flash | the tunnel's API does not answer (sing-box or Pasadizo is down) |
| slow blink (1 s on, 1 s off) | fail-open: the selector is on `direct`, so traffic leaves without the tunnel |
| triple flash | travel node: the portal window is open, the LAN goes out without the tunnel |
| off | no tunnel configured, or didban is stopped |

On a travel node LED2 shows the uplink:

| LED2 | Means |
| --- | --- |
| steady on | joined a saved network with a good signal |
| slow blink | joined, but the signal is below `[travel] weak_signal` (40 % by default) |
| double flash | the setup network is up: join it and open its address |
| fast blink | looking for a saved network |
| off | not a travel node, or didban is stopped |

`/api/status` names both patterns (`led`, `led2`), and the travel section of the page explains them.

### Tunnel

When the same host runs a [sing-box](https://sing-box.sagernet.org/) tunnel with the Clash API on, `[tunnel] enabled = true` adds a Tunnel section at the top of the page. didban reads the API every 2 s and shows the exit the selector uses now (groups followed down to the outbound), the last probe delay of every exit it can reach, the download and upload rate, the totals since sing-box started, a 24-hour download chart, and the flows open now: host, address, exit, age, the rate of each flow over the last poll, and its bytes. The busiest flows come first. When the selector is on a `direct` outbound, the page marks it as fail-open. Give the API secret in `DIDBAN_TUNNEL__SECRET`, not in a file you commit.

The page reads a small JSON API, which other tools can use too:

| Route | |
| --- | --- |
| `GET /api/status` | host, version, uptime, the chips found, the latest reading, `rtc_drift_seconds`, and the light patterns: `led` (`up`, `busy`, `exits-down`, `api-down`, `fail-open`, `portal`, `off`) and `led2` (`joined`, `weak`, `setup`, `searching`, `off`) |
| `GET /api/history` | the last 24 h, one sample a minute: temperature, pressure, RTC temperature |
| `GET /api/joystick` | the keys held now, presses per key, and the last ten presses |
| `GET /api/tunnel` | the tunnel now: selector, exit, exits with their delays, rates, totals and the open flows (404 without `[tunnel]`) |
| `GET /api/tunnel/history` | the tunnel's download and upload rate over the last 24 h, one point a minute |
| `POST /api/beep` | `{"count": 1}` (1–5) sounds the buzzer. It needs `Content-Type: application/json`, so a page on another site cannot trigger it, and answers 409 while a beep is still sounding |
| `POST /lcd` | a message for the LCD (see above) |
| `GET /metrics` | Prometheus |
| `GET /api/travel` | travel node: the mode (`uplink`, `setup`, `searching`), the uplink's signal, the uplink and LAN devices, the devices with a lease on the LAN and the setup network, the saved networks and the portal window (404 without `[travel]`) |
| `GET /api/travel/scan` | travel node: the networks the uplink radio sees, strongest first |
| `POST /api/travel/networks` | travel node: `{"ssid": "...", "psk": "...", "priority": 10}` saves a network and joins it |
| `POST /api/travel/networks/{uuid}/connect` | travel node: join a saved network now |
| `PUT /api/travel/networks/{uuid}/priority` | travel node: `{"priority": 20}`; the highest priority in range wins |
| `DELETE /api/travel/networks/{uuid}` | travel node: forget a saved network |
| `POST /api/travel/portal` | travel node: `{"minutes": 5}` opens the portal window (1–15 min) |
| `DELETE /api/travel/portal` | travel node: close the portal window now |

Every POST, PUT and DELETE needs `Content-Type: application/json`, so a page on another site cannot send one.

didban has no login. In the house, keep the port inside the house, or put a reverse proxy with an allow-list in front of it. On a travel node, didban answers only the networks in `[travel] allow` (the LAN, the setup network and the Pi itself) and refuses everyone on the uplink.

## Metrics

| Metric | Labels | Meaning |
| --- | --- | --- |
| `didban_up` | | 1 when the last poll read at least one sensor |
| `didban_temperature_celsius` | `sensor` (`bmp180`, `ds3231`) | temperature |
| `didban_pressure_pascals` | | barometric pressure |
| `didban_rtc_temperature_celsius` | | DS3231 die temperature |
| `didban_adc_raw` | `channel`, `label` | ADC conversion, 0–255 |
| `didban_adc_volts` | `channel`, `label` | ADC value scaled to `vref` |
| `didban_ds18b20_temperature_celsius` | `id` | each DS18B20 probe |
| `didban_joystick_presses_total` | `key` | joystick presses since start (`up`, `down`, `left`, `right`, `center`) |

Scrape it like any exporter:

```yaml
scrape_configs:
  - job_name: didban
    static_configs:
      - targets: ["pi.lan:9465"]
```

A few useful queries: `didban_temperature_celsius{sensor="bmp180"}` for the room, `didban_pressure_pascals / 100` for hPa, `deriv(didban_pressure_pascals[3h])` for a falling barometer.

## Configuration

Every setting has a default that matches the Pioneer600, so no file is needed. To change something, pass `--config` (or `DIDBAN_CONFIG`) with a TOML file; [`configs/config.example.toml`](configs/config.example.toml) lists every key. Environment variables win over the file, with `__` for nesting:

```sh
DIDBAN_POLL__INTERVAL=5s DIDBAN_BUZZER__ENABLED=false didban serve
```

To use a real HD44780 LCD on a PCF8574 backpack, set `[lcd] enabled = true` and its own `address` (usually `0x27` or `0x3f`), never the buzzer's.

## Run as a service

```ini
[Unit]
Description=didban
After=network-online.target

[Service]
ExecStart=/usr/local/bin/didban serve
Restart=always
DynamicUser=yes
SupplementaryGroups=i2c gpio

[Install]
WantedBy=multi-user.target
```

The `gpio` group is for the joystick centre key (`/dev/gpiochip*`). The `i2c` group must own `/dev/i2c-*` (`SUBSYSTEM=="i2c-dev", GROUP="i2c", MODE="0660"` in a udev rule).

## Travel node

The travel node is a Pi 4 with the Pioneer600 that goes on trips. It joins a phone's hotspot or a saved Wi-Fi as its uplink, and every device on its LAN (a cable on eth0, or its own Wi-Fi, 5 GHz on channel 36, from a USB dongle; tested with a Realtek RTL88x2BU on the in-kernel `rtw88_8822bu` driver, whose access point sent no beacons on 2.4 GHz) gets the house's tunnelled path: everything goes through a [Pasadizo](https://github.com/pasadizo-net/pasadizo) client to the remote-access server at home, whose `travel` user is handed to the house's tunnel gateway, so the LAN leaves exactly as the tunnelled Wi-Fi at home does: Iranian destinations from the house's own Iranian line, everything else from the tunnel's exits. Nothing but the tunnel itself leaves over the uplink.

```text
laptop ─ eth0 ┐
phone ─ wlan1 ┴ br0 10.81.0.1 ─ sbtr0 ─ Hysteria 2, then Trojan/VLESS over WebSocket
                                        (through a CDN, then direct) ─ home ─┬─ Iranian sites: the house's line
                                                                             └─ the rest: the exits
             wlan0: the uplink (a phone's hotspot, a saved Wi-Fi), or the setup network
```

How it behaves:

- **Uplink.** NetworkManager joins the saved network with the highest priority in range. Networks are added, ranked and forgotten on the page; the page's scan shows what is in range.
- **Setup network.** When no saved network is in range for a minute, the built-in radio becomes an access point (named by `TRAVEL_SETUP_SSID`) at `10.82.0.1`, and the OLED says `SETUP WIFI` with that address. Join it from a phone, open the address, and save the hotspot. Every three minutes, when nobody is on it, the setup network steps down once to look for a saved network again.
- **Fail-closed.** The LAN is policy-routed into the tunnel's TUN only (`travel-routes`), with an `unreachable` default behind it, so nothing from the LAN leaves over the uplink in the clear when the tunnel is down. DNS goes through Pasadizo too: NetworkManager's dnsmasq asks Pasadizo's `dns-in`, a client that asks another server is answered by Pasadizo, and Pasadizo asks the house's DNS (`TRAVEL_HOME_DNS`, over TCP: UDP did not pass the SOCKS hop into the gateway) through the tunnel, so names resolve exactly as at home. Only the home server's own names are resolved by the uplink's DNS, to reach it.
- **Portal mode.** A hotel or café login page cannot load through the tunnel. The page's *Portal 5 min* button adds an ip rule that lets the LAN go straight out for up to 15 minutes; it closes by itself.
- **Access.** The page answers only the LAN, the setup network and the Pi; nobody on the uplink can open it.
- **Firewall.** `travel-firewall.nft` becomes `/etc/nftables.conf`. The uplink is somebody else's network, so a host there reaches nothing on the node but SSH from `TRAVEL_SSH_FROM` (the house's networks by default), and cannot route into the LAN or the setup network. The node does not answer ping on the uplink. The portal mode's NAT is here too: while the portal is open, the LAN leaves by the uplink with the node's address, and the counter `lan-to-uplink` counts it.
- **Self-test.** `sudo travel-selftest` first says what the uplink network does (joined or not, signal, gateway, a captive portal, forged DNS, the clock, and which tunnel protocols answer: Hysteria2 is UDP, Trojan and VLESS are TCP), each problem with a hint. Then it joins the LAN bridge as one more device (a network namespace) and checks, from a client's place, that it leaves by the tunnel's exit and not the uplink's, that DNS is not forged and comes from the house, that DNS to a foreign resolver goes through the tunnel, that the LAN has no IPv6, and that no LAN packet left by the uplink. `--fail-closed` also stops the tunnel for a few seconds and checks that the LAN then reaches nothing. Run it after an install, a reboot or a change.
- **The portal mode's DNS.** Before a login page is passed the tunnel is down, so the house's DNS cannot answer. While the portal is open, didban puts one rule in the firewall's `portal-dns` chain that sends the LAN's DNS to the uplink's resolver (or its gateway), and empties the chain when the portal closes or didban starts.
- **Logs.** DietPi keeps `/var/log` in RAM; `var-log-journal.mount` puts the journal on the SD card (at most 32 MB, `journald-travel.conf`), so `journalctl -b -1` shows what happened before a crash or a power cut.
- **Debugging on the road.** From a device on the node's LAN or Wi-Fi: the OLED's three screens and the two LEDs; didban's page at `http://10.81.0.1:9465`; `ssh parham@10.81.0.1` (the LAN may always SSH); then `sudo travel-selftest`, `journalctl -u pasadizo-travel -u didban -b`, and `nmcli device wifi list`. With no uplink at all, the setup Wi-Fi reaches the same page at `http://10.82.0.1:9465`.
- **The phone's hotspot and the app.** A saved network marked "trust" on the page (or in [didban-droid](https://github.com/1995parham-me/didban-droid)) is your phone's own hotspot. While the node is joined to it, didban puts the hotspot's gateway, which is the phone, in the firewall's `phone` set, and the phone reaches the page and the API at the node's address on the hotspot with `Authorization: Bearer <token>` (`TRAVEL_DIDBAN_TOKEN`, kept in `/etc/didban/didban.env`). Any other device on the hotspot, and every other uplink, still reaches nothing. The marks are kept in `/var/lib/didban/trusted-uplinks.json`; `travel.trusted_uplinks` in the config adds fixed ones. `PUT /api/travel/networks/{uuid}/trusted {"trusted": bool}` sets a mark, and `POST /api/travel/selftest {"fail_closed": bool}` runs `travel-selftest` and answers `{"ok", "output"}` (one run at a time; 409 while one runs).
- **Pasadizo Check.** With `--check <binary>` the installer adds [Pasadizo Check](https://github.com/pasadizo-net/check) at `http://10.81.0.1:8444`, the page and its backend on the LAN (`pasadizo-check.service`). Without a certificate it skips the TLS and HTTP/2 checks; it measures each client's own TCP stack, latency and packet size, and the page's exit, WebRTC, time-zone and language checks go through the tunnel. The public instance is <https://safe.hatchup.capital>.
- **Radio.** The regulatory domain is `TRAVEL_WIFI_COUNTRY` (Spain by default), so nothing on the air points to where the node is; with NetworkManager's access point the beacon carries no country element at all (checked from another machine's scan, 2026-12-02). For power, the uplink uses Wi-Fi power saving, Bluetooth is off, and a NetworkManager dispatcher hook asks the LAN access point for 10 dBm (`TRAVEL_LAN_WIFI_TXPOWER_MBM`); the RTL88x2BU's `rtw88` driver accepts the request but keeps 20 dBm, so it saves power only with a driver that honours it.

### Install

`deploy/travel/` holds everything the Pi needs: `install.sh`, the Pasadizo client template `pasadizo-travel.json`, the units (`pasadizo-travel`, `travel-policy`, `didban`), `travel-routes`, the NetworkManager and dnsmasq drop-ins, didban's `didban.toml`, and `travel.env.example`.

1. Start from DietPi (or Debian) on the Pi with SSH, an apt mirror that works where the Pi is, and `dtparam=spi=on` and `dtparam=i2c_arm=on` in `config.txt`.
2. Write `/etc/didban/travel.env` from `travel.env.example`: the home server's names and the `travel` user's credentials, the LAN and setup Wi-Fi names and keys, and optionally the first uplink (for example the phone's hotspot). The credentials stay out of this repository.
3. Copy `deploy/travel/`, a didban `linux/arm64` build (`just build-pi`), a Pasadizo `linux-arm64` release archive (and, for the check page, a `pasadizo-check` `linux/arm64` build) to the Pi, and run `sudo ./install.sh --pasadizo <archive> --didban ./didban [--check ./pasadizo-check]`.
4. Unplug eth0 from any network with its own DHCP server, then reboot. From then on NetworkManager owns eth0, wlan0 and the bridge, and eth0 hands out `10.81.0.0/24`.

The installer is safe to run again; it replaces every file and every NetworkManager profile it owns.

## Development

```sh
just test    # go test -race
just lint    # golangci-lint (default: all)
just build-pi
```

The layout follows `cmd/` + `internal/{cmd,infra,sensor}`: one package per chip under `internal/infra`, `internal/infra/station` composes them, `internal/infra/web` embeds the status page, and `internal/sensor` holds the plain reading types and the chart history. `internal/infra/nmcli` drives NetworkManager, `internal/travel` runs the travel node's uplink, setup network and portal window, and `deploy/travel/` sets up the Pi. The BMP180 compensation is tested against the worked example in the datasheet, and the DS3231 register encoding by a round trip.

## License

Apache-2.0
