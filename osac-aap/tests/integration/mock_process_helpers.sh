#!/bin/bash
# Shared helpers for the mock servers started by setup_test_env.sh.
#
# /proc is Linux-only, so the command line is read from ps when it is absent
# (macOS). A pid file is only removed once its process is gone or the pid no
# longer names the expected mock; a process that ignores the signal keeps its
# pid file so the next run can still find and stop it.

process_command_line() {
  local pid="$1"
  if [ -r "/proc/${pid}/cmdline" ]; then
    tr '\0' ' ' < "/proc/${pid}/cmdline"
  elif command -v ps > /dev/null 2>&1; then
    ps -p "${pid}" -o command= 2>/dev/null || true
  fi
}

process_is_running() {
  kill -0 "$1" 2>/dev/null
}

process_is_expected() {
  local pid="$1" expected="$2" command_line
  command_line=$(process_command_line "${pid}")
  [ -n "${command_line}" ] && printf '%s' "${command_line}" | grep -Fq "${expected}"
}

# Returns 0 when the process is gone after the attempt (or was already gone),
# 1 when it is still running, and 2 when the pid no longer names the expected
# command.
stop_mock_process() {
  local pid="$1" expected="$2" label="$3" _attempt
  if ! process_is_running "${pid}"; then
    return 0
  fi
  if ! process_is_expected "${pid}" "${expected}"; then
    echo "WARNING: PID ${pid} is not ${label}; removing the stale pid file without signalling it" >&2
    return 2
  fi
  kill "${pid}" 2>/dev/null || true
  for _attempt in $(seq 1 40); do
    process_is_running "${pid}" || return 0
    sleep 0.25
  done
  echo "WARNING: ${label} (PID ${pid}) did not stop; keeping its pid file" >&2
  return 1
}
