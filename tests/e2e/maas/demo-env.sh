#!/usr/bin/env bash

# demo.env is executable shell content in a predictable /tmp directory. Only
# load it when the setup marker and both files are private and user-owned.
maas_demo_load_env() {
  local demo_dir="$1" env_file="$2" marker="$3"
  local directory_mode
  if [[ ! -e "$env_file" && ! -L "$env_file" ]]; then
    return 0
  fi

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
  if [[ ! -f "$env_file" || -L "$env_file" || ! -O "$env_file" ||
    "$(stat -c '%a' "$env_file")" != 600 ]]; then
    echo "Error: refusing to load an untrusted demo environment file: $env_file" >&2
    return 1
  fi

  # shellcheck disable=SC1090
  source "$env_file"
}
