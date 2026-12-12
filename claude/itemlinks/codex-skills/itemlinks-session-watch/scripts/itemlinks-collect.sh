#!/bin/zsh
# itemlinks merged-event collector
# Tails every live itemlinks sidecar SSE stream and appends timestamped,
# session-tagged lines to one merged log. Supervises its own captures.
DATA=$HOME/sandbox/claude/itemlinks/data
OUT=$HOME/inst/itemlinks-merged-events.log
PIDDIR=$HOME/inst/itemlinks-collect-pids
mkdir -p "$PIDDIR"

st(){ python3 -c 'import time;print("%.3f"%time.time())'; }

capture(){
  local tag=$1 port=$2 token=$3
  local B="http://127.0.0.1:$port"
  curl -sN "$B/events?t=$token" | while IFS= read -r line; do
    printf '%s %s %s\n' "$(st)" "$tag" "$line" >> "$OUT"
  done
}

while true; do
  for pf in $DATA/*.port(N); do
    sess=$(basename "$pf" .port)
    tag=${sess[1,8]}
    port=$(<"$pf")
    token=$(<"$DATA/$sess.token")
    [[ -z $port || -z $token ]] && continue
    pidf="$PIDDIR/$tag.pid"
    if [[ -f $pidf ]] && kill -0 "$(<$pidf)" 2>/dev/null; then continue; fi
    curl -s -m 2 -o /dev/null "http://127.0.0.1:$port/items?t=$token" || continue
    capture "$tag" "$port" "$token" &
    echo $! > "$pidf"
  done
  sleep 20
done
