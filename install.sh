#!/usr/bin/env bash
# install.sh: build faderd and install it for the current user (no sudo).
#
#   - builds a static binary (CGO_ENABLED=0), so system updates can't break it
#   - installs ~/.local/bin/faderd, a launcher, an icon and a systemd user service
#   - on first install, imports ~/deej/config.yaml if it exists
#   - stops and disables deej.service (both can't own the serial port);
#     deej itself is left installed, see the last lines of output to switch back
#
# Re-run it to update. Usage: bash install.sh
set -euo pipefail
cd "$(dirname "$(realpath "$0")")"

say()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
ok()   { printf '\033[1;32m ok\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m !!\033[0m %s\n' "$*"; }
die()  { printf '\033[1;31m xx\033[0m %s\n' "$*" >&2; exit 1; }

BIN="$HOME/.local/bin/faderd"
UNIT_DIR="$HOME/.config/systemd/user"
UNIT="$UNIT_DIR/faderd.service"
CFG="${XDG_CONFIG_HOME:-$HOME/.config}/faderd/config.yaml"
VERSION="$(cat VERSION 2>/dev/null || echo dev)"

command -v go >/dev/null || die "go not found (sudo pacman -S go)"

say "Building faderd $VERSION"
[[ -f go.sum ]] || go mod tidy   # only needed when building from a tree without go.sum
mkdir -p build
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o build/faderd .
if command -v readelf >/dev/null && readelf -d build/faderd 2>/dev/null | grep -q '(NEEDED)'; then
  die "build links shared libraries; refusing to install"
fi
ok "static binary: build/faderd"

say "Installing"
systemctl --user stop faderd.service 2>/dev/null || true
install -Dm755 build/faderd "$BIN"
install -Dm644 assets/faderd.svg "$HOME/.local/share/icons/hicolor/scalable/apps/faderd.svg"
mkdir -p "$HOME/.local/share/applications"
sed "s|@BIN@|$BIN|" packaging/faderd.desktop > "$HOME/.local/share/applications/faderd.desktop"
ok "$BIN, launcher \"faderd\" in your app menu"

if [[ ! -f "$CFG" ]]; then
  if [[ -f "$HOME/deej/config.yaml" ]]; then
    say "Importing your deej config"
    "$BIN" import-deej "$HOME/deej/config.yaml"
  else
    ok "no config yet; defaults are written on first start"
  fi
else
  ok "keeping existing config $CFG"
fi

# deej and faderd can't share the serial port
if systemctl --user is-enabled --quiet deej.service 2>/dev/null || systemctl --user is-active --quiet deej.service 2>/dev/null; then
  systemctl --user disable --now deej.service >/dev/null 2>&1 || true
  ok "stopped and disabled deej.service"
  DEEJ_WAS_ON=1
fi
pkill -x deej 2>/dev/null && ok "stopped a running deej" || true
if [[ -f "$HOME/.config/autostart/deej.desktop" ]]; then
  mv "$HOME/.config/autostart/deej.desktop" "$HOME/.config/autostart/deej.desktop.disabled"
  ok "disabled deej's autostart entry (renamed to deej.desktop.disabled)"
fi

if systemctl --user is-active --quiet graphical-session.target; then
  TARGET=graphical-session.target
else
  TARGET=default.target
  warn "graphical-session.target isn't active; the service will start with default.target"
fi
mkdir -p "$UNIT_DIR"
sed "s|@TARGET@|$TARGET|g" packaging/faderd.service > "$UNIT"
if [[ $TARGET != graphical-session.target ]]; then
  sed -i '/^PartOf=/d' "$UNIT"
fi
systemctl --user daemon-reload
systemctl --user disable faderd.service >/dev/null 2>&1 || true
systemctl --user enable faderd.service >/dev/null 2>&1
systemctl --user restart faderd.service
ok "faderd.service enabled ($TARGET)"

say "Checking"
# the serial device's group: uucp on Arch-based distros, dialout on Debian/Ubuntu/Fedora
SERIAL_GROUP=""
for dev in /dev/deej /dev/ttyUSB0 /dev/ttyACM0; do
  [[ -e $dev ]] && SERIAL_GROUP="$(stat -Lc %G "$dev")" && break
done
if [[ -z $SERIAL_GROUP ]]; then
  getent group uucp >/dev/null && SERIAL_GROUP=uucp || SERIAL_GROUP=dialout
fi
id -nG | tr ' ' '\n' | grep -qx "$SERIAL_GROUP" || warn "you're not in the $SERIAL_GROUP group, so faderd can't open the serial port (sudo usermod -aG $SERIAL_GROUP \$USER, then log out and back in)"
PORT="$(sed -n 's/^  port: \([0-9][0-9]*\)$/\1/p' "$CFG" 2>/dev/null | tail -n1)"
URL="http://127.0.0.1:${PORT:-47811}/"
for _ in $(seq 30); do curl -fsS "${URL}api/ping" >/dev/null 2>&1 && break; sleep 0.2; done
if curl -fsS "${URL}api/ping" >/dev/null 2>&1; then
  ok "running; settings at $URL (or the tray icon, or \"faderd\" in the app menu)"
else
  warn "faderd didn't answer yet. Log: journalctl --user -u faderd -n 30"
fi
if [[ ! -e /dev/deej ]]; then
  warn "no /dev/deej: open the settings and pick your board from the \"Mixer not connected\" notice (or add the udev rule from the README)"
fi
case ":$PATH:" in *":$HOME/.local/bin:"*) ;; *) warn "~/.local/bin isn't on your PATH; use the app menu launcher or $BIN" ;; esac

echo
echo "Logs:          journalctl --user -u faderd -f"
echo "Uninstall:     bash uninstall.sh"
if [[ -n ${DEEJ_WAS_ON:-} ]]; then
  echo "Back to deej:  systemctl --user disable --now faderd && systemctl --user enable --now deej"
fi
