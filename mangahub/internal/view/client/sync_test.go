package client

import (
	"bufio"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"
)

// fakeTCP answers every auth line with reply and keeps the connection open
// until the client closes it, so any "disconnected" status comes from the
// client rejecting the stream, not from an EOF.
func fakeTCP(t *testing.T, reply string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				r := bufio.NewReader(conn)
				if _, err := r.ReadString('\n'); err == nil {
					conn.Write([]byte(reply))
				}
				io.Copy(io.Discard, r) // returns once the client hangs up
			}()
		}
	}()
	return ln.Addr().String()
}

// N01 on the client side: a line over MaxTCPLine ends the session instead of
// being buffered without bound, and a non-JSON ack gets a readable status.
func TestTCPMalformedServerStreamShownInStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := newBackend(t)
	for name, tc := range map[string]struct{ user, reply, want string }{
		"overlong event": {"frank", `{"type":"auth_ok","session_id":"s1"}` + "\n" + strings.Repeat("x", 5000) + "\n", "disconnected (connection lost, retry in"},
		"non-JSON ack":   {"gina", "hello\n", "disconnected (bad auth reply, retry in"},
	} {
		t.Run(name, func(t *testing.T) {
			a := startSim(t, srv.URL, fakeTCP(t, tc.reply))
			a.waitFor(t, "login page", func(st libraryState) bool { return st.page == "login" })
			a.typeText(tc.user)
			a.key(tcell.KeyTab)
			a.typeText("secret123")
			a.key(tcell.KeyTab)
			a.key(tcell.KeyTab)
			a.key(tcell.KeyEnter)
			a.waitFor(t, tc.want, func(st libraryState) bool { return strings.HasPrefix(st.tcp, tc.want) })
		})
	}
}
