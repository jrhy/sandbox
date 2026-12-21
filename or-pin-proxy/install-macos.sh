#!/bin/bash
# Install or-pin-proxy as a per-user launchd agent (macOS).
# Usage: ./install-macos.sh   (override node with NODE=/path/to/node ./install-macos.sh)
set -euo pipefail
DIR="$(cd "$(dirname "$0")" && pwd)"
NODE="${NODE:-$(command -v node || echo /opt/homebrew/bin/node)}"
LABEL="com.j3ff.or-pin-proxy"
PLIST_DST="$HOME/Library/LaunchAgents/$LABEL.plist"
command -v "$NODE" >/dev/null 2>&1 || { echo "node not found at $NODE" >&2; exit 1; }
mkdir -p "$HOME/Library/LaunchAgents" "$HOME/Library/Logs"
sed -e "s|__NODE__|$NODE|g" -e "s|__DIR__|$DIR|g" -e "s|__HOME__|$HOME|g" \
	"$DIR/com.j3ff.or-pin-proxy.plist" > "$PLIST_DST"
launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null || true
launchctl bootstrap "gui/$(id -u)" "$PLIST_DST"
sleep 1
launchctl print "gui/$(id -u)/$LABEL" 2>/dev/null | sed -n '1,3p'
echo "installed; logs at $HOME/Library/Logs/or-pin-proxy.log"
