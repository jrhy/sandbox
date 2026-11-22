#!/bin/sh

set -eu

python3.11 -m venv .venv
.venv/bin/python -m pip install torch==2.6.0 torchaudio==2.6.0 \
  --index-url https://download.pytorch.org/whl/cpu
.venv/bin/python -m pip install 'chatterbox-tts==0.1.7'
