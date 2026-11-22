#!/usr/bin/env python3
"""Send UTF-8 stdin to the speech service and write one audio response to stdout."""
import argparse
import json
import shutil
import sys
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen

from speech import read_config

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("config", help="Private client JSON with base_url, token, model and voice")
parser.add_argument("--format", choices=("wav", "mp3"), default="wav")
args = parser.parse_args()
config = read_config(args.config)
request = Request(
    config["base_url"].rstrip("/") + "/audio/speech",
    data=json.dumps({
        "input": sys.stdin.read(),
        "model": config["model"],
        "voice": config["voice"],
        "response_format": args.format,
    }).encode(),
    headers={"Authorization": "Bearer " + config["token"], "Content-Type": "application/json"},
)
try:
    with urlopen(request) as response:
        shutil.copyfileobj(response, sys.stdout.buffer)
except HTTPError as error:
    sys.exit(f"Speech request failed (HTTP {error.code}): {error.read().decode()}")
except URLError as error:
    sys.exit(f"Speech service unavailable: {error.reason}")
