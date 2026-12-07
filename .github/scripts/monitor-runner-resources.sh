#!/usr/bin/env bash
set -uo pipefail

trap 'exit 0' TERM INT

while true; do
  printf '\n=== Runner resources: %s ===\n' "$(date -u +%FT%TZ)"
  free -m
  df -h / "${RUNNER_TEMP:-/tmp}"
  printf '\nLargest processes (RSS in KiB):\n'
  ps -eo pid,ppid,comm,rss,%mem,%cpu --sort=-rss | head -n 21
  for resource_file in /proc/pressure/memory /sys/fs/cgroup/memory.current /sys/fs/cgroup/memory.peak /sys/fs/cgroup/memory.events; do
    if [[ -r "$resource_file" ]]; then
      printf '\n%s:\n' "$resource_file"
      cat "$resource_file"
    fi
  done
  sleep 15
done
