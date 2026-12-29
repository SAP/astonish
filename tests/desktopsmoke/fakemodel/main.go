// Command fakemodel is a tiny OpenAI-compatible model server for the desktop
// smoke tests. It lists two models and answers every chat completion with
// "pong from <model>" (streamed when asked). It prints {"port":N} on stdout
// once it listens on 127.0.0.1.
//
//	REQUIRE_KEY=k go run ./tests/desktopsmoke/fakemodel
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	key := os.Getenv("REQUIRE_KEY")
	mux := http.NewServeMux()
	authed := func(w http.ResponseWriter, r *http.Request) bool {
		if key != "" && r.Header.Get("Authorization") != "Bearer "+key {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error"}}`)
			return false
		}
		return true
	}
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		if !authed(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"fake-a","object":"model","owned_by":"fake"},{"id":"fake-b","object":"model","owned_by":"fake"}]}`)
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if !authed(w, r) {
			return
		}
		var req struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		text := "pong from " + req.Model
		// Report images in the last message, so smokes can prove a pasted
		// image reached the model.
		if n := len(req.Messages); n > 0 && strings.Contains(string(req.Messages[n-1].Content), `"image_url"`) {
			text += " (saw image)"
		}
		created := time.Now().Unix()
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "cmpl-1", "object": "chat.completion", "created": created, "model": req.Model,
				"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": text}}},
				"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 3, "total_tokens": 4},
			})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		chunk := func(delta map[string]any, finish any) {
			b, _ := json.Marshal(map[string]any{
				"id": "cmpl-1", "object": "chat.completion.chunk", "created": created, "model": req.Model,
				"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
			})
			fmt.Fprintf(w, "data: %s\n\n", b)
			if fl != nil {
				fl.Flush()
			}
		}
		chunk(map[string]any{"role": "assistant", "content": ""}, nil)
		// One content chunk, so the smoke can grep the whole answer.
		chunk(map[string]any{"content": text}, nil)
		chunk(map[string]any{}, "stop")
		b, _ := json.Marshal(map[string]any{"id": "cmpl-1", "object": "chat.completion.chunk", "created": created, "model": req.Model, "choices": []any{}, "usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 3, "total_tokens": 4}})
		fmt.Fprintf(w, "data: %s\n\n", b)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if fl != nil {
			fl.Flush()
		}
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("{\"port\":%d}\n", ln.Addr().(*net.TCPAddr).Port)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.Serve(ln); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
