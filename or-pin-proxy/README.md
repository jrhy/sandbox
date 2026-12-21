# or-pin-proxy

A tiny loopback reverse proxy for OpenRouter that enforces provider-routing
policy on every request: per-model provider pins, ZDR enforcement, no silent
fallbacks, and a one-line audit log per request.

Point any OpenRouter client (Codex, paperclip, curl, whatever) at
`http://127.0.0.1:8090/v1` instead of `https://openrouter.ai/api/v1` and
policy is applied locally, consistently, on every machine.

## Why

OpenRouter's `provider` object (`only`, `allow_fallbacks`, `zdr`,
`data_collection`) is powerful but per-request. That means every client has
to be configured correctly, and mistakes are silent: a client that forgets
the pin happily routes your prompts through a provider that trains on data.
This proxy moves the policy out of every client and into one place:

- **Pins are enforced, not requested.** The proxy injects the pin fields
  into request bodies (only missing keys, never overwriting what the client
  set).
- **Policy fails loud.** With `only:[...]` + `allow_fallbacks:false`, a model
  the pinned provider cannot serve with your data policy returns an OpenRouter
  "no endpoints found matching your data policy" error instead of quietly
  rerouting.
- **Aliases.** Short model names like `qwen4` or `deepseek` are rewritten to
  full OpenRouter ids in the request body, so one config syncs between
  machines and clients.
- **Audit.** Logs `method url model=X alias=Y pin=Z -> status`. Never logs
  API keys or bodies.

## Config (`config.json`)

```jsonc
{
  "listen": "127.0.0.1",
  "port": 8090,
  "upstreamHost": "openrouter.ai",   // proxy target
  "upstreamPrefix": "/api",          // OpenRouter API is mounted here
  "pins": {                          // named provider-pin profiles
    "fireworks-zdr": { "only": ["fireworks"], "allow_fallbacks": false, "zdr": true, "data_collection": "deny" }
  },
  "defaultPin": "fireworks-zdr",     // used when modelPins has no match
  "modelAliases": {                  // short name -> full OpenRouter model id
    "qwen4": "qwen/qwen4-35b-a3b",
    "deepseek": "deepseek/deepseek-v4.1-flash-1214"
  },
  "modelPins": {                     // exact model id or "prefix*" glob -> pin name (or inline pin object)
    "qwen/qwen4-35b-a3b": "venice-zdr",
    "deepseek/*": "relace-zdr"
  }
}
```

Env overrides: `OR_PIN_CONFIG` (config path), `OR_PIN_HOST`, `OR_PIN_PORT`.
A non-JSON or unparseable request body passes through unmodified.

## Verified pins (tested 2026-12-21, micro-cost)

| Model | Provider | ZDR pin accepted | Notes |
|---|---|---|---|
| `qwen/qwen4-35b-a3b` | venice | yes | qwen4-max on alibaba FAILS zdr (404) |
| `deepseek/deepseek-v4.1-flash-1214` | relace | yes | also works on fireworks |
| `z-ai/glm-5.3-flash` | cohere | yes | pinned cohere (~half of on-demand fireworks); relace hosts full `glm-5.3` only |
| `typesafe/jev-1.13` | typesafe | yes | `typesafe/zdr` endpoint, strict ZDR; $0.042/Mtok in, $0 out |

## Local-route overrides (opt-in)

`~/.or-pin-proxy-override.json` (or `OR_PIN_OVERRIDE`) can redirect specific
models to another upstream — e.g. a local oMLX server — without touching pins
or aliases. OpenRouter stays the default for everything not listed.

```jsonc
{
  "routes": {
    "qwen/qwen4-35b-a3b": {             // exact model id or "prefix/*" glob,
                                        // matched after alias rewriting
      "enabled": true,                  // flip to false to disable; re-read
                                        // per request, no restart needed
      "baseUrl": "http://127.0.0.1:8000",  // origin only; request path passes through
      "model": "Jundot--Qwen4-35B-A3B-oQ4h-ngram-mtp",  // body.model rewrite (optional)
      "keyFile": ".secrets/omlx.key"    // home-relative file whose contents replace
                                        // the bearer token (optional; omit to
                                        // forward the client's Authorization as-is)
    }
  }
}
```

- A missing file means no routes; an unparseable file is warned about on
  stderr and ignored (traffic falls back to OpenRouter).
- Routed requests skip pin injection (local upstreams have no provider
  policy) and log `route=<key> local_model=<model>` instead of `pin=`.
- Only JSON request bodies (POST/PUT/PATCH) are inspected; other requests
  (e.g. `GET /v1/models`) always go to OpenRouter.

## macOS (launchd)

```sh
./install-macos.sh            # uses `command -v node`; override with NODE=/path ./install-macos.sh
```

Installs `com.j3ff.or-pin-proxy` as a user LaunchAgent. Manage:

```sh
launchctl kickstart -k gui/$(id -u)/com.j3ff.or-pin-proxy   # restart
tail -f ~/Library/Logs/or-pin-proxy.log
```

## Linux (systemd user unit)

`or-pin-proxy.service` is a reference unit (`%h` paths). On m.j3ff.ca it runs
as the `paperclipai` user from `~/.local/share/or-pin-proxy/` with config in
`~/.config/or-pin-proxy/`.

## Deploy to m.j3ff.ca

```sh
./deploy.sh    # scp + restart as paperclipai@, prints is-active
```

Server-side pin resolution happens in the journal, e.g.

```sh
journalctl --file=/var/log/journal/*/user-1002.journal -u or-pin-proxy.service | tail
```
