package main

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

const (
	MaxWaitDefault = 600 // 10 minutes max for public use
	MaxWaitLimit   = 600
)

type MeasurementResult struct {
	IdleTimeout    float64
	Recommended    int
	Error          string
	ServerTimedOut bool
}

// packetLogger wraps a net.Conn to log all reads
type packetLogger struct {
	conn    net.Conn
	updates chan<- string
}

func (p *packetLogger) Read(b []byte) (int, error) {
	n, err := p.conn.Read(b)
	if n > 0 {
		timestamp := time.Now().Format("15:04:05.000")
		preview := sanitizeData(b[:n])
		// Format: __PACKET__time|type|size|data
		p.updates <- fmt.Sprintf("__PACKET__%s|RECV|%d bytes|%s", timestamp, n, preview)
	}
	return n, err
}

func (p *packetLogger) Write(b []byte) (int, error) {
	n, err := p.conn.Write(b)
	if n > 0 {
		timestamp := time.Now().Format("15:04:05.000")
		preview := sanitizeData(b[:n])
		// Format: __PACKET__time|type|size|data
		p.updates <- fmt.Sprintf("__PACKET__%s|SEND|%d bytes|%s", timestamp, n, preview)
	}
	return n, err
}

func sanitizeData(data []byte) string {
	preview := string(data)
	if len(preview) > 150 {
		preview = preview[:150] + "..."
	}
	// Escape special chars for display
	preview = strings.ReplaceAll(preview, "\r\n", " ")
	preview = strings.ReplaceAll(preview, "\n", " ")
	preview = strings.ReplaceAll(preview, "\r", " ")
	preview = strings.ReplaceAll(preview, "|", "/") // Escape our delimiter
	return preview
}

func (p *packetLogger) Close() error                       { return p.conn.Close() }
func (p *packetLogger) LocalAddr() net.Addr                { return p.conn.LocalAddr() }
func (p *packetLogger) RemoteAddr() net.Addr               { return p.conn.RemoteAddr() }
func (p *packetLogger) SetDeadline(t time.Time) error      { return p.conn.SetDeadline(t) }
func (p *packetLogger) SetReadDeadline(t time.Time) error  { return p.conn.SetReadDeadline(t) }
func (p *packetLogger) SetWriteDeadline(t time.Time) error { return p.conn.SetWriteDeadline(t) }

// MeasureKeepAlive measures the server's idle timeout
func MeasureKeepAlive(rawURL string, maxWait int, updates chan<- string) MeasurementResult {
	// Validate and cap max wait
	if maxWait <= 0 || maxWait > MaxWaitLimit {
		maxWait = MaxWaitDefault
	}

	// Parse URL
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return MeasurementResult{Error: fmt.Sprintf("Invalid URL: %v", err)}
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return MeasurementResult{Error: "URL must be http or https"}
	}

	host := parsed.Hostname()
	port := parsed.Port()
	path := parsed.Path
	if path == "" {
		path = "/"
	}
	if parsed.RawQuery != "" {
		path += "?" + parsed.RawQuery
	}

	useTLS := parsed.Scheme == "https"
	if port == "" {
		if useTLS {
			port = "443"
		} else {
			port = "80"
		}
	}

	// Check for private IPs (SSRF protection)
	ips, err := net.LookupIP(host)
	if err != nil {
		return MeasurementResult{Error: fmt.Sprintf("DNS lookup failed: %v", err)}
	}
	for _, ip := range ips {
		if isPrivateIP(ip) {
			return MeasurementResult{Error: "Access to private IP addresses is not allowed"}
		}
	}

	// Send structured data for UI
	updates <- fmt.Sprintf("__HOST__%s", host)
	updates <- fmt.Sprintf("__PORT__%s", port)
	updates <- "__STATUS__Connecting"

	tlsStr := "no"
	if useTLS {
		tlsStr = "yes"
	}
	updates <- fmt.Sprintf("Starting probe: %s:%s (TLS: %s, Path: %s, Max wait: %ds)", host, port, tlsStr, path, maxWait)

	// Connect
	address := net.JoinHostPort(host, port)
	updates <- fmt.Sprintf("Connecting to %s...", address)

	var conn net.Conn
	dialer := &net.Dialer{Timeout: 30 * time.Second}

	if useTLS {
		conn, err = tls.DialWithDialer(dialer, "tcp", address, &tls.Config{
			ServerName: host,
		})
	} else {
		conn, err = dialer.Dial("tcp", address)
	}
	if err != nil {
		return MeasurementResult{Error: fmt.Sprintf("Connection failed: %v", err)}
	}
	defer conn.Close()

	// Wrap connection with packet logger
	loggedConn := &packetLogger{conn: conn, updates: updates}

	updates <- "__STATUS__Sending Request"
	updates <- "Connected! Sending HTTP request..."

	// Send HTTP request
	request := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nConnection: keep-alive\r\n\r\n", path, host)
	_, err = loggedConn.Write([]byte(request))
	if err != nil {
		return MeasurementResult{Error: fmt.Sprintf("Failed to send request: %v", err)}
	}

	// Read response headers
	reader := bufio.NewReader(loggedConn)
	var gotResponse bool
	var firstResponseTime time.Time

	// Read until we get the full response (headers + body)
	for {
		conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		line, err := reader.ReadString('\n')
		if err != nil {
			if !gotResponse {
				return MeasurementResult{Error: fmt.Sprintf("Failed to read response: %v", err)}
			}
			break
		}
		if !gotResponse {
			firstResponseTime = time.Now() // Capture time of FIRST data received
			gotResponse = true
		}

		// Look for end of headers
		if line == "\r\n" || line == "\n" {
			break
		}
	}

	// Drain any remaining buffered data
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 4096)
	for {
		n, err := reader.Read(buf)
		if n == 0 || err != nil {
			break
		}
	}

	responseReceivedTime := firstResponseTime // Use first response time, not drain end time
	updates <- "__STATUS__Waiting"
	updates <- fmt.Sprintf("Response received at %s, waiting for server to close connection...", responseReceivedTime.Format("15:04:05.000"))

	// Wait for server to close connection
	startWait := time.Now()
	lastSecond := -1

	for {
		elapsed := time.Since(startWait)
		currentSecond := int(elapsed.Seconds())

		if elapsed >= time.Duration(maxWait)*time.Second {
			updates <- fmt.Sprintf("Reached max wait time (%ds) without server closing connection", maxWait)
			updates <- fmt.Sprintf("__RESULT__%d+", maxWait)
			return MeasurementResult{ServerTimedOut: true, IdleTimeout: float64(maxWait)}
		}

		// Progress update every second
		if currentSecond != lastSecond {
			updates <- fmt.Sprintf("__TIMER__%d", currentSecond)
			lastSecond = currentSecond
		}

		// Try to read - if server closes, we'll get EOF
		conn.SetReadDeadline(time.Now().Add(1 * time.Second))
		n, err := reader.Read(buf)
		if n > 0 {
			timestamp := time.Now().Format("15:04:05.000")
			preview := sanitizeData(buf[:n])
			updates <- fmt.Sprintf("__PACKET__%s|RECV|%d bytes|%s", timestamp, n, preview)
		}

		if err != nil {
			// Check if it's a timeout (expected) or actual close
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				continue
			}

			// Server closed the connection (received FIN)
			closeTime := time.Now()
			idleTimeout := closeTime.Sub(responseReceivedTime).Seconds()

			// Log FIN packet in the packet table
			updates <- fmt.Sprintf("__PACKET__%s|RECV|FIN|Server closed connection (TCP FIN)", closeTime.Format("15:04:05.000"))
			updates <- fmt.Sprintf("Response received: %s | FIN received: %s | Idle duration: %.3fs",
				responseReceivedTime.Format("15:04:05.000"),
				closeTime.Format("15:04:05.000"),
				idleTimeout)

			rounded := int(idleTimeout + 0.5)

			updates <- fmt.Sprintf("__RESULT__%d", rounded)

			return MeasurementResult{
				IdleTimeout: idleTimeout,
				Recommended: rounded,
			}
		}
	}
}

// isPrivateIP checks if an IP is private/reserved
// Allows Docker bridge networks (172.16-31.x.x) for internal service access
func isPrivateIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}

	if ip4 := ip.To4(); ip4 != nil {
		// 0.0.0.0/8
		if ip4[0] == 0 {
			return true
		}
		// 169.254.0.0/16 (link-local)
		if ip4[0] == 169 && ip4[1] == 254 {
			return true
		}
		// 10.0.0.0/8 - block
		if ip4[0] == 10 {
			return true
		}
		// 192.168.0.0/16 - block
		if ip4[0] == 192 && ip4[1] == 168 {
			return true
		}
		// 172.16.0.0/12 - ALLOW for Docker networks
		// (172.16.x.x - 172.31.x.x)
	}
	return false
}
