# Portable speech service

The service uses Breeze TTS 2 through MLX Audio. On Linux it explicitly selects
the MLX CPU backend. On Apple Silicon it uses MLX's default device. CPU synthesis
of this checkpoint on Arch remains to be verified.

Use Python 3.14 and run `./setup.sh`. It creates `.venv-breeze`, separate from
the earlier Chatterbox environment. Linux needs glibc 2.35 or later. Install
PortAudio for MLX Audio's sounddevice dependency and FFmpeg for MP3 responses.

Point the server at a complete local MLX checkpoint. The breezefun Studio copy
is `~/sandbox/breezefun/.models/breeze-tts-2-8bit` (about 4.3 GB), including the
`audio_tokenizer` directory. Copy the entire directory to Linux, keeping it
outside Git or under breezefun's ignored `.models/`. An example transfer from
the Mac, with the destination set to your private SSH target and directory:

```sh
rsync -a --partial --progress "$HOME/sandbox/breezefun/.models/breeze-tts-2-8bit/" "$BREEZE_DESTINATION"
```

The launcher sets Hugging Face offline mode and uses an ignored cache under
`.private/`. A complete checkpoint needs no Hugging Face download. If you try
the older Chatterbox revision, set both `HF_HOME` and `HF_HUB_CACHE` to writable
directories before launching; a token does not fix a cache permission error.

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
| `reference_audio` | Private reference WAV, absolute or relative to the server JSON |
| `reference_transcript` | UTF-8 text file containing the exact words in the reference WAV, absolute or relative to the server JSON |
| `model_path` | Complete local MLX checkpoint directory, absolute or relative to the server JSON |

Client JSON uses `base_url` including the `/v1` suffix, along with the same
`token`, `model`, and `voice`. Use an SSH tunnel or a private TLS proxy to
reach the service remotely, since the launcher serves plain HTTP.

```sh
TTS_CONFIG=.private/server.json ./run-web.sh
```

On the Mac, set `TTS_DEVICE=cpu` to force the CPU path. If you already have the
breezefun companion environment installed, you can reuse it for this test:

```sh
TTS_DEVICE=cpu TTS_PYTHON=../companion/.venv/bin/python TTS_CONFIG=.private/server.json ./run-web.sh
```

For the Python 3.14 environment, run `./setup.sh` and omit `TTS_PYTHON`.

Open the service root in your browser. Enter the access token and text,
then generate, play, or download the WAV. Select **Remember token on this browser**
to store a valid token in this site’s local storage. Uncheck it to remove the
saved token. The page does not save speech text to local storage.

In another shell, send a private text file to the service.

```sh
python3 run-stream.py .private/client.json < .private/input.txt > .private/output.wav
```

The first request loads the local model weights. Watch the terminal for model
load and synthesis timings. The browser displays elapsed time while it waits
for audio, which can take several minutes on CPU. The server runs one synthesis at a time. The CLI
reads one UTF-8 request from stdin and writes binary audio to stdout.

The OpenAI-style route is `POST /v1/audio/speech`. Set your client's base URL
to the service URL ending in `/v1`, and use the configured token as its API key.
Send the configured model and voice names and up to 4,096 characters in
`input`. The route supports `response_format` values `mp3` (default) and
`wav`. Audio is buffered until synthesis completes. Supported requests use
default speed, empty instructions, and audio responses.

- [MLX CPU installation](https://ml-explore.github.io/mlx/build/html/install.html)
- [Breeze TTS 2 MLX checkpoint](https://huggingface.co/mlx-community/Breeze-TTS-2-mlx-8bit)
- [OpenAI speech request reference](https://developers.openai.com/api/reference/resources/audio/subresources/speech/methods/create)
