#!/bin/bash
# Deploy or-pin-proxy to the m.j3ff.ca server (paperclipai user service).
# Usage: ./deploy.sh [user@host]   (default root@m.j3ff.ca)
set -euo pipefail
DIR="$(cd "$(dirname "$0")" && pwd)"
HOST="${1:-root@m.j3ff.ca}"
scp -o BatchMode=yes "$DIR/proxy.mjs" "$DIR/config.json" "$HOST:/tmp/"
ssh -o BatchMode=yes "$HOST" 'set -e
	install -o paperclipai -g paperclipai -m 644 /tmp/proxy.mjs /home/paperclipai/.local/share/or-pin-proxy/proxy.mjs
	install -o paperclipai -g paperclipai -m 600 /tmp/config.json /home/paperclipai/.config/or-pin-proxy/config.json
	rm -f /tmp/proxy.mjs /tmp/config.json
	systemctl --user -M paperclipai@ restart or-pin-proxy.service
	sleep 2
	systemctl --user -M paperclipai@ is-active or-pin-proxy.service'
echo "deployed to $HOST"
