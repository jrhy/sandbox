"""Serve a private reference voice over a small OpenAI-style speech endpoint."""

import argparse
import hmac
import io
import json
import sys
import subprocess
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from threading import Lock
from time import monotonic
from pathlib import Path


def read_config(path):
    with Path(path).expanduser().open(encoding="utf-8") as source:
        return json.load(source)


class Chatterbox:
    def __init__(self, reference):
        self.reference = reference
        self.model = None

    def __call__(self, text):
        import soundfile
        import torch
        from chatterbox.tts_turbo import ChatterboxTurboTTS

        with torch.inference_mode():
            if self.model is None:
                started = monotonic()
                print("Loading Chatterbox Turbo on CPU.", flush=True)
                model = ChatterboxTurboTTS.from_pretrained(device="cpu")
                print("Preparing the reference voice.", flush=True)
                model.prepare_conditionals(str(self.reference))
                self.model = model
                print(f"Chatterbox ready in {monotonic() - started:.1f}s.", flush=True)
            waveform = self.model.generate(text)
        output = io.BytesIO()
        soundfile.write(output, waveform.cpu().numpy().T, self.model.sr,
                        format="WAV", subtype="PCM_16")
        return output.getvalue()


def handler_for(config, synthesize):
    expected_auth = ("Bearer " + config["token"]).encode()
    homepage = Path(__file__).with_name("index.html").read_bytes()
    synthesis_lock = Lock()

    class SpeechHandler(BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass

        def send_body(self, status, content_type, data):
            self.send_response(status)
            self.send_header("Content-Type", content_type)
            self.send_header("Content-Length", str(len(data)))
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.write(data)

        def fail(self, status, message, param=None):
            data = json.dumps({"error": {
                "message": message,
                "type": "server_error" if status >= 500 else "invalid_request_error",
                "param": param,
                "code": None,
            }}).encode()
            self.send_body(status, "application/json", data)

        def authorized(self):
            authorization = self.headers.get("Authorization", "").encode()
            return hmac.compare_digest(authorization, expected_auth)

        def do_GET(self):
            if self.path == "/":
                return self.send_body(200, "text/html; charset=utf-8", homepage)
            if self.path != "/studio/config":
                return self.fail(404, "Unknown endpoint.")
            if not self.authorized():
                return self.fail(401, "Invalid bearer token.")
            metadata = {field: config[field] for field in ("model", "voice")}
            self.send_body(200, "application/json", json.dumps(metadata).encode())

        def do_POST(self):
            if self.path != "/v1/audio/speech":
                return self.fail(404, "Unknown endpoint.")
            if not self.authorized():
                return self.fail(401, "Invalid bearer token.")
            try:
                length = int(self.headers.get("Content-Length", ""))
                if not 0 < length <= 65536:
                    raise ValueError
                request = json.loads(self.rfile.read(length))
                if not isinstance(request, dict):
                    raise ValueError
            except ValueError:
                return self.fail(400, "Expected a JSON object of at most 65536 bytes.")

            text = request.get("input")
            if not isinstance(text, str) or not text.strip() or len(text) > 4096:
                return self.fail(400, "Provide 1 to 4096 characters of text.", "input")
            for field in ("model", "voice"):
                if request.get(field) != config[field]:
                    return self.fail(400, f"Unknown {field}.", field)
            audio_format = request.get("response_format", "mp3")
            if audio_format not in ("mp3", "wav"):
                return self.fail(400, "Choose mp3 or wav.", "response_format")
            for field, default in (("speed", 1), ("instructions", ""), ("stream_format", "audio")):
                if request.get(field, default) != default:
                    return self.fail(400, f"Unsupported {field}.", field)

            try:
                with synthesis_lock:
                    started = monotonic()
                    print("Speech synthesis request started.", flush=True)
                    audio = synthesize(text.strip())
                    print(f"Speech synthesis completed in {monotonic() - started:.1f}s.", flush=True)
                if audio_format == "mp3":
                    audio = subprocess.run(
                        ["ffmpeg", "-nostdin", "-v", "error", "-f", "wav", "-i", "pipe:0",
                         "-f", "mp3", "pipe:1"],
                        input=audio, capture_output=True, check=True,
                    ).stdout
            except Exception as error:
                print(f"Speech generation failed ({type(error).__name__}).", file=sys.stderr)
                return self.fail(500, "Speech generation failed. Check the Chatterbox runtime, model cache and reference audio.")
            self.send_body(200, "audio/mpeg" if audio_format == "mp3" else "audio/wav", audio)

    return SpeechHandler


def serve(config_path):
    path = Path(config_path).expanduser().resolve()
    config = read_config(path)
    for field in ("host", "token", "model", "voice", "reference_audio"):
        if not isinstance(config.get(field), str) or not config[field].strip():
            raise SystemExit(f"Set {field} in the private server configuration.")
    port = config.get("port")
    if type(port) is not int or not 1 <= port <= 65535:
        raise SystemExit("Set port to an integer from 1 to 65535 in the private configuration.")
    reference = (path.parent / Path(config["reference_audio"]).expanduser()).resolve()
    if not reference.is_file():
        raise SystemExit("The configured reference audio file is unavailable.")
    with ThreadingHTTPServer((config["host"], port), handler_for(config, Chatterbox(reference))) as server:
        print("Speech server ready (Chatterbox Turbo on CPU).", flush=True)
        server.serve_forever()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("serve",))
    parser.add_argument("config")
    serve(parser.parse_args().config)
