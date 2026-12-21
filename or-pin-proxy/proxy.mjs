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
//   - Responses, including SSE streams, pass through untouched.
//   - Never logs API keys or request/response bodies.
//
// Config: OR_PIN_CONFIG env var, else config.json next to this script.
// Env overrides: OR_PIN_HOST, OR_PIN_PORT (lets one config file be shared
// across machines).
//
// Note on pin semantics: with allow_fallbacks:false and an only:[...] pin,
// a model that the pinned provider does not serve (or has no ZDR endpoint
// for) hard-fails with an OpenRouter "no endpoints matching" error. That is
// deliberate: policy fails loud, never silent.
import http from "node:http";
import https from "node:https";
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

function prepareBody(bodyBuf, contentType) {
  const fallback = { buf: bodyBuf, model: null, alias: null, injected: false, pin: resolveDefaultPin() };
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
    model, alias, injected, pin,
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
      : { buf: raw, model: null, alias: null, injected: false, pin: resolveDefaultPin() };
    const { buf: body, model, alias, injected, pin } = prepared;
    const pinOnly = Array.isArray(pin?.only) ? pin.only.join(",") : "?";
    const headers = { ...req.headers };
    headers.host = UPSTREAM_HOST;
    headers["content-length"] = String(body.length);
    delete headers["connection"];
    const up = https.request({
      hostname: UPSTREAM_HOST, port: 443, method: req.method,
      path: UPSTREAM_PREFIX + req.url, headers,
    }, upRes => {
      console.log(`${req.method} ${req.url}${model ? ` model=${model}` : ""}${alias ? ` alias=${alias}` : ""} pin=${injected ? pinOnly : "-"} -> ${upRes.statusCode}`);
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
  console.log(`or-pin-proxy listening on ${LISTEN_HOST}:${LISTEN_PORT} -> https://${UPSTREAM_HOST}${UPSTREAM_PREFIX} (pins=${Object.keys(PINS).length} aliases=${Object.keys(MODEL_ALIASES).length} modelPins=${Object.keys(MODEL_PINS).length} default=${(resolveDefaultPin().only || []).join(",") || "none"})`);
});
