package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"mangahub/internal/controller/catalogrpc"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mangahub/internal/model/catalog"
	"mangahub/internal/model/protocol"
)

// startSeededCatalog runs the real catalog gRPC server on a loopback port.
// The returned stop function shuts it down mid-test.
func startSeededCatalog(t *testing.T) (addr string, stop func()) {
	t.Helper()
	db, err := catalog.OpenDB(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := catalog.Seed(context.Background(), db, "../../../data/manga_seed.json"); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := catalogrpc.NewGRPCServer(db)
	go gs.Serve(ln)
	t.Cleanup(gs.Stop)
	return ln.Addr().String(), gs.Stop
}

func getRaw(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("GET %s: Content-Type %q, want JSON", url, ct)
	}
	return resp.StatusCode, string(body)
}

func TestSearchManga(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	srv := newTestBackend(t, addr)

	code, body := getRaw(t, srv.URL+"/api/manga?q=one+piece")
	var out struct{ Items []protocol.Manga }
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	if code != http.StatusOK || len(out.Items) != 1 || out.Items[0].ID != "one-piece" {
		t.Fatalf("search one piece: %d %s", code, body)
	}

	code, body = getRaw(t, srv.URL+"/api/manga")
	if err := json.Unmarshal([]byte(body), &out); err != nil || code != http.StatusOK || len(out.Items) < 30 {
		t.Fatalf("empty query: %d, %d items, err %v; want 200 and the whole catalog", code, len(out.Items), err)
	}

	// No match is a successful search with an empty JSON array, not null or 404.
	code, body = getRaw(t, srv.URL+"/api/manga?q=zzzz-no-match")
	if code != http.StatusOK || body != `{"items":[]}` {
		t.Fatalf("no results: got %d %s, want 200 {\"items\":[]}", code, body)
	}

	code, body = getRaw(t, srv.URL+"/api/manga?q="+strings.Repeat("a", 101))
	if code != http.StatusBadRequest || !strings.Contains(body, `"error"`) {
		t.Fatalf("too long query: got %d %s, want 400 JSON error", code, body)
	}
}

func TestGetManga(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	srv := newTestBackend(t, addr)

	code, body := getRaw(t, srv.URL+"/api/manga/death-note")
	var m protocol.Manga
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	if code != http.StatusOK || m.ID != "death-note" || m.Title != "Death Note" || m.Author != "Tsugumi Ohba" ||
		strings.Join(m.Genres, ",") != "mystery,drama,supernatural" || m.Status != "completed" ||
		m.TotalChapters != 108 || !strings.HasPrefix(m.Description, "A student") {
		t.Fatalf("GET death-note: %d %s", code, body)
	}

	code, body = getRaw(t, srv.URL+"/api/manga/no-such-id")
	if code != http.StatusNotFound || body != `{"error":"manga not found"}` {
		t.Fatalf("unknown id: got %d %s, want 404 manga not found", code, body)
	}
}

// TestMangaCatalogDownIs503 stops gRPC while the backend runs (the demo
// scenario) and also points a backend at a catalog that accepts TCP but never
// answers, so only the client deadline can end the call.
func TestMangaCatalogDownIs503(t *testing.T) {
	addr, stop := startSeededCatalog(t)
	stopped := newTestBackend(t, addr)
	if code, _ := getRaw(t, stopped.URL+"/api/manga/one-piece"); code != http.StatusOK {
		t.Fatalf("catalog up: got %d, want 200", code)
	}
	stop()

	hung, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hung.Close() })
	hungSrv := newTestBackend(t, hung.Addr().String())

	for name, base := range map[string]string{"stopped": stopped.URL, "hung": hungSrv.URL} {
		for _, path := range []string{"/api/manga?q=one", "/api/manga/one-piece"} {
			start := time.Now()
			code, body := getRaw(t, base+path)
			elapsed := time.Since(start)
			if code != http.StatusServiceUnavailable || body != `{"error":"Catalog service unavailable"}` {
				t.Errorf("%s %s: got %d %s, want 503 Catalog service unavailable", name, path, code, body)
			}
			if limit := catalogTimeout + 500*time.Millisecond; elapsed > limit {
				t.Errorf("%s %s took %v, want <= %v", name, path, elapsed, limit)
			}
		}
	}
}
