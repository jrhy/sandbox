# AGENTS Notes

For tracing `sb exec` sandbox policy problems, prefer this command:

```sh
log stream --style syslog --level debug --predicate 'eventMessage CONTAINS[c] "Sandbox"' |& tee /tmp/foo
```

This streams Sandbox-related logs and captures them to `/tmp/foo` for later review.

## Apple Numbers files

For reading or patching `.numbers` documents (numbers-parser, AppleScript automation of the
Numbers app, duration-cell unit quirks), see `NUMBERS-NOTES.md`.
