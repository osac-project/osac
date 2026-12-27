#!/usr/bin/env bash
# Filter log text from stdin before it is repeated in a public CI log: drop URL
# credentials, signed URL queries and secret values, then bound the line length.
set -euo pipefail

sed -E \
  -e 's#(://)[^/@[:space:]]+@#\1REDACTED@#g' \
  -e 's#(https?://[^?[:space:]"]+)\?[^[:space:]"]*#\1?REDACTED#g' \
  -e 's#(bearer|basic)[[:space:]]+[^[:space:]"]+#\1 REDACTED#gI' \
  -e "s#((passw|secret|token|authorization|credential|api[_-]?key|private[_-]?key)[a-z_-]*[\\\\\"' ]*[:=]).*#\\1 REDACTED#I" \
  | cut -c1-400
