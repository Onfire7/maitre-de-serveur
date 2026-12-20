# Shared by the *-check.sh scripts; source it, do not run it.

# wait_listening LOG PID: wait for the process PID, whose stderr goes to
# LOG, to log that it is listening. A slow CI runner can take well over the
# few seconds that are enough on a desktop (issue 71), so this waits up to
# 60 s, as relay-check and tunnel-check do. It fails at once if the process
# exits first, and either way prints the end of its log instead of letting
# the next call fail with a bare "connection refused".
wait_listening() {
  local log=$1 pid=$2
  for _ in $(seq 1 600); do
    grep -q listening "$log" 2>/dev/null && return 0
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "FAIL: process $pid exited before it was listening; the end of $(basename "$log"):" >&2
      tail -n 30 "$log" >&2 || true
      return 1
    fi
    sleep 0.1
  done
  echo "FAIL: process $pid was not listening after 60 s; the end of $(basename "$log"):" >&2
  tail -n 30 "$log" >&2 || true
  return 1
}
