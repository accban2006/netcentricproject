package httpapi

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mangahub/internal/controller/auth"
	"mangahub/internal/controller/tcphub"
	"mangahub/internal/controller/udpnotify"
	"mangahub/internal/controller/wshub"
	"mangahub/internal/model/catalogclient"
	"mangahub/internal/model/protocol"
)

const testAdminToken = "admin-test-token-0123456789"

// startReleaseBackend runs the router with a real UDP notifier and admin
// token; it returns the HTTP base URL and the UDP listener address.
func startReleaseBackend(t *testing.T, catalogAddr string) (base string, udpAddr *net.UDPAddr) {
	t.Helper()
	cc, err := catalogclient.New(catalogAddr, catalogTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	tokens := auth.NewTokens(testSecret, time.Hour, anyUser)
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	notifier := udpnotify.New(conn, tokens)
	go notifier.Serve()
	t.Cleanup(func() { conn.Close() })
	srv := httptest.NewServer(NewRouter(cc, newStore(t), tokens, tcphub.New(tokens, time.Second), notifier, wshub.New(nil), testAdminToken))
	t.Cleanup(srv.Close)
	return srv.URL, conn.LocalAddr().(*net.UDPAddr)
}

func postRelease(t *testing.T, base, token, adminToken, mangaID, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/api/admin/manga/"+mangaID+"/release", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if adminToken != "" {
		req.Header.Set("X-Admin-Token", adminToken)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("POST release: response is not JSON: %v", err)
	}
	return resp.StatusCode, out
}

// subscribeUDP subscribes a fresh UDP socket with token and waits for the ack.
func subscribeUDP(t *testing.T, addr *net.UDPAddr, token string) *net.UDPConn {
	t.Helper()
	conn, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	b, err := json.Marshal(protocol.UDPControl{Type: protocol.TypeSubscribe, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(b); err != nil {
		t.Fatal(err)
	}
	if got := readDatagram(t, conn, 2*time.Second); !strings.Contains(got, `"subscribed"`) {
		t.Fatalf("subscribe ack = %q", got)
	}
	return conn
}

// readDatagram returns the next datagram as text, or "" after wait.
func readDatagram(t *testing.T, conn *net.UDPConn, wait time.Duration) string {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	n, err := conn.Read(buf)
	if err != nil {
		return ""
	}
	return string(buf[:n])
}

func TestReleaseAuthorization(t *testing.T) {
	catalogAddr, _ := startSeededCatalog(t)
	base, udpAddr := startReleaseBackend(t, catalogAddr)
	register(t, base, "reader", "secret123")
	tok := login(t, base, "reader", "secret123")
	sub := subscribeUDP(t, udpAddr, tok)

	cases := []struct {
		name, token, admin string
		want               int
	}{
		{"no JWT", "", testAdminToken, http.StatusUnauthorized},
		{"bad JWT", "not-a-jwt", testAdminToken, http.StatusUnauthorized},
		{"regular user", tok, "", http.StatusForbidden},
		{"wrong admin token", tok, testAdminToken + "x", http.StatusForbidden},
	}
	for _, tc := range cases {
		if code, body := postRelease(t, base, tc.token, tc.admin, "one-piece", `{"chapter":1101}`); code != tc.want || body["error"] == "" {
			t.Errorf("%s: got %d %v, want %d with JSON error", tc.name, code, body, tc.want)
		}
	}
	if got := readDatagram(t, sub, 300*time.Millisecond); got != "" {
		t.Fatalf("rejected release still sent %s", got)
	}
	if code, body := do(t, "GET", base+"/api/manga/one-piece", "", ""); code != http.StatusOK || body["total_chapters"] != float64(1100) {
		t.Fatalf("rejected release changed the catalog: %d %v", code, body)
	}
}

// Release -> gRPC UpdateChapters -> UDP new_chapter to the subscribers only,
// and the new count is used by progress validation.
func TestReleaseUpdatesCatalogThenNotifiesSubscribers(t *testing.T) {
	catalogAddr, _ := startSeededCatalog(t)
	base, udpAddr := startReleaseBackend(t, catalogAddr)
	register(t, base, "alice", "secret123")
	register(t, base, "bob", "secret123")
	alice, bob := login(t, base, "alice", "secret123"), login(t, base, "bob", "secret123")
	subA, subB := subscribeUDP(t, udpAddr, alice), subscribeUDP(t, udpAddr, bob)
	notSubscribed, err := net.DialUDP("udp", nil, udpAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer notSubscribed.Close()

	code, body := postRelease(t, base, alice, testAdminToken, "one-piece", `{"chapter":1101}`)
	m, _ := body["manga"].(map[string]any)
	if code != http.StatusOK || m["total_chapters"] != float64(1101) || body["udp_sent"] != float64(2) {
		t.Fatalf("release: got %d %v, want 200 with total_chapters 1101 and udp_sent 2", code, body)
	}
	want := `{"type":"new_chapter","manga_id":"one-piece","title":"One Piece","chapter":1101}`
	for name, c := range map[string]*net.UDPConn{"alice": subA, "bob": subB} {
		if got := readDatagram(t, c, 2*time.Second); got != want {
			t.Errorf("%s got %q, want %q", name, got, want)
		}
	}
	if got := readDatagram(t, notSubscribed, 300*time.Millisecond); got != "" {
		t.Errorf("unsubscribed socket got %q", got)
	}
	if code, body := do(t, "GET", base+"/api/manga/one-piece", "", ""); code != http.StatusOK || body["total_chapters"] != float64(1101) {
		t.Fatalf("GET after release: %d %v, want total_chapters 1101", code, body)
	}
	if code, _ := do(t, "POST", base+"/api/library", alice, `{"manga_id":"one-piece"}`); code != http.StatusCreated {
		t.Fatalf("add to library: %d", code)
	}
	if code, body := putProgress(t, base, alice, "", "one-piece", `{"current_chapter":1101}`); code != http.StatusOK {
		t.Fatalf("progress to the released chapter: %d %v, want 200", code, body)
	}
}

func TestReleaseInvalidInput(t *testing.T) {
	catalogAddr, _ := startSeededCatalog(t)
	base, udpAddr := startReleaseBackend(t, catalogAddr)
	register(t, base, "admin", "secret123")
	tok := login(t, base, "admin", "secret123")
	sub := subscribeUDP(t, udpAddr, tok)

	cases := []struct {
		name, id, body string
		want           int
	}{
		{"same count", "one-piece", `{"chapter":1100}`, http.StatusBadRequest},
		{"lower count", "one-piece", `{"chapter":5}`, http.StatusBadRequest},
		{"negative", "one-piece", `{"chapter":-1}`, http.StatusBadRequest},
		{"too large", "one-piece", `{"chapter":3000000000}`, http.StatusBadRequest},
		{"not an integer", "one-piece", `{"chapter":"1101"}`, http.StatusBadRequest},
		{"missing chapter", "one-piece", `{}`, http.StatusBadRequest},
		{"not JSON", "one-piece", `chapter=1101`, http.StatusBadRequest},
		{"unknown manga", "does-not-exist", `{"chapter":10}`, http.StatusNotFound},
	}
	for _, tc := range cases {
		if code, body := postRelease(t, base, tok, testAdminToken, tc.id, tc.body); code != tc.want || body["error"] == "" {
			t.Errorf("%s: got %d %v, want %d with JSON error", tc.name, code, body, tc.want)
		}
	}
	if got := readDatagram(t, sub, 300*time.Millisecond); got != "" {
		t.Fatalf("failed release still sent %s", got)
	}
}

func TestReleaseCatalogDownIs503WithoutAlert(t *testing.T) {
	catalogAddr, stop := startSeededCatalog(t)
	base, udpAddr := startReleaseBackend(t, catalogAddr)
	register(t, base, "admin", "secret123")
	tok := login(t, base, "admin", "secret123")
	sub := subscribeUDP(t, udpAddr, tok)
	stop()

	start := time.Now()
	code, body := postRelease(t, base, tok, testAdminToken, "one-piece", `{"chapter":1101}`)
	if code != http.StatusServiceUnavailable || body["error"] != "Catalog service unavailable" {
		t.Fatalf("got %d %v, want 503 Catalog service unavailable", code, body)
	}
	if d := time.Since(start); d > catalogTimeout+500*time.Millisecond {
		t.Fatalf("503 took %v, want within the %v catalog deadline", d, catalogTimeout)
	}
	if got := readDatagram(t, sub, 300*time.Millisecond); got != "" {
		t.Fatalf("release with catalog down still sent %s", got)
	}
}

// startBackend (used by older tests) has no ADMIN_TOKEN: admin routes stay closed.
func TestReleaseDisabledWithoutAdminToken(t *testing.T) {
	srv := newTestBackend(t, noCatalog)
	register(t, srv.URL, "admin", "secret123")
	tok := login(t, srv.URL, "admin", "secret123")
	if code, _ := postRelease(t, srv.URL, tok, "", "one-piece", `{"chapter":1101}`); code != http.StatusForbidden {
		t.Fatalf("got %d, want 403 when ADMIN_TOKEN is not set", code)
	}
}
