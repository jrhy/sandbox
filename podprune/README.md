# Podprune

Run the local editor from this directory with Node.js, FFmpeg, ffprobe, and the audio.cpp CLI.

```sh
node podprune.mjs episode.mp3
```

The editor writes `episode.podprune/words.json`, `cuts.json`, and `cleaned.wav`. Choose a fresh output directory for each run. Reuse the verbatim timestamps when adjusting pause settings.

```sh
node podprune.mjs --words episode.podprune/words.json --min-pause 0.9 --keep-pause 0.4 --out episode-edit-2 episode.mp3
```

The defaults are English transcription, a −40 dBFS peak threshold, and 300 ms retained from pauses of at least 600 ms. Use `--language de` for German or `--silence-db=-45` for a quieter threshold. Audio.cpp processes a 16 kHz mono copy. The renderer uses the first audio stream's original sample rate and channels and writes 16-bit PCM.

Cut times are seconds from the start of the source. The merged frame ranges in the cut list are the exact intervals removed, with exclusive ends. The editor applies a 3 ms taper at joins. It detects standalone filled pauses and immediate single-word repetitions of three or more, and exact phrase repeats of 2–60 words. It uses average audio energy to choose the stronger take. Speaker changes, background music, and deliberate rhetorical repetition can affect these suggestions.

## Native runtime

The editor discovers `.build/audio/bin/audiocpp_cli` in the working directory, or uses the CLI on PATH. Override this with `--cli PATH`. To build a smaller Metal-enabled CLI with just the CrisperWhisper family:

```sh
git clone --recursive https://github.com/0xShug0/audio.cpp .build/audio.cpp
git -C .build/audio.cpp checkout 2d58fb251e4eb396f2b07f25c60d2fde16cd633c
git -C .build/audio.cpp submodule update --init --recursive
cmake -S .build/audio.cpp -B .build/crisper-local -DCMAKE_BUILD_TYPE=Release -DAUDIOCPP_MODEL_SET=custom -DAUDIOCPP_MODELS=crisperwhisper -DENGINE_ENABLE_METAL=ON -DENGINE_ENABLE_ANE=OFF -DENGINE_ENABLE_OPENMP=OFF -DAUDIOCPP_BUILD_NATIVE_MODEL_MANAGER=OFF
cmake --build .build/crisper-local --target audiocpp_cli -j 8
export AUDIOCPP_CLI="$PWD/.build/crisper-local/bin/audiocpp_cli"
```

The default model path is `~/.cache/models/crisperwhisper-2-large-q8_0.gguf`. Use `--model PATH` to override it. [Model download](https://huggingface.co/audio-cpp/audio.cpp-gguf/resolve/main/CrisperWhisper2.0-GGUF/crisperwhisper-2-large-q8_0.gguf)
