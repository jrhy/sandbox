#!/bin/sh
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
venv="${TTS_VENV:-$here/.venv-breeze}"
"${TTS_SETUP_PYTHON:-python3.14}" -m venv "$venv"
case $(uname -s) in
    Linux) mlx='mlx[cpu]==0.32.4' ;;
    Darwin) mlx='mlx==0.32.4' ;;
    *) echo "Breeze setup supports Linux and Apple Silicon macOS." >&2; exit 1 ;;
esac
"$venv/bin/python" -m pip install "$mlx" 'mlx-audio==0.6.1' 'transformers==5.20.2' soundfile
