#!/bin/bash
# Report instance values files that set a non-empty
# service.ingress.gatewayapi.gatewayAddress (OSAC-7866).
#
# The chart's static bridge slices and the installer-managed bridge use
# identical EndpointSlice names, so the two cannot coexist: the Makefile
# gate fails the install when this script prints anything.
#
# The values lists arrive through the environment (INSTANCE_VALUES,
# INSTANCE_VALUES_EXTRA), never as command-line arguments and never
# interpolated into a shell command: caller-supplied lists are data, and
# shell metacharacters in a file name must not execute. Reading the
# environment keeps every entry data.
#
# gatewayAddress is matched only at its full service.ingress.gatewayapi
# path (block-style YAML, tracked by indentation), not anywhere in the
# file, and a quoted value counts as set only when it holds at least one
# character: "", '', null and ~ mean unset.
#
# Usage: check-gateway-address.sh   (from osac-installer/, no arguments)
set -euo pipefail

hits=""
for f in ${INSTANCE_VALUES:-} ${INSTANCE_VALUES_EXTRA:-}; do
  [ "$f" = "-f" ] && continue
  [ -f "$f" ] || continue
  # Exit nonzero on an unreadable file so the Makefile gate fails closed
  # instead of reading a broken lookup as "no gatewayAddress anywhere";
  # awk's error text reaches the installer's stderr unchanged.
  out=$(awk -v q="'" '
    # Track the mapping path by indentation: every "key:" line extends the
    # path of its parent mapping, and only the exact
    # service.ingress.gatewayapi.gatewayAddress path counts, so a
    # same-named key under an unrelated mapping is ignored.
    BEGIN { n = 0 }
    # Blank lines, comments and list items do not change the path.
    /^[[:space:]]*(#|$)/ { next }
    /^[[:space:]]*-[[:space:]]/ { next }
    {
      match($0, /^[[:space:]]*/); ind = RLENGTH
      line = substr($0, RLENGTH + 1)
      if (line !~ /^[A-Za-z0-9_.-]+:/) next
      key = line
      sub(/:.*/, "", key)
      # Drop keys at or below this indentation, then extend the parent path.
      while (n > 0 && indents[n] >= ind) n--
      parent = (n > 0 ? paths[n] : "")
      n++; indents[n] = ind; paths[n] = (parent == "" ? key : parent "." key)
      if (paths[n] != "service.ingress.gatewayapi.gatewayAddress") next
      val = line
      sub(/^[^:]*:[[:space:]]*/, "", val)
      sub(/[[:space:]]+$/, "", val)
      c1 = substr(val, 1, 1)
      # Quoted: set only when at least one character follows the opening
      # quote, so "" and a trailing comment after it both mean unset.
      if (c1 == "\"") {
        if (substr(val, 2, 1) != "\"") { print "1"; exit }
        next
      }
      if (c1 == q) {
        if (substr(val, 2, 1) != q) { print "1"; exit }
        next
      }
      # Bare: empty, comment, null and ~ mean unset.
      if (val == "" || val ~ /^#/ || val == "~" || val == "null") next
      print "1"; exit
    }
  ' "$f")
  if [ -n "$out" ]; then
    hits="${hits:+$hits }$f"
  fi
done

[ -z "$hits" ] || printf '%s\n' "$hits"
