package catalogrpc

import (
	"context"
	"mangahub/internal/model/catalog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mangahub/gen/catalogpb"
)

func countManga(t *testing.T, s *Server) int {
	t.Helper()
	var n int
	if err := s.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM manga`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A broken seed file must fail loudly and leave the catalog empty, so the
// next start (with a fixed file) seeds again instead of keeping half a catalog.
func TestReviewBrokenSeedLeavesCatalogEmpty(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"truncated JSON": `[{"id":"a","title":"A","author":"x","genres":["action"],"status":"ongoing","total_chapters":1,"description":"d"},`,
		"duplicate id": `[{"id":"a","title":"A","author":"x","genres":["action"],"status":"ongoing","total_chapters":1,"description":"d"},
		                  {"id":"a","title":"A2","author":"x","genres":["action"],"status":"ongoing","total_chapters":1,"description":"d"}]`,
		"negative chapters": `[{"id":"a","title":"A","author":"x","genres":["action"],"status":"ongoing","total_chapters":1,"description":"d"},
		                       {"id":"b","title":"B","author":"x","genres":["action"],"status":"ongoing","total_chapters":-5,"description":"d"}]`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			seed := filepath.Join(dir, strings.ReplaceAll(name, " ", "_")+".json")
			if err := os.WriteFile(seed, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			db, err := catalog.OpenDB(filepath.Join(t.TempDir(), "catalog.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			n, err := catalog.Seed(context.Background(), db, seed)
			if err == nil {
				t.Fatalf("Seed = %d, nil; want an error", n)
			}
			if got := countManga(t, &Server{db: db}); got != 0 {
				t.Fatalf("after failed seed the table has %d rows, want 0 (no partial import)", got)
			}
		})
	}
}

// Inputs a user can type into the search box must never be treated as SQL
// or as wildcards, and must never break the table.
func TestReviewSearchHostileAndBoundaryQueries(t *testing.T) {
	client := startCatalog(t)
	ctx := context.Background()
	for _, q := range []string{"'; DROP TABLE manga;--", `" OR 1=1 --`, "_", "\\", "進撃の巨人", "🙂"} {
		resp, err := client.SearchManga(ctx, &catalogpb.SearchMangaRequest{Query: q})
		if err != nil {
			t.Fatalf("SearchManga(%q): %v", q, err)
		}
		if len(resp.GetManga()) != 0 {
			t.Errorf("SearchManga(%q) returned %d rows, want 0", q, len(resp.GetManga()))
		}
	}
	// Exactly maxQueryLen is still accepted.
	if _, err := client.SearchManga(ctx, &catalogpb.SearchMangaRequest{Query: strings.Repeat("a", maxQueryLen)}); err != nil {
		t.Errorf("query of exactly %d chars: %v, want OK", maxQueryLen, err)
	}
	// The table survived the injection attempts.
	all, err := client.SearchManga(ctx, &catalogpb.SearchMangaRequest{})
	if err != nil || len(all.GetManga()) < 30 {
		t.Fatalf("whole catalog after hostile queries: %d rows, %v", len(all.GetManga()), err)
	}
	for _, id := range []string{"' OR '1'='1", "one-piece/../naruto", "ONE-PIECE", " one-piece"} {
		if _, err := client.GetManga(ctx, &catalogpb.GetMangaRequest{Id: id}); status.Code(err) != codes.NotFound {
			t.Errorf("GetManga(%q): got %v, want NotFound", id, err)
		}
	}
}

// Many concurrent RPCs share the single SQLite connection; run with -race.
func TestReviewConcurrentRPCs(t *testing.T) {
	client := startCatalog(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				resp, err := client.SearchManga(ctx, &catalogpb.SearchMangaRequest{Query: "piece"})
				if err != nil || len(resp.GetManga()) != 1 {
					errs <- status.Errorf(codes.Unknown, "search %d: %d rows, %v", i, len(resp.GetManga()), err)
				}
				return
			}
			m, err := client.GetManga(ctx, &catalogpb.GetMangaRequest{Id: "naruto"})
			if err != nil || m.GetTitle() != "Naruto" {
				errs <- status.Errorf(codes.Unknown, "get %d: %v, %v", i, m, err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
