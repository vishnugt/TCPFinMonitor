# measureKeepAlive

A tool to measure HTTP keep-alive (idle timeout) of any server. It connects to a target URL, sends an HTTP request with `Connection: keep-alive`, and waits for the server to close the connection — reporting the idle timeout duration.

**Live version:** https://keepalive.gt.ms/

## How It Works

1. Opens a TCP connection (with optional TLS) to the target server
2. Sends an HTTP/1.1 GET request with `Connection: keep-alive`
3. Reads the response, then holds the connection idle
4. Waits for the server to send a TCP FIN, measuring the time between the last response data and the connection close
5. Reports the server's idle timeout in seconds

## Web Interface

The Go server provides a web UI with real-time WebSocket updates showing connection progress, a packet log, and the measured timeout. It includes SSRF protection and per-IP rate limiting.

### Running with Docker

```sh
docker compose up
```

The server starts on port 8080.

### Running Locally

```sh
go build -o keepalive-server .
./keepalive-server
```

Then open http://localhost:8080.

## CLI Script

A standalone bash script is also included for command-line use:

```sh
./measure-keepalive.sh <URL> [max-wait-seconds]
```

**Requirements:** `openssl`, `tcpdump` (needs root/sudo), `grep`, `awk`

**Example:**

```sh
./measure-keepalive.sh https://example.com 300
```
