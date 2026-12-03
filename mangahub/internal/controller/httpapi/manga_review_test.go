package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"mangahub/internal/controller/catalogrpc"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mangahub/gen/catalogpb"
	"mangahub/internal/model/catalog"
	"mangahub/internal/model/protocol"
)

// fakeCatalog answers GetManga by id so the test can force each gRPC outcome,
// including a handler that is connected but slower than the client deadline.
type fakeCatalog struct {
	catalogpb.UnimplementedCatalogServiceServer
}

func (fakeCatalog) GetManga(ctx context.Context, req *catalogpb.GetMangaRequest) (*catalogpb.Manga, error) {
	switch req.GetId() {
	case "slow":
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
		return nil, status.Error(codes.Internal, "too late")
	case "internal":
		return nil, status.Error(codes.Internal, "secret db path C:/x/catalog.db")
	case "bad":
		return nil, status.Error(codes.InvalidArgument, "bad id")
	}
	return &catalogpb.Manga{Id: req.GetId(), Title: "T"}, nil
}

func (fakeCatalog) SearchManga(ctx context.Context, req *catalogpb.SearchMangaRequest) (*catalogpb.SearchMangaResponse, error) {
	<-ctx.Done() // never answers; only the client deadline can end the call
	return nil, ctx.Err()
}

func startFakeCatalog(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	catalogpb.RegisterCatalogServiceServer(gs, fakeCatalog{})
	go gs.Serve(ln)
	t.Cleanup(gs.Stop)
	return ln.Addr().String()
}

// The catalog is connected and accepts the RPC, but the handler stalls: the
// deadline must still end it with 503. Other gRPC codes map as documented and
// never leak the internal error text.
func TestReviewCatalogStallsMidCallAndCodeMapping(t *testing.T) {
	srv := newTestBackend(t, startFakeCatalog(t))
	if code, _ := getRaw(t, srv.URL+"/api/manga/ok"); code != http.StatusOK {
		t.Fatalf("warm-up: got %d, want 200", code)
	}
	for _, path := range []string{"/api/manga/slow", "/api/manga?q=anything"} {
		start := time.Now()
		code, body := getRaw(t, srv.URL+path)
		elapsed := time.Since(start)
		if code != http.StatusServiceUnavailable || body != `{"error":"Catalog service unavailable"}` {
			t.Errorf("%s: got %d %s, want 503 Catalog service unavailable", path, code, body)
		}
		if elapsed < catalogTimeout || elapsed > catalogTimeout+500*time.Millisecond {
			t.Errorf("%s took %v, want about the %v deadline", path, elapsed, catalogTimeout)
		}
	}
	for path, want := range map[string]struct {
		code int
		body string
	}{
		"/api/manga/internal": {http.StatusInternalServerError, `{"error":"internal server error"}`},
		"/api/manga/bad":      {http.StatusBadRequest, `{"error":"invalid search query or manga id"}`},
	} {
		if code, body := getRaw(t, srv.URL+path); code != want.code || body != want.body {
			t.Errorf("%s: got %d %s, want %d %s", path, code, body, want.code, want.body)
		}
	}
}

// User-typed search text and ids reach the backend URL-encoded; every reply
// must be JSON with a sensible status, never a 500.
func TestReviewMangaInputEdges(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	srv := newTestBackend(t, addr)

	search := func(rawQuery string) (int, string, []protocol.Manga) {
		t.Helper()
		code, body := getRaw(t, srv.URL+"/api/manga?"+rawQuery)
		var out struct{ Items []protocol.Manga }
		if code == http.StatusOK {
			if err := json.Unmarshal([]byte(body), &out); err != nil {
				t.Fatalf("decode %q: %v", body, err)
			}
		}
		return code, body, out.Items
	}
	for _, q := range []string{"%", "&", "+", "'", "\"", "<script>", "進撃", "one piece!", "   "} {
		code, body, _ := search("q=" + url.QueryEscape(q))
		if code != http.StatusOK {
			t.Errorf("q=%q: got %d %s, want 200", q, code, body)
		}
	}
	// Repeated q: Gin uses the first value.
	if _, _, items := search("q=piece&q=naruto"); len(items) != 1 || items[0].ID != "one-piece" {
		t.Errorf("q=piece&q=naruto: got %v, want only one-piece", items)
	}
	// Whitespace-only lists everything, like an empty query.
	if _, _, items := search("q=%20%20"); len(items) < 30 {
		t.Errorf("q=spaces: got %d items, want the whole catalog", len(items))
	}
	// 100 one-byte characters pass, 101 fail (boundary of maxQueryLen).
	if code, body, _ := search("q=" + strings.Repeat("a", 100)); code != http.StatusOK {
		t.Errorf("100-char query: got %d %s, want 200", code, body)
	}
	// Invalid UTF-8 cannot be put into a protobuf string; it is bad input, not a server fault.
	for _, raw := range []string{"q=%FF", "q=%C3%28"} {
		if code, body, _ := search(raw); code != http.StatusBadRequest {
			t.Errorf("%s: got %d %s, want 400 JSON", raw, code, body)
		}
	}

	for _, id := range []string{url.PathEscape("a/b"), url.PathEscape("進撃"), url.PathEscape("' OR 1=1 --"), strings.Repeat("x", 2000), "one-piece%20"} {
		if code, body := getRaw(t, srv.URL+"/api/manga/"+id); code != http.StatusNotFound || !strings.Contains(body, `"error"`) {
			t.Errorf("GET /api/manga/%s: got %d %s, want 404 JSON", id, code, body)
		}
	}
	if code, body := getRaw(t, srv.URL+"/api/manga/%FF"); code != http.StatusBadRequest && code != http.StatusNotFound {
		t.Errorf("GET /api/manga/%%FF: got %d %s, want 400 or 404 JSON", code, body)
	}
}

// Two clients search and read details at the same time through one backend
// and one gRPC connection; each gets its own correct answer (run with -race).
func TestReviewConcurrentClients(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	srv := newTestBackend(t, addr)
	type job struct{ path, want string }
	jobs := []job{
		{"/api/manga?q=piece", "one-piece"},
		{"/api/manga?q=naruto", "naruto"},
		{"/api/manga/death-note", "death-note"},
		{"/api/manga/one-piece", "one-piece"},
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2*len(jobs)*10)
	for c := 0; c < 2; c++ {
		client := &http.Client{Timeout: 5 * time.Second}
		for i := 0; i < 10*len(jobs); i++ {
			wg.Add(1)
			go func(j job) {
				defer wg.Done()
				resp, err := client.Get(srv.URL + j.path)
				if err != nil {
					errs <- err
					return
				}
				defer resp.Body.Close()
				var out struct {
					ID    string           `json:"id"`
					Items []protocol.Manga `json:"items"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
					errs <- fmt.Errorf("%s: decode: %w", j.path, err)
					return
				}
				got := out.ID
				if len(out.Items) == 1 {
					got = out.Items[0].ID
				}
				if resp.StatusCode != http.StatusOK || got != j.want {
					errs <- fmt.Errorf("%s: got %d %q, want 200 %q", j.path, resp.StatusCode, got, j.want)
				}
			}(jobs[i%len(jobs)])
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// Stopping and restarting the catalog on the same address: the backend
// reports 503 while it is down and recovers by itself, without a restart.
func TestReviewBackendRecoversAfterCatalogRestart(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "catalog.db")
	serve := func(addr string) *grpc.Server {
		t.Helper()
		db, err := catalog.OpenDB(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if _, err := catalog.Seed(context.Background(), db, "../../../data/manga_seed.json"); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		gs := catalogrpc.NewGRPCServer(db)
		go gs.Serve(ln)
		t.Cleanup(gs.Stop)
		return gs
	}
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	probe.Close()

	gs := serve(addr)
	srv := newTestBackend(t, addr)
	if code, _ := getRaw(t, srv.URL+"/api/manga/one-piece"); code != http.StatusOK {
		t.Fatalf("catalog up: got %d, want 200", code)
	}
	gs.Stop()
	if code, _ := getRaw(t, srv.URL+"/api/manga/one-piece"); code != http.StatusServiceUnavailable {
		t.Fatalf("catalog down: got %d, want 503", code)
	}
	serve(addr)
	start := time.Now()
	for {
		code, _ := getRaw(t, srv.URL+"/api/manga/one-piece")
		if code == http.StatusOK {
			break
		}
		// Reconnect backoff is capped at 3 s in catalogclient.
		if time.Since(start) > 5*time.Second {
			t.Fatalf("backend still returns %d %v after the catalog came back", code, time.Since(start))
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("backend recovered %v after catalog restart", time.Since(start).Round(time.Millisecond))
}
