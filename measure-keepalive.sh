#!/usr/bin/env bash
#
# Measures the server-side HTTP keep-alive / idle timeout of a given URL.
#
# Usage:
#   ./measure-keepalive.sh <URL> [max-wait-seconds]
#
# Example:
#   ./measure-keepalive.sh https://pod1-cai.rel.infaqa.com/active-bpel/public/rt/2gsRF5HJIoBbvc0CtEmzKZ/Process4-1
#   ./measure-keepalive.sh https://example.com 300
#
# Requirements: openssl, tcpdump (needs root/sudo), grep, awk
#

set -e

URL="${1:?Usage: $0 <URL> [max-wait-seconds]}"
MAX_WAIT="${2:-3700}"  # default: wait up to ~1 hour

# Parse URL
PROTO=$(echo "$URL" | grep -oP '^\w+')
HOST=$(echo "$URL" | sed -E 's|https?://([^/:]+).*|\1|')
PATH_PART=$(echo "$URL" | sed -E 's|https?://[^/]+(/.*)|\1|' || echo "/")
PORT=$( echo "$URL" | grep -oP ':\K[0-9]+(?=/)' || echo "" )

if [ "$PROTO" = "https" ]; then
  PORT="${PORT:-443}"
  USE_TLS=1
else
  PORT="${PORT:-80}"
  USE_TLS=0
fi

echo "=== Measuring server idle timeout ==="
echo "  Host: $HOST"
echo "  Port: $PORT"
echo "  Path: $PATH_PART"
echo "  TLS:  $([ "$USE_TLS" = "1" ] && echo "yes" || echo "no")"
echo "  Max wait: ${MAX_WAIT}s"
echo ""

TCPDUMP_FILE=$(mktemp /tmp/keepalive-tcpdump.XXXXXX)

# Start tcpdump
tcpdump -i any host "$HOST" and port "$PORT" -nn -tt > "$TCPDUMP_FILE" 2>/dev/null &
TCPDUMP_PID=$!

cleanup() {
  kill "$TCPDUMP_PID" 2>/dev/null || true
  wait "$TCPDUMP_PID" 2>/dev/null || true
  echo ""
  echo "tcpdump output saved to: $TCPDUMP_FILE"
}
trap cleanup EXIT

sleep 1

# Send HTTP request and keep connection open
HTTP_REQUEST="$(printf "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: keep-alive\r\n\r\n" "$PATH_PART" "$HOST")"

echo "Sending request and holding connection idle..."
echo ""

if [ "$USE_TLS" = "1" ]; then
  echo "$HTTP_REQUEST" | openssl s_client -connect "${HOST}:${PORT}" -quiet -ign_eof 2>/dev/null &
else
  echo "$HTTP_REQUEST" | nc -q -1 "$HOST" "$PORT" &
fi
CONN_PID=$!

# Record the time we started waiting
START_TIME=$(date +%s)

# Poll for FIN from server
while true; do
  ELAPSED=$(( $(date +%s) - START_TIME ))

  if [ "$ELAPSED" -ge "$MAX_WAIT" ]; then
    echo ""
    echo "Reached max wait time (${MAX_WAIT}s) without seeing server FIN."
    echo "The server's idle timeout is likely >= ${MAX_WAIT}s."
    break
  fi

  # Check for FIN from server (incoming FIN)
  if grep -q "In.*Flags \[F" "$TCPDUMP_FILE" 2>/dev/null; then
    kill "$CONN_PID" 2>/dev/null || true

    echo ""
    echo "=== Server closed the connection ==="
    echo ""

    # Find the FIRST data packet from server (the response) and the FIN
    FIRST_DATA_TS=$(grep "In.*Flags \[P\.\]" "$TCPDUMP_FILE" | head -1 | awk '{print $1}')
    FIN_TS=$(grep "In.*Flags \[F" "$TCPDUMP_FILE" | head -1 | awk '{print $1}')

    if [ -n "$FIRST_DATA_TS" ] && [ -n "$FIN_TS" ]; then
      IDLE_TIMEOUT=$(echo "$FIN_TS - $FIRST_DATA_TS" | bc 2>/dev/null || awk "BEGIN {printf \"%.3f\", $FIN_TS - $FIRST_DATA_TS}")

      # If tcpdump-based timeout is < 1s but we waited much longer, the
      # initial response packets likely didn't match the In/PUSH pattern.
      # Fall back to wall-clock elapsed time.
      IDLE_INT=$(echo "$IDLE_TIMEOUT" | awk '{printf "%d", $1}')
      if [ "$IDLE_INT" -lt 1 ] && [ "$ELAPSED" -gt 10 ]; then
        echo "  (tcpdump PUSH-to-FIN gap was ${IDLE_TIMEOUT}s — server sent data with FIN)"
        echo "  Using wall-clock elapsed time instead: ${ELAPSED}s"
        echo ""
        ROUNDED=$ELAPSED
      else
        echo "  First server data at: $FIRST_DATA_TS"
        echo "  Server FIN at:        $FIN_TS"
        echo "  Idle timeout:         ${IDLE_TIMEOUT}s"
        echo ""
        ROUNDED=$(echo "$IDLE_TIMEOUT" | awk '{printf "%d", $1 + 0.5}')
      fi

      RECOMMENDED=$(( ROUNDED * 80 / 100 ))
      [ "$RECOMMENDED" -lt 1 ] && RECOMMENDED=1

      echo "  ==> Server idle timeout: ~${ROUNDED}s"
      echo "  ==> Recommended Envoy upstream cluster idle_timeout: ${RECOMMENDED}s"
    else
      echo "  Could not parse timestamps. Check tcpdump output: $TCPDUMP_FILE"
    fi
    break
  fi

  # Print progress every 30 seconds
  if [ $(( ELAPSED % 30 )) -eq 0 ] && [ "$ELAPSED" -gt 0 ]; then
    echo "  ... waiting (${ELAPSED}s elapsed, no FIN yet)"
  fi

  sleep 1
done
