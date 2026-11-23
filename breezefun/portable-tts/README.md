# Portable speech service

The service uses Chatterbox Turbo on CPU. Use Python 3.11 and run
`./setup.sh` to create `.venv-chatterbox`. On macOS, Homebrew provides
Python 3.11 through `brew install python@3.11`. On Linux the setup script
installs the CPU PyTorch wheels. Install FFmpeg if you need MP3 responses.

On the tested Mac, warm CPU-only synthesis took roughly twice the audio
duration. A 1.5-second clip took about 3.5 seconds in the browser. That makes
Chatterbox usable for short requests, with quite good speech quality. Breeze
TTS sounds noticeably more polished. For interactive Breeze synthesis, use a
GPU-backed runtime or an external API. The tested Breeze CPU path took several
minutes for a short request.

The first request downloads the public model into
`.private/chatterbox-cache/` and prepares the reference voice. The launcher
sets the Hugging Face Hub and Xet cache paths under that writable location.
Set `TTS_HF_CACHE` to override the cache directory. Keep it outside Git.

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
| `reference_audio` | Private reference WAV longer than five seconds, absolute or relative to the server JSON |

Client JSON uses `base_url` including the `/v1` suffix, along with the same
`token`, `model`, and `voice`. Use an SSH tunnel or a private TLS proxy to
reach the service remotely, since the launcher serves plain HTTP.

```sh
TTS_CONFIG=.private/server.json ./run-web.sh
```

Open the service root in your browser. Enter the access token and text,
then generate, play, or download the WAV. Select **Remember token on this browser**
to store a valid token in this site’s local storage. Uncheck it to remove the
saved token. The page does not save speech text to local storage.

In another shell, send a private text file to the service.

```sh
python3 run-stream.py .private/client.json < .private/input.txt > .private/output.wav
```

Watch the terminal for model load and synthesis timings. The browser
displays elapsed time while it waits for audio. The server runs one synthesis
at a time. The CLI reads one UTF-8 request from stdin and writes binary audio
to stdout.

The OpenAI-style route is `POST /v1/audio/speech`. Set your client's base URL
to the service URL ending in `/v1`, and use the configured token as its API key.
Send the configured model and voice names and up to 4,096 characters in
`input`. The route supports `response_format` values `mp3` (default) and
`wav`. Audio is buffered until synthesis completes. Supported requests use
default speed, empty instructions, and audio responses.

- [Chatterbox upstream](https://github.com/resemble-ai/chatterbox)
- [OpenAI speech request reference](https://developers.openai.com/api/reference/resources/audio/subresources/speech/methods/create)
