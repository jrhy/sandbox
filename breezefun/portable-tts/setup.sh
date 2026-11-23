#!/bin/sh
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
venv="${TTS_VENV:-$here/.venv-chatterbox}"
"${TTS_SETUP_PYTHON:-python3.11}" -m venv "$venv"
if [ "$(uname -s)" = Linux ]; then
    "$venv/bin/python" -m pip install --index-url https://download.pytorch.org/whl/cpu \
        torch==2.6.0 torchaudio==2.6.0
fi
# Chatterbox's Perth watermarker still imports pkg_resources.
"$venv/bin/python" -m pip install 'setuptools<82' 'chatterbox-tts==0.1.7'
