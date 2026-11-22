#!/bin/sh
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
: "${TTS_CONFIG:?Set TTS_CONFIG to your private JSON configuration file}"
exec "${TTS_PYTHON:-python3}" "$here/speech.py" serve "$TTS_CONFIG"
