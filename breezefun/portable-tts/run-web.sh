#!/bin/sh
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
: "${TTS_CONFIG:?Set TTS_CONFIG to your private JSON configuration file}"
umask 077
export HF_HOME="${TTS_HF_CACHE:-$here/.private/chatterbox-cache}"
export HF_HUB_CACHE="$HF_HOME/hub"
export HF_XET_CACHE="$HF_HOME/xet"
mkdir -p -- "$HF_HUB_CACHE" "$HF_XET_CACHE"
exec "${TTS_PYTHON:-$here/.venv-chatterbox/bin/python}" "$here/speech.py" serve "$TTS_CONFIG"
