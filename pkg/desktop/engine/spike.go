package engine

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/websocket"
)

// The spike routes exist to de-risk later streaming work (chat SSE, terminal
// WebSockets) in each OS webview. They carry no data.

var spikeTick = 500 * time.Millisecond

func handleSpikeSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	count := 10
	if v := r.URL.Query().Get("count"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 600 {
			writeError(w, http.StatusBadRequest, "count must be between 1 and 600")
			return
		}
		count = n
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	ticker := time.NewTicker(spikeTick)
	defer ticker.Stop()
	for i := 1; i <= count; i++ {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
		_, _ = fmt.Fprintf(w, "event: tick\ndata: {\"n\":%d}\n\n", i)
		flusher.Flush()
	}
	_, _ = fmt.Fprint(w, "event: done\ndata: {}\n\n")
	flusher.Flush()
}

// handleSpikeWS returns an echo WebSocket handler. Origin is already checked
// by requireLocalClient, so the upgrader accepts the (allowed) origin.
func handleSpikeWS() http.HandlerFunc {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	return func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetReadLimit(64 << 10)
		for {
			mt, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if err := conn.WriteMessage(mt, msg); err != nil {
				return
			}
		}
	}
}
