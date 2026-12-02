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
# path — in block style (tracked by indentation) and in flow style
# (gatewayapi: {gatewayAddress: ...}, searched inside the braces with
# quoted scalars masked so a string that merely mentions the key is not
# a setting; a quoted span followed by a colon is a key and is kept).
# Anchored mappings (&name {…}) are searched too; alias references
# (*name) are not resolved. A quoted value counts as set only when it
# holds at least one character: "", '', null and ~ mean unset.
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
    BEGIN { target = "service.ingress.gatewayapi.gatewayAddress"; n = 0
            QR = "[\"" q "]" }

    # Blank lines, comments and list items do not change the path.
    /^[[:space:]]*(#|$)/ { next }
    /^[[:space:]]*-[[:space:]]/ { next }
    {
      match($0, /^[[:space:]]*/); ind = RLENGTH
      line = substr($0, RLENGTH + 1)
      # Keys may be quoted ("gatewayAddress": is valid YAML).
      if (line !~ "^" QR "?[A-Za-z0-9_.-]+" QR "?[[:space:]]*:") next
      key = line
      sub(/:.*/, "", key)
      sub(/[[:space:]]+$/, "", key)
      kc = substr(key, 1, 1)
      if ((kc == "\"" || kc == q) && length(key) > 1 \
          && substr(key, length(key), 1) == kc)
        key = substr(key, 2, length(key) - 2)
      # Drop keys at or below this indentation, then extend the parent
      # path; only the exact target path counts, so a same-named key
      # under an unrelated mapping is ignored.
      while (n > 0 && indents[n] >= ind) n--
      parent = (n > 0 ? paths[n] : "")
      n++; indents[n] = ind; paths[n] = (parent == "" ? key : parent "." key)
      val = line
      sub(/^[^:]*:[[:space:]]*/, "", val)
      sub(/[[:space:]]+$/, "", val)
      if (paths[n] == target) {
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
      # A flow mapping on this line can carry the rest of the target path:
      # service: {ingress: {gatewayapi: {gatewayAddress: ...}}}. The
      # mapping may be anchored (&name): strip the anchor before the brace.
      fval = val
      sub(/^&[^[:space:]]+[[:space:]]+/, "", fval)
      if (substr(fval, 1, 1) == "{" && index(target, paths[n] ".") == 1) {
        inner = substr(fval, 2)
        if (flowfind(inner, maskquotes(inner), substr(target, length(paths[n]) + 2))) {
          print "1"; exit
        }
      }
    }

    # Replace the contents of quoted scalars with spaces, keeping the
    # delimiters, so a key search cannot match inside a quoted value.
    # A quoted span followed by a colon is a key, not a value, and is
    # kept intact. Length-preserving, so match offsets index the
    # original string too.
    function maskquotes(s,   out, i, j, k, c, qc) {
      out = s
      for (i = 1; i <= length(s); i++) {
        c = substr(s, i, 1)
        if (c != "\"" && c != q) continue
        qc = c
        j = i + 1
        while (j <= length(s) && substr(s, j, 1) != qc) j++
        if (j > length(s)) continue
        k = j + 1
        while (k <= length(s) && substr(s, k, 1) == " ") k++
        if (substr(s, k, 1) != ":") {
          for (i = i + 1; i < j; i++)
            out = substr(out, 1, i - 1) " " substr(out, i + 1)
        }
        i = j
      }
      return out
    }

    # Search a flow mapping for the remaining dotted key path and report
    # whether its final gatewayAddress key holds a non-empty value.
    # content is the original, mcontent the quote-masked copy (same
    # length); the key search runs on mcontent, the value read on content.
    function flowfind(content, mcontent, remaining,   nk, rest, mrest, c1, v) {
      split(remaining, parts, ".")
      nk = parts[1]
      if (!match(mcontent, "(^|[,{[:space:]])" QR "?" nk QR "?[[:space:]]*:")) return 0
      rest = substr(content, RSTART + RLENGTH)
      mrest = substr(mcontent, RSTART + RLENGTH)
      sub(/^[[:space:]]+/, "", rest)
      sub(/^[[:space:]]+/, "", mrest)
      if (remaining ~ /\./) {
        # Nested flow mapping, possibly anchored: strip the anchor from
        # both copies (the anchor name carries no quotes, so the same
        # text is removed from each) and search inside the braces.
        nrest = rest
        nmrest = mrest
        sub(/^&[^[:space:]]+[[:space:]]+/, "", nrest)
        sub(/^&[^[:space:]]+[[:space:]]+/, "", nmrest)
        if (substr(nmrest, 1, 1) != "{") return 0
        return flowfind(substr(nrest, 2), substr(nmrest, 2), \
                        substr(remaining, length(nk) + 2))
      }
      c1 = substr(rest, 1, 1)
      if (c1 == "\"") return (substr(rest, 2, 1) != "\"")
      if (c1 == q) return (substr(rest, 2, 1) != q)
      v = rest
      sub(/[},].*/, "", v)
      sub(/[[:space:]]+$/, "", v)
      return (v != "" && v != "~" && v != "null" && v !~ /^#/)
    }
  ' "$f")
  if [ -n "$out" ]; then
    hits="${hits:+$hits }$f"
  fi
done

[ -z "$hits" ] || printf '%s\n' "$hits"
