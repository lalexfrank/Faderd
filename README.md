<p align="center"><img src="assets/faderd.svg" width="96" alt="faderd icon"></p>

<h1 align="center">faderd</h1>

<p align="center"><b>Hardware volume sliders for Linux.</b><br>
Drive per-app volume on PipeWire from a <a href="https://github.com/omriharel/deej">deej</a>-style Arduino slider box, and assign apps to sliders from a settings page instead of a list of process names.</p>

![The faderd settings page](docs/screenshots/settings.png)

> **Status:** early (0.1.0). Built for KDE Plasma 6 on Wayland. Everything except the focused-window slider works on any desktop with PipeWire or PulseAudio.

## Why

deej's hardware design is great, but its client hasn't been updated since 2021, and on Linux it shows:

- **Process lists.** You list every game by process name, and Proton games often turn up as `wine64-preloader`.
- **No active-window slider.** deej only supports one on Windows.
- **Fragile tray.** Its tray icon links GTK and WebKit, which break on rolling-release updates.

faderd keeps the hardware, the Arduino sketch and the serial format, and replaces the client.

## Features

- **Pick apps, not process names.** The picker lists your installed apps with their icons, including Flatpaks and Steam game shortcuts.
- **Focused-window slider.** Controls whatever app you're in. Switching windows never changes a volume by itself.
- **Steam games slider.** Covers every game Steam launches, Proton included, matched by Steam AppID rather than process name.
- **Everything-else slider.** Catches any stream no other slider claims.
- **Live settings page.** Shows each slider's position, what it's assigned and what it's controlling right now, plus a panel listing every audio stream and which slider owns it.
- **Recovers on its own.** Reconnects when the board stalls or is unplugged, when PipeWire restarts, and when KWin restarts. A new audio stream gets its slider's position immediately.
- **One static binary.** Pure Go, no C libraries: no GTK, WebKit or appindicator to break on updates.
- **Drop-in for deej.** Same board and sketch, and it imports your deej `config.yaml`.

## Requirements

| | |
|---|---|
| **Hardware** | An Arduino with slide potentiometers that prints their values (0–1023) as `v0\|v1\|…\|vN` lines over serial. A box built for deej works as-is; to build one, see [Build the mixer](#0-build-the-mixer). |
| **Audio** | PipeWire with `pipewire-pulse` (installed by default on most distros), or PulseAudio |
| **Desktop** | Any. The focused-window slider needs KDE Plasma (KWin). The tray icon needs a StatusNotifierItem host: Plasma, or GNOME with the AppIndicator extension. |
| **Build** | Go 1.22 or newer, git |
| **Serial access** | Your user in the group that owns the serial device: `uucp` on Arch-based distros, `dialout` on Debian, Ubuntu and Fedora |
| **Optional** | Brave, Chrome or Chromium, so the settings open as their own app window (otherwise your default browser opens them) |

## Installation

Already have a deej box? Skip to [step 1](#1-install-go-and-get-serial-access).

### 0. Build the mixer

**Parts:**
- An Arduino Nano, Uno or Pro Micro; cheap Nano clones are fine
- One linear 10k slide potentiometer per slider, usually sold as "B10K"; 5 is typical
- Hookup wire and a USB cable
- An enclosure: deej's [community builds](https://github.com/omriharel/deej/blob/master/community.md) have printable designs and ideas

**Wiring.** For each slider, connect one outer pin to **5V**, the other outer pin to **GND**, and the middle (wiper) pin to an analog input, **A0** through **A4**. If a slider reads backwards, swap its two outer pins, or flip every slider with **Invert sliders** in the settings.

**Flash the sketch.** The sketch is [`arduino/faderd-sliders`](arduino/faderd-sliders/faderd-sliders.ino) in this repo. To use a different number of sliders, edit `SLIDER_PINS` at the top; faderd picks up the count automatically.

With the Arduino IDE: open the sketch, choose your board and port under **Tools**, and click **Upload**. Many Nano clones need **Processor → ATmega328P (Old Bootloader)**.

With `arduino-cli`:

```sh
arduino-cli core update-index && arduino-cli core install arduino:avr
arduino-cli compile --fqbn arduino:avr:nano arduino/faderd-sliders
arduino-cli upload -p /dev/ttyUSB0 --fqbn arduino:avr:nano arduino/faderd-sliders
# Nano clones with the old bootloader: --fqbn arduino:avr:nano:cpu=atmega328old
```

**Check it.** Move the sliders while watching the output:

```sh
stty -F /dev/ttyUSB0 9600 raw && cat /dev/ttyUSB0     # or /dev/ttyACM0
```

Each line should look like `1023|512|0|77|900`. Press Ctrl+C when done.

### 1. Install Go and get serial access

```sh
# Arch, CachyOS, Manjaro
sudo pacman -S go git
sudo usermod -aG uucp $USER

# Debian, Ubuntu
sudo apt install golang-go git
sudo usermod -aG dialout $USER

# Fedora
sudo dnf install golang git
sudo usermod -aG dialout $USER
```

Log out and back in so the group change takes effect.

### 2. Give the board a stable name (optional)

A USB serial device can show up as `/dev/ttyUSB0` one boot and `/dev/ttyACM0` the next. You don't need to do anything about that: if faderd can't find its default port, `/dev/deej`, the settings page lists the boards it detects under their `/dev/serial/by-id/…` names, which udev creates and keeps stable. Click yours and you're done.

A udev rule is only worth it if you want the short `/dev/deej` name, or if two identical boards are plugged in and need telling apart.

Plug the board in and find its USB IDs:

```sh
udevadm info -a -n /dev/ttyUSB0 | grep -m2 -E 'idVendor|idProduct'   # or /dev/ttyACM0
```

Create `/etc/udev/rules.d/99-deej.rules` with those IDs:

```
SUBSYSTEM=="tty", ATTRS{idVendor}=="1a86", ATTRS{idProduct}=="7523", SYMLINK+="deej"
```

`1a86:7523` is the CH340 chip on most Nano clones; a genuine Uno R3 is `2341:0043`. If another device uses the same chip, add `ATTRS{serial}=="…"` to tell them apart. Reload the rules:

```sh
sudo udevadm control --reload && sudo udevadm trigger
```

### 3. Build and install

```sh
git clone https://github.com/lalexfrank/faderd.git
cd faderd
bash install.sh
```

No sudo needed. The script:

- builds a static binary and installs it to `~/.local/bin/faderd`
- adds a **faderd** launcher and icon to your app menu
- installs and starts a systemd user service, `faderd.service`, tied to your graphical session
- imports `~/deej/config.yaml` the first time, if you have one
- disables `deej.service` and deej's autostart entry if they exist, since both programs can't hold the serial port

Open the settings from the tray icon, the **faderd** launcher, or `faderd open`. They're served at `http://127.0.0.1:47811/`. On a first install without `/dev/deej`, a **Mixer not connected** notice lists the boards it found; click yours.

![Picking the board on first run](docs/screenshots/first-run.png)

### Update

```sh
git pull && bash install.sh
```

Your config is kept.

### Uninstall

```sh
bash uninstall.sh            # keeps ~/.config/faderd
bash uninstall.sh --purge    # deletes it too
```

## Using it

Each card on the settings page is one hardware slider. Name it, then use **+ Add apps or targets** to pick what it controls:

![The app picker](docs/screenshots/picker.png)

### Targets

| In the picker | In the config | Controls |
|---|---|---|
| Master output | `master` | The default output device |
| Microphone | `mic` | The default input device |
| Focused window | `focused` | The app you're in right now (KDE Plasma) |
| Steam games | `games` | Audio from anything Steam launched |
| Everything else | `rest` | Streams no other slider claims |
| An installed app | `app:<desktop-id>` | That app, e.g. `app:com.spotify.Client` |
| By process name | `proc:<name>` | A process or binary name, deej style (`.exe` optional) |

A slider can have several targets.

### How sliders share streams

- **Explicit targets win.** An app or process target claims its streams first.
- **Then games, then everything else.** Steam game audio not claimed explicitly goes to **Steam games**; anything still unclaimed goes to **Everything else**.
- **The focused slider joins in.** Moving it changes the focused app's volume. If that app is also on another slider, whichever slider moved last wins, the same rule as deej's `deej.current`.
- **New streams update right away.** When an app starts playing, it gets its slider's current position.
- **Reassigning applies immediately.** When you change a slider's targets, its current position is applied to them.

### The audio streams panel

**Audio streams** lists everything playing: process, PID, Steam AppID, desktop app unit, and which slider controls it. Use it to check why something is or isn't matched, or to find a name for a process target.

## Configuration

Settings live in `~/.config/faderd/config.yaml`. The settings page writes it, and hand edits are picked up within a couple of seconds without a restart.

```yaml
serial:
  port: /dev/deej
  baud: 9600
  adc_max: 1023
invert: false
noise_reduction: default
ui:
  port: 47811
  browser: ""
sliders:
  - name: Master
    targets: [master]
  - name: Focused app
    targets: [focused]
  - name: Games
    targets: [games]
  - name: Chat & music
    targets: ["app:discord", "app:com.spotify.Client"]
  - name: Everything else
    targets: [rest]
```

| Key | Default | Meaning |
|---|---|---|
| `serial.port` | `/dev/deej` | Serial device of the board |
| `serial.baud` | `9600` | Must match the sketch: 9600, 19200, 38400, 57600, 115200 or 230400 |
| `serial.adc_max` | `1023` | The highest value the board sends |
| `invert` | `false` | Flip the direction of every slider |
| `noise_reduction` | `default` | `low`, `default` or `high`; raise it if your pots jitter |
| `ui.port` | `47811` | Localhost port for the settings page; takes effect after a restart |
| `ui.browser` | auto | Command to open the settings, e.g. `firefox` or `brave --app={url}`; `{url}` is replaced with the address |
| `sliders[].name` | | Label shown in the UI |
| `sliders[].targets` | | See [Targets](#targets) |

## Coming from deej

`install.sh` imports `~/deej/config.yaml` on first install. You can also run `faderd import-deej path/to/config.yaml` at any time; an existing config is backed up first.

| deej | faderd |
|---|---|
| `master`, `mic` | same |
| `deej.current` | `focused` |
| `deej.unmapped` | `rest` |
| `spotify.exe`, `discord` | `proc:spotify`, `proc:discord` |
| `system` | dropped (Windows only) |

`com_port`, `baud_rate`, `invert_sliders` and `noise_reduction` carry over. After importing, open the settings and replace process names with installed apps where you like. A slider that listed a dozen games can become **Steam games**.

To go back to deej:

```sh
systemctl --user disable --now faderd && systemctl --user enable --now deej
```

## How it works

- **Serial.** faderd opens the port in raw mode in pure Go, with exclusive access so a leftover deej can't steal half the lines. If no complete line arrives for 3 seconds, it reconnects. If the device disappears, it keeps retrying instead of exiting.
- **Audio.** It talks to `pipewire-pulse` over the PulseAudio protocol and is notified when streams appear and disappear. After the audio server restarts, it reconnects and pushes every slider's position again.
- **Matching streams to apps.** Each stream's owning process is looked up in `/proc`:
  - its process and binary names
  - the systemd unit Plasma launched it in, which is named after the app's `.desktop` file; this is how it matches a Flatpak or a browser's helper processes
  - its Steam AppID, from the `SteamAppId` environment variable or Steam's `reaper SteamLaunch AppId=…` parent process
- **Focused window.** On start, faderd loads a small script into KWin through KWin's D-Bus scripting interface. The script reports the active window's PID, class and desktop file back over D-Bus. Proton windows are matched by their `steam_app_<AppID>` class. If KWin restarts, the script is loaded again.
- **Settings page.** Plain HTML and JavaScript embedded in the binary, served only on 127.0.0.1:
  - requests whose `Host` header isn't the loopback address are refused, which blocks DNS rebinding
  - any change must carry a custom header that other websites' pages can't send
  - a strict content security policy applies
- **Service.** A systemd user unit ordered after `pipewire-pulse` and your graphical session. **Quit** in the tray menu stops faderd until you open it again; a crash restarts it.

## Troubleshooting

Logs: `journalctl --user -u faderd -f`

| Symptom | Fix |
|---|---|
| "no permission to open /dev/deej" | Add your user to `uucp` (Arch) or `dialout` (Debian, Ubuntu, Fedora), then log out and back in |
| "/dev/deej is busy" | Another program has the port. Stop it, e.g. `systemctl --user disable --now deej`, or close the Arduino IDE serial monitor |
| "/dev/deej not found" | You haven't set up the optional udev rule. Pick your board in the **Mixer not connected** notice, or under **Hardware & settings** |
| "opened, waiting for data" | The port is open but nothing valid is arriving: wrong device, a baud rate that doesn't match the sketch, or a board that isn't flashed |
| The board shows up, then vanishes (Ubuntu) | `brltty` claims CH340 USB-serial chips; `sudo apt remove brltty` if you don't use a braille display |
| Focus shows "unavailable" | You're not on KDE Plasma, or KWin refused the script; the log says which. Every other target still works |
| An app isn't matched | Open **Audio streams**, find its process name, and add it as a process target |
| No tray icon | Your desktop needs a StatusNotifierItem host. On GNOME, install the AppIndicator extension |
| The settings open in a browser tab | Install Brave, Chrome or Chromium, or set `ui.browser` |

## Development

```sh
go test ./...                                   # unit tests
CGO_ENABLED=0 go build -o build/faderd .        # static binary
./build/faderd --no-tray                        # run in the foreground
```

```
main.go                 CLI, wiring, config reload
internal/serial         raw termios serial reader with reconnect
internal/audio          PulseAudio-protocol client (pipewire-pulse)
internal/procinfo       /proc lookups: names, parents, app unit, Steam AppID
internal/apps           .desktop scanning, icon lookup
internal/focus          KWin script plus D-Bus service for the focused window
internal/mixer          stream matching and volume logic
internal/web            settings page and JSON API (static files embedded)
internal/tray           tray icon
packaging/              systemd unit and .desktop launcher
arduino/faderd-sliders/ Arduino sketch
```

Dependencies: [fyne.io/systray](https://github.com/fyne-io/systray) (tray over D-Bus, no C libraries), [godbus/dbus](https://github.com/godbus/dbus), [jfreymuth/pulse](https://github.com/jfreymuth/pulse) and [go-yaml](https://github.com/go-yaml/yaml). jfreymuth/pulse was marked unmaintained in November 2026; it's pinned at v0.1.3. The protocol it implements is frozen and is what `pipewire-pulse` provides.

## Credits

The hardware design and serial format come from [deej](https://github.com/omriharel/deej) by Omri Harel (MIT). faderd is an independent Linux client for the same hardware, and its sketch is a from-scratch equivalent of deej's.

## License

[MIT](LICENSE)
