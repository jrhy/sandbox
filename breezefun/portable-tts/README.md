# Portable speech service

This directory can live under breezefun or run by itself on a CPU-only Linux
machine. Chatterbox Turbo synthesizes English speech from your existing private
reference WAV, which must be longer than five seconds. It derives its own voice
conditioning, so expect the result to differ from Breeze. The Breeze transcript
and cached voice data are unnecessary for this backend.

Use Python 3.11 on Linux and install FFmpeg for MP3 responses. Install CPU
PyTorch and TorchAudio wheels in a virtual environment, then install Chatterbox.

```sh
python3.11 -m venv .venv
.venv/bin/python -m pip install torch==2.6.0 torchaudio==2.6.0 --index-url https://download.pytorch.org/whl/cpu
.venv/bin/python -m pip install 'chatterbox-tts==0.1.7'
```

Create the following JSON files under the ignored `.private/` directory or
outside the checkout. Use restrictive permissions, for example by setting
`umask 077` before creating them. Keep the reference WAV, input phrases, and
generated audio there too.

| Server JSON key | Value |
| --- | --- |
| `host` | Private bind address. Use loopback for an SSH tunnel. |
| `port` | Private bind port as a JSON integer |
| `token` | Random bearer token |
| `model` | Model name your client will send |
| `voice` | Voice name your client will send |
| `reference_audio` | Absolute path or path relative to the server JSON |

Client JSON uses `base_url` including the `/v1` suffix, along with the same
`token`, `model`, and `voice`. Use an SSH tunnel or a private TLS proxy to
reach the service remotely, since the launcher serves plain HTTP.

```sh
TTS_PYTHON=.venv/bin/python TTS_CONFIG=.private/server.json ./run-web.sh
```

Open the service root in your browser. Enter the access token and text,
then generate, play, or download the WAV. The page keeps the token and text
in memory for the current session.

In another shell, send a private text file to the service.

```sh
python3 run-stream.py .private/client.json < .private/input.txt > .private/output.wav
```

The first request fetches the public model weights if absent and loads the model
and voice conditioning. The server runs one synthesis at a time. The CLI
reads one UTF-8 request from stdin and writes binary audio to stdout.

The OpenAI-style route is `POST /v1/audio/speech`. Set your client's base URL
to the service URL ending in `/v1`, and use the configured token as its API key.
Send the configured model and voice names and up to 4,096 characters in
`input`. The route supports `response_format` values `mp3` (default) and
`wav`. Audio is buffered until synthesis completes. Supported requests use
default speed, empty instructions, and audio responses.

- [Chatterbox upstream](https://github.com/resemble-ai/chatterbox)
- [OpenAI speech request reference](https://developers.openai.com/api/reference/resources/audio/subresources/speech/methods/create)
