#!/usr/bin/env bash
# Filter log text from stdin before it is repeated in a public CI log. This is the only redactor of
# the CaaS suite: the Makefile, CI and the AWX bootstrap Job all use it. It covers common key names
# and token shapes and prefers to drop too much. It is not a full secret scanner.
set -euo pipefail

key='(pass(w[a-z]*|phrase)?|pwd|secret|token|authorization|credential|cookie|signature|dockerconfigjson|(api|access|private)[ _-]?key)[a-z0-9_-]*'
quote="[\\\\\"']*"

# A key or scheme that ends its line: drop the next line and any indented ones after it.
next_line_values='
  /-----BEGIN/ { drop = 0 }  # The key block filter below needs this line.
  drop { if (drop++ == 1 || /^[[:space:]]/) next; drop = 0 }
  { print }
  tolower($0) ~ ("(" key ")[^a-z0-9]*[:=][^a-z0-9]*$") || tolower($0) ~ /(bearer|basic)[^a-z0-9]*$/ { drop = 1 }
'

# In order: key blocks, URL user and password, URL query, Bearer/Basic, token shapes, empty values
# (kept, so that they do not hide the rest of a line), secret-like keys, command line flags.
awk -v key="$key" "$next_line_values" | sed -E \
  -e '/-----BEGIN .*-----END/!{/-----BEGIN/,/-----END/d;}' \
  -e 's#-----BEGIN.*#REDACTED#' \
  -e 's#://[^[:space:]"]*@#://REDACTED@#g' \
  -e 's#(://[^?\#[:space:]"]+)[?\#][^[:space:]"]*#\1?REDACTED#g' \
  -e "s#(bearer|basic)([[:space:]]|%20)+${quote}[^[:space:]\"]+#\\1 REDACTED#gI" \
  -e 's#(gh[pousr]_|github_pat_|hvs\.|AKIA|ASIA|eyJ)[A-Za-z0-9_.+/=-]+#REDACTED#g' \
  -e 's#"([a-z_]+)": (null|"")#"\1" empty#gI' \
  -e "s#(${key}${quote}[[:space:]]*([:=]|is[[:space:]])).*#\\1 REDACTED#I" \
  -e "s#((^|[[:space:]\"'])--?[a-z-]*(pass|token|secret|key)[a-z-]*[[:space:]]).*#\\1REDACTED#I" \
  | cut -c1-1000
