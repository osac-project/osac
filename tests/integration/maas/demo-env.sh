#!/usr/bin/env bash

# Every directory entry leading to the demo must be protected against replacement.
# A sticky directory such as /tmp protects entries owned by the user or root.
maas_demo_validate_parent() {
  local dir parent uid mode
  dir="$(dirname -- "$1")"
  [[ "$dir" == /* ]] || dir="$PWD/$dir"
  while :; do
    if [[ -L "$dir" || "$dir/" == *"/../"* ]]; then
      echo "Error: untrusted demo parent path: $dir" >&2
      return 1
    fi
    if [[ -e "$dir" ]]; then
      read -r uid mode < <(stat -c '%u %a' -- "$dir") || return 1
      if [[ ! -d "$dir" || ( "$uid" != 0 && "$uid" != "$UID" ) ]] ||
        (( (8#$mode & 0022) != 0 && (8#$mode & 01000) == 0 )); then
        echo "Error: untrusted demo parent directory: $dir" >&2
        return 1
      fi
    fi
    parent="$(dirname -- "$dir")"
    [[ "$dir" != "$parent" ]] || break
    dir="$parent"
  done
}

# The same Podman Kind environment can be used from different login sessions.
maas_demo_lock_dir="/tmp/.osac-6488-maas-demo-${UID}.lock"
maas_demo_lock() {
  local lock_dir="$maas_demo_lock_dir"
  maas_demo_validate_parent "$lock_dir" || return 1
  mkdir -m 700 -- "$lock_dir" 2>/dev/null || [[ -d "$lock_dir" ]] || return 1
  if [[ -L "$lock_dir" || ! -O "$lock_dir" || "$(stat -c '%a' -- "$lock_dir")" != 700 ]]; then
    echo "Error: untrusted demo lock directory: $lock_dir" >&2
    return 1
  fi
  exec {maas_demo_lock_fd}<"$lock_dir"
  flock -n "$1" "$maas_demo_lock_fd" || { echo "Error: a conflicting demo operation is already running" >&2; return 1; }
  trap 'flock -u "$maas_demo_lock_fd"' EXIT
}

# demo.env is executable shell content in a predictable /tmp directory. Only
# load it when the setup marker and both files are private and user-owned.
maas_demo_validate_owner() {
  local demo_dir="$1" marker="$2" directory_mode
  demo_dir="$(realpath -ms -- "$demo_dir")" || return 1
  maas_demo_validate_parent "$demo_dir" || return 1
  if [[ ! -d "$demo_dir" || -L "$demo_dir" || ! -O "$demo_dir" ]]; then
    echo "Error: refusing to load demo environment from an untrusted directory: $demo_dir" >&2
    return 1
  fi
  directory_mode="$(stat -c '%a' "$demo_dir")" || return 1
  if [[ ! "$directory_mode" =~ ^[0-7]{3,4}$ ]] || (( (8#$directory_mode & 0022) != 0 )); then
    echo "Error: demo directory must not be writable by other users: $demo_dir" >&2
    return 1
  fi
  if [[ ! -f "$marker" || -L "$marker" || ! -O "$marker" ||
    "$(stat -c '%a' "$marker")" != 600 ]]; then
    echo "Error: refusing to load demo environment without a private ownership marker: $marker" >&2
    return 1
  fi
}

maas_demo_load_env() {
  local demo_dir="$1" env_file="$2" marker="$3"
  if [[ ! -e "$env_file" && ! -L "$env_file" ]]; then
    return 0
  fi
  maas_demo_validate_owner "$demo_dir" "$marker" || return 1
  if [[ ! -f "$env_file" || -L "$env_file" || ! -O "$env_file" ||
    "$(stat -c '%a' "$env_file")" != 600 ]]; then
    echo "Error: refusing to load an untrusted demo environment file: $env_file" >&2
    return 1
  fi

  # shellcheck disable=SC1090
  source "$env_file"
}
