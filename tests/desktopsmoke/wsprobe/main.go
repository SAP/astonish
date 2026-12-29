// Command wsprobe dials a desktop engine WebSocket (a session terminal), sends
// input and exits 0 once the output contains the expected text. Used by
// tests/desktopsmoke/workbench.sh.
//
//	go run ./tests/desktopsmoke/wsprobe -url ws://127.0.0.1:PORT/... -origin tauri://localhost \
//	    -send 'echo X\n' -expect X -timeout 10s
package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

func main() {
	url := flag.String("url", "", "WebSocket URL")
	origin := flag.String("origin", "tauri://localhost", "Origin header")
	send := flag.String("send", "", `input to send (\n is a newline)`)
	expect := flag.String("expect", "", "text the output must contain")
	timeout := flag.Duration("timeout", 10*time.Second, "overall timeout")
	flag.Parse()
	if *url == "" || *expect == "" {
		fmt.Fprintln(os.Stderr, "wsprobe: -url and -expect are required")
		os.Exit(2)
	}
	hdr := http.Header{}
	if *origin != "" {
		hdr.Set("Origin", *origin)
	}
	d := websocket.Dialer{HandshakeTimeout: *timeout}
	conn, resp, err := d.Dial(*url, hdr)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		fmt.Fprintf(os.Stderr, "wsprobe: dial: %v (status %d)\n", err, status)
		os.Exit(1)
	}
	defer conn.Close()
	if *send != "" {
		if err := conn.WriteMessage(websocket.BinaryMessage, []byte(strings.ReplaceAll(*send, `\n`, "\n"))); err != nil {
			fmt.Fprintf(os.Stderr, "wsprobe: send: %v\n", err)
			os.Exit(1)
		}
	}
	deadline := time.Now().Add(*timeout)
	var out strings.Builder
	for !strings.Contains(out.String(), *expect) {
		_ = conn.SetReadDeadline(deadline)
		_, msg, err := conn.ReadMessage()
		if err != nil {
			fmt.Fprintf(os.Stderr, "wsprobe: %q not seen: %v\noutput: %q\n", *expect, err, out.String())
			os.Exit(1)
		}
		out.Write(msg)
	}
	fmt.Println("wsprobe: ok")
	_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
}
