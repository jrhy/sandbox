#!/bin/sh
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
: "${TTS_CONFIG:?Set TTS_CONFIG to your private JSON configuration file}"
export HF_HUB_OFFLINE=1
export HF_HOME="${TTS_HF_CACHE:-$here/.private/huggingface}"
export HF_HUB_CACHE="$HF_HOME/hub"
exec "${TTS_PYTHON:-$here/.venv-breeze/bin/python}" "$here/speech.py" serve "$TTS_CONFIG"
