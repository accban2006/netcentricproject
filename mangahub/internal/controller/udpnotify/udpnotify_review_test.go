package udpnotify

import (
	"net"
	"testing"
	"time"
)

// startServe runs Serve on a fresh loopback socket and returns the socket,
// a client dialed to it and the channel Serve's result arrives on.
func startServe(t *testing.T) (*net.UDPConn, *net.UDPConn, chan error) {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- New(conn, testTokens).Serve() }()
	client, err := net.DialUDP("udp", nil, conn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() {
		client.Close()
		conn.Close()
	})
	return conn, client, done
}

func requireStillServing(t *testing.T, done chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("Serve stopped: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}

// A send from the server socket to a dead receiver triggers ICMP port
// unreachable; on Windows that can surface as WSAECONNRESET on the next read.
func TestReviewServeSurvivesWriteToDeadReceiver(t *testing.T) {
	conn, client, done := startServe(t)

	dead, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := dead.LocalAddr().(*net.UDPAddr)
	dead.Close()

	for i := 0; i < 3; i++ {
		if _, err := conn.WriteToUDP([]byte(`{"type":"new_chapter"}`), deadAddr); err != nil {
			t.Logf("WriteToUDP to dead receiver: %v", err)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := client.Write([]byte(`{"type":"subscribe"}`)); err != nil {
		t.Fatalf("write: %v", err)
	}
	requireStillServing(t, done)
}

// Any remote host can send a datagram bigger than maxDatagram; it must not
// stop the listener (and with it the whole backend).
func TestReviewServeSurvivesOversizedDatagram(t *testing.T) {
	_, client, done := startServe(t)

	if _, err := client.Write(make([]byte, 4*readBuffer)); err != nil {
		t.Fatalf("write oversized datagram: %v", err)
	}
	requireStillServing(t, done)
}
