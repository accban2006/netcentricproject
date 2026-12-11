package httpapi

import (
	"encoding/json"
	"mangahub/internal/controller/catalogrpc"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"mangahub/internal/controller/auth"
	"mangahub/internal/controller/tcphub"
	"mangahub/internal/controller/wshub"
	"mangahub/internal/model/catalogclient"
	"mangahub/internal/model/store"
)

const (
	catalogTimeout = 300 * time.Millisecond
	testSecret     = "test-secret-0123456789"
)

func init() { gin.SetMode(gin.TestMode) }

func newTestBackend(t *testing.T, catalogAddr string) *httptest.Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "backend.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return newTestBackendWithStore(t, catalogAddr, st)
}

func newTestBackendWithStore(t *testing.T, catalogAddr string, st *store.Store) *httptest.Server {
	t.Helper()
	srv, _ := startBackend(t, catalogAddr, st)
	return srv
}

// startBackend runs the Gin router and the TCP progress hub on loopback ports.
func startBackend(t *testing.T, catalogAddr string, st *store.Store) (srv *httptest.Server, tcpAddr string) {
	t.Helper()
	cc, err := catalogclient.New(catalogAddr, catalogTimeout)
	if err != nil {
		t.Fatalf("catalogclient.New: %v", err)
	}
	t.Cleanup(func() { cc.Close() })
	tokens := auth.NewTokens(testSecret, time.Hour, st.UserExists)
	hub := tcphub.New(tokens, time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go hub.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	srv = httptest.NewServer(NewRouter(cc, st, tokens, hub, nil, wshub.New(nil), ""))
	t.Cleanup(srv.Close)
	return srv, ln.Addr().String()
}

func getJSON(t *testing.T, url string) (int, map[string]string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode JSON from %s: %v", url, err)
	}
	return resp.StatusCode, body
}

func TestHealthCatalogUp(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := catalogrpc.NewGRPCServer(nil)
	go gs.Serve(ln)
	t.Cleanup(gs.Stop)

	srv := newTestBackend(t, ln.Addr().String())
	code, body := getJSON(t, srv.URL+"/api/health")
	if code != http.StatusOK || body["status"] != "ok" || body["catalog"] != "up" {
		t.Fatalf("got %d %v, want 200 status=ok catalog=up", code, body)
	}
}

func TestHealthCatalogUnavailableIsBounded(t *testing.T) {
	// Refused: nothing listens on the port any more.
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refusedAddr := closed.Addr().String()
	closed.Close()

	// Hung: TCP accepts but never speaks HTTP/2, so only the deadline ends the call.
	hung, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hung.Close() })

	for name, addr := range map[string]string{"refused": refusedAddr, "hung": hung.Addr().String()} {
		t.Run(name, func(t *testing.T) {
			srv := newTestBackend(t, addr)
			start := time.Now()
			code, body := getJSON(t, srv.URL+"/api/health")
			elapsed := time.Since(start)
			if code != http.StatusOK || body["catalog"] != "unavailable" {
				t.Fatalf("got %d %v, want 200 catalog=unavailable", code, body)
			}
			if limit := catalogTimeout + 500*time.Millisecond; elapsed > limit {
				t.Fatalf("health took %v, want <= %v", elapsed, limit)
			}
		})
	}
}

func TestUnknownRouteIsJSON404(t *testing.T) {
	srv := newTestBackend(t, "127.0.0.1:1")
	code, body := getJSON(t, srv.URL+"/api/does-not-exist")
	if code != http.StatusNotFound || body["error"] != "not found" {
		t.Fatalf("got %d %v, want 404 error=not found", code, body)
	}
}
