#!/usr/bin/env bash
# uninstall.sh: remove faderd for the current user. Your config is kept unless
# you pass --purge.
set -euo pipefail
systemctl --user disable --now faderd.service 2>/dev/null || true
rm -f "$HOME/.config/systemd/user/faderd.service" \
      "$HOME/.local/bin/faderd" \
      "$HOME/.local/share/applications/faderd.desktop" \
      "$HOME/.local/share/icons/hicolor/scalable/apps/faderd.svg"
systemctl --user daemon-reload
CFG_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/faderd"
if [[ ${1:-} == --purge ]]; then
  rm -rf "$CFG_DIR"
  echo "faderd removed, config deleted."
else
  echo "faderd removed. Config kept in $CFG_DIR (bash uninstall.sh --purge to delete it)."
fi
if [[ -f "$HOME/.config/systemd/user/deej.service" ]]; then
  echo "To turn deej back on: systemctl --user enable --now deej"
fi
