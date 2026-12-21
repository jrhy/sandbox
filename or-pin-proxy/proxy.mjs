// or-pin-proxy: loopback reverse proxy for OpenRouter that enforces
// provider-routing policy on every request.
//
// Features:
//   - Named pin profiles ("pins") assigned per model ("modelPins": exact
//     model id or "prefix/*" glob) with a "defaultPin" fallback.
//   - Model aliases ("modelAliases"): short names rewritten to the full
//     OpenRouter model id in the request body before pin resolution.
//   - The resolved pin is injected into JSON request bodies (missing keys
//     only; existing keys are never overwritten).
//   - Local-route overrides ("routes"): opt-in per-model redirects to a
//     different upstream (e.g. a local oMLX server). A matching request has
//     body.model rewritten to the route's model and its bearer token swapped
//     for the contents of a home-relative key file. Pin policy does not apply
//     to routed requests. The override file is re-read on every request, so
//     flipping "enabled" needs no restart. OpenRouter remains the default for
//     every model without a route.
//   - Responses, including SSE streams, pass through untouched.
//   - Never logs API keys or request/response bodies.
//
// Config: OR_PIN_CONFIG env var, else config.json next to this script.
// Override file: OR_PIN_OVERRIDE env var, else ~/.or-pin-proxy-override.json.
// Env overrides: OR_PIN_HOST, OR_PIN_PORT (lets one config file be shared
// across machines).
//
// Note on pin semantics: with allow_fallbacks:false and an only:[...] pin,
// a model that the pinned provider does not serve (or has no ZDR endpoint
// for) hard-fails with an OpenRouter "no endpoints matching" error. That is
// deliberate: policy fails loud, never silent.
import http from "node:http";
import https from "node:https";
import os from "node:os";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const SCRIPT_DIR = dirname(fileURLToPath(import.meta.url));
const CONFIG_PATH = process.env.OR_PIN_CONFIG ?? join(SCRIPT_DIR, "config.json");
const cfg = JSON.parse(readFileSync(CONFIG_PATH, "utf8"));
const LISTEN_HOST = process.env.OR_PIN_HOST ?? cfg.listen ?? "127.0.0.1";
const LISTEN_PORT = Number(process.env.OR_PIN_PORT ?? cfg.port ?? 8090);
const UPSTREAM_HOST = cfg.upstreamHost ?? "openrouter.ai";
const UPSTREAM_PREFIX = cfg.upstreamPrefix ?? "/api";
const PINS = cfg.pins ?? {};
const MODEL_PINS = cfg.modelPins ?? {};
const MODEL_ALIASES = cfg.modelAliases ?? {};
const OVERRIDE_PATH = process.env.OR_PIN_OVERRIDE ?? join(os.homedir(), ".or-pin-proxy-override.json");

function resolvePinRef(ref) {
  if (ref && typeof ref === "object") return ref;
  if (typeof ref === "string" && PINS[ref]) return PINS[ref];
  return null;
}

function resolveDefaultPin() {
  return resolvePinRef(cfg.defaultPin) ?? resolvePinRef(cfg.pin) ?? {};
}

function resolveModelPin(model) {
  if (typeof model === "string") {
    const exact = resolvePinRef(MODEL_PINS[model]);
    if (exact) return exact;
    for (const [k, v] of Object.entries(MODEL_PINS)) {
      if (k.endsWith("*") && model.startsWith(k.slice(0, -1))) {
        const pin = resolvePinRef(v);
        if (pin) return pin;
      }
    }
  }
  return resolveDefaultPin();
}

// Local-route overrides, re-read on every request so a flip in the override
// file takes effect immediately. A missing file means "no routes"; a broken
// file is warned about on stderr and ignored (OpenRouter stays the default).
function loadRoutes() {
  let raw;
  try { raw = readFileSync(OVERRIDE_PATH, "utf8"); } catch { return {}; }
  let parsed;
  try { parsed = JSON.parse(raw); } catch (err) {
    console.error(`or-pin-proxy: ignoring override file ${OVERRIDE_PATH}: ${err.message}`);
    return {};
  }
  return parsed && typeof parsed === "object" && parsed.routes && typeof parsed.routes === "object"
    ? parsed.routes
    : {};
}

// Same match semantics as modelPins: exact key first, then "prefix/*" globs,
// matched against the post-alias model id. A route is active unless it
// explicitly sets "enabled": false.
function resolveRoute(model, routes) {
  if (typeof model !== "string") return null;
  const exact = routes[model];
  if (exact && typeof exact === "object") return { key: model, ...exact };
  for (const [k, v] of Object.entries(routes)) {
    if (k.endsWith("*") && model.startsWith(k.slice(0, -1)) && v && typeof v === "object") {
      return { key: k, ...v };
    }
  }
  return null;
}

function prepareBody(bodyBuf, contentType) {
  const fallback = { buf: bodyBuf, model: null, alias: null, injected: false, pin: resolveDefaultPin(), route: null, localModel: null };
  if (!contentType || !/json/i.test(contentType)) return fallback;
  let body;
  try { body = JSON.parse(bodyBuf.toString("utf8")); } catch { return fallback; }
  if (typeof body !== "object" || body === null || Array.isArray(body)) return fallback;
  let alias = null;
  let changed = false;
  if (typeof body.model === "string" && Object.hasOwn(MODEL_ALIASES, body.model)) {
    const full = MODEL_ALIASES[body.model];
    if (typeof full === "string" && full !== body.model) {
      alias = body.model;
      body.model = full;
      changed = true;
    }
  }
  const model = typeof body.model === "string" ? body.model : null;
  // A local route wins over pin policy: reroute the request, skip injection.
  const route = resolveRoute(model, loadRoutes());
  if (route && route.enabled !== false) {
    const localModel = typeof route.model === "string" ? route.model : body.model;
    if (localModel !== body.model) { body.model = localModel; changed = true; }
    return {
      buf: changed ? Buffer.from(JSON.stringify(body), "utf8") : bodyBuf,
      model, alias, injected: false, pin: resolveDefaultPin(), route, localModel,
    };
  }
  const pin = resolveModelPin(model);
  let injected = false;
  if (!body.provider || typeof body.provider !== "object" || Array.isArray(body.provider)) {
    body.provider = { ...pin };
    injected = true;
    changed = true;
  } else {
    for (const [k, v] of Object.entries(pin)) {
      if (!(k in body.provider)) { body.provider[k] = v; injected = true; changed = true; }
    }
  }
  return {
    buf: changed ? Buffer.from(JSON.stringify(body), "utf8") : bodyBuf,
    model, alias, injected, pin, route: null, localModel: null,
  };
}

const server = http.createServer((req, res) => {
  const chunks = [];
  req.on("data", c => chunks.push(c));
  req.on("end", () => {
    const raw = Buffer.concat(chunks);
    const mutating = req.method === "POST" || req.method === "PUT" || req.method === "PATCH";
    const prepared = mutating && raw.length > 0
      ? prepareBody(raw, req.headers["content-type"])
      : { buf: raw, model: null, alias: null, injected: false, pin: resolveDefaultPin(), route: null, localModel: null };
    const { buf: body, model, alias, injected, pin, route, localModel } = prepared;
    const headers = { ...req.headers };
    delete headers["connection"];
    headers["content-length"] = String(body.length);
    let doRequest = https.request;
    let upOpts;
    let routeLog = ` pin=${injected ? (Array.isArray(pin?.only) ? pin.only.join(",") : "?") : "-"}`;
    if (route) {
      let u;
      try { u = new URL(route.baseUrl); } catch (err) {
        res.writeHead(502, { "content-type": "application/json" });
        res.end(JSON.stringify({ error: { message: `or-pin-proxy: route "${route.key}" has an invalid baseUrl: ${err.message}` } }));
        return;
      }
      if (route.keyFile) {
        let key;
        try { key = readFileSync(join(os.homedir(), route.keyFile), "utf8").trim(); } catch (err) {
          res.writeHead(502, { "content-type": "application/json" });
          res.end(JSON.stringify({ error: { message: `or-pin-proxy: route "${route.key}" key file "${route.keyFile}" unreadable: ${err.message}` } }));
          return;
        }
        headers.authorization = `Bearer ${key}`;
      }
      if (u.protocol === "http:") doRequest = http.request;
      headers.host = u.host;
      upOpts = {
        hostname: u.hostname,
        port: u.port || (u.protocol === "https:" ? 443 : 80),
        method: req.method,
        path: req.url,
        headers,
      };
      routeLog = ` route=${route.key} local_model=${localModel}`;
    } else {
      headers.host = UPSTREAM_HOST;
      upOpts = { hostname: UPSTREAM_HOST, port: 443, method: req.method, path: UPSTREAM_PREFIX + req.url, headers };
    }
    const up = doRequest(upOpts, upRes => {
      console.log(`${req.method} ${req.url}${model ? ` model=${model}` : ""}${alias ? ` alias=${alias}` : ""}${routeLog} -> ${upRes.statusCode}`);
      res.writeHead(upRes.statusCode, upRes.headers);
      upRes.pipe(res);
    });
    up.on("error", err => {
      console.error(`${req.method} ${req.url} upstream error: ${err.message}`);
      if (!res.headersSent) res.writeHead(502, { "content-type": "application/json" });
      res.end(JSON.stringify({ error: { message: "or-pin-proxy upstream error: " + err.message } }));
    });
    res.on("close", () => up.destroy());
    up.end(mutating ? body : undefined);
  });
});
server.listen(LISTEN_PORT, LISTEN_HOST, () => {
  console.log(`or-pin-proxy listening on ${LISTEN_HOST}:${LISTEN_PORT} -> https://${UPSTREAM_HOST}${UPSTREAM_PREFIX} (pins=${Object.keys(PINS).length} aliases=${Object.keys(MODEL_ALIASES).length} modelPins=${Object.keys(MODEL_PINS).length} default=${(resolveDefaultPin().only || []).join(",") || "none"}) overrides=${OVERRIDE_PATH}`);
});
