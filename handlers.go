package main

import (
	"html/template"
	"log"
	"net/http"
	"strconv"
	"sync"

	"github.com/gorilla/websocket"
)

var (
	templates = template.Must(template.ParseGlob("templates/*.html"))
	upgrader  = websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return true // Allow all origins for simplicity
		},
	}

	// Simple rate limiting: track active measurements per IP
	activeMeasurements = make(map[string]int)
	measurementsMu     sync.Mutex
	maxPerIP           = 2
)

func HandleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	templates.ExecuteTemplate(w, "index.html", nil)
}

func HandleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("WebSocket upgrade error: %v", err)
		return
	}
	defer conn.Close()

	// Get client IP for rate limiting
	clientIP := r.RemoteAddr
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		clientIP = forwarded
	}

	// Check rate limit
	measurementsMu.Lock()
	if activeMeasurements[clientIP] >= maxPerIP {
		measurementsMu.Unlock()
		conn.WriteMessage(websocket.TextMessage, []byte("ERROR: Too many active measurements. Please wait."))
		return
	}
	activeMeasurements[clientIP]++
	measurementsMu.Unlock()

	defer func() {
		measurementsMu.Lock()
		activeMeasurements[clientIP]--
		if activeMeasurements[clientIP] <= 0 {
			delete(activeMeasurements, clientIP)
		}
		measurementsMu.Unlock()
	}()

	// Read measurement request
	_, message, err := conn.ReadMessage()
	if err != nil {
		log.Printf("WebSocket read error: %v", err)
		return
	}

	// Parse request: "url|maxWait"
	parts := splitMessage(string(message))
	targetURL := parts[0]
	maxWait := MaxWaitDefault
	if len(parts) > 1 {
		if parsed, err := strconv.Atoi(parts[1]); err == nil && parsed > 0 {
			maxWait = parsed
		}
	}

	// Create updates channel
	updates := make(chan string, 100)

	// Run measurement in goroutine
	go func() {
		result := MeasureKeepAlive(targetURL, maxWait, updates)
		if result.Error != "" {
			updates <- "ERROR: " + result.Error
		}
		close(updates)
	}()

	// Stream updates to WebSocket
	for update := range updates {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(update)); err != nil {
			log.Printf("WebSocket write error: %v", err)
			return
		}
	}

	// Send completion signal
	conn.WriteMessage(websocket.TextMessage, []byte("__DONE__"))
}

func splitMessage(s string) []string {
	var result []string
	current := ""
	for _, c := range s {
		if c == '|' {
			result = append(result, current)
			current = ""
		} else {
			current += string(c)
		}
	}
	result = append(result, current)
	return result
}
