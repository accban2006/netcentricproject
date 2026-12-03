package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"

	"mangahub/internal/model/protocol"
)

const (
	minTCPBackoff = time.Second
	maxTCPBackoff = 10 * time.Second
)

// syncProgress keeps one TCP session open for the signed-in user and applies
// its progress_updated events. A lost connection is retried with capped
// exponential backoff until ctx ends. It runs off the UI goroutine.
func (a *App) syncProgress(ctx context.Context, token string) {
	backoff := minTCPBackoff
	for {
		authed, err := a.tcpSession(ctx, token)
		if ctx.Err() != nil {
			return
		}
		if authed {
			backoff = minTCPBackoff
		}
		state := fmt.Sprintf("disconnected (%v, retry in %v)", err, backoff)
		a.ui(func() {
			a.sessionID = ""
			a.tcpState = state
			a.renderStatus()
		})
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, maxTCPBackoff)
	}
}

// tcpSession runs one connection: send the auth line, wait for the ack with
// the session ID, then read one event per line until the connection ends.
// authed reports whether the server accepted the token.
func (a *App) tcpSession(ctx context.Context, token string) (authed bool, err error) {
	d := net.Dialer{Timeout: httpTimeout}
	conn, err := d.DialContext(ctx, "tcp", a.tcpAddr)
	if err != nil {
		return false, errors.New("server unreachable")
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })() // unblocks the read on quit

	line, err := json.Marshal(protocol.TCPAuth{Type: protocol.TypeAuth, Token: token})
	if err != nil {
		return false, fmt.Errorf("encode auth: %w", err)
	}
	if err := conn.SetDeadline(time.Now().Add(httpTimeout)); err != nil {
		return false, fmt.Errorf("set deadline: %w", err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return false, errors.New("connection lost")
	}
	r := protocol.NewTCPReader(conn)
	raw, err := protocol.ReadTCPLine(r)
	if err != nil {
		return false, errors.New("no auth reply")
	}
	var ack protocol.TCPAuthResult
	if err := json.Unmarshal(raw, &ack); err != nil || ack.Type != protocol.TypeAuthOK || ack.SessionID == "" {
		if ack.Error == "" {
			return false, errors.New("bad auth reply")
		}
		return false, fmt.Errorf("rejected: %s", ack.Error)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return true, fmt.Errorf("clear deadline: %w", err)
	}
	a.ui(func() {
		a.sessionID = ack.SessionID
		a.tcpState = "connected"
		a.renderStatus()
		// Changes made while this session was not registered (login race, reconnect) produced no event.
		a.loadLibrary()
	})

	for {
		// A final line without '\n', or one over MaxTCPLine, is an error, so a cut-off event is never applied.
		raw, err := protocol.ReadTCPLine(r)
		if err != nil {
			return true, errors.New("connection lost")
		}
		var ev protocol.ProgressUpdated
		if json.Unmarshal(raw, &ev) != nil || ev.Type != protocol.TypeProgressUpdated {
			continue // unknown message: ignore it rather than drop the session
		}
		a.ui(func() { a.applyProgress(ev) })
	}
}
