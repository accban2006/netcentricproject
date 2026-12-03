package catalogrpc

import (
	"context"
	"mangahub/internal/model/catalog"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"mangahub/gen/catalogpb"
)

func TestMangaSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.db")
	ctx := context.Background()

	db, err := catalog.OpenDB(path)
	if err != nil {
		t.Fatalf("OpenDB: %v", err)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO manga (id, title, author, genres, status, total_chapters, description)
		VALUES ('one-piece', 'One Piece', 'Eiichiro Oda', 'action,adventure', 'ongoing', 1100, 'Pirates')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db, err = catalog.OpenDB(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db.Close()
	var total int
	if err := db.QueryRowContext(ctx, `SELECT total_chapters FROM manga WHERE id = 'one-piece'`).Scan(&total); err != nil {
		t.Fatalf("query after reopen: %v", err)
	}
	if total != 1100 {
		t.Fatalf("total_chapters = %d, want 1100", total)
	}
}

func TestSchemaRejectsNegativeChapters(t *testing.T) {
	db, err := catalog.OpenDB(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatalf("OpenDB: %v", err)
	}
	defer db.Close()
	_, err = db.ExecContext(context.Background(), `INSERT INTO manga (id, title, author, status, total_chapters)
		VALUES ('bad', 'Bad', 'Nobody', 'ongoing', -1)`)
	if err == nil {
		t.Fatal("insert with total_chapters = -1 succeeded, want CHECK error")
	}
}

func TestSchemaHasMinimumFields(t *testing.T) {
	db, err := catalog.OpenDB(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatalf("OpenDB: %v", err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM pragma_table_info('manga')`)
	if err != nil {
		t.Fatalf("table_info: %v", err)
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan: %v", err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	// PDF p.5, section 5: minimum fields of manga.
	for _, f := range []string{"id", "title", "author", "genres", "status", "total_chapters", "description"} {
		if !cols[f] {
			t.Errorf("manga has no column %q (has %v)", f, cols)
		}
	}
}

func TestUpdateChaptersTreatsIDAsData(t *testing.T) {
	db, err := catalog.OpenDB(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatalf("OpenDB: %v", err)
	}
	defer db.Close()
	ctx := context.Background()
	_, err = db.ExecContext(ctx, `INSERT INTO manga (id, title, author, status, total_chapters)
		VALUES ('a', 'A', 'X', 'ongoing', 10), ('b', 'B', 'Y', 'ongoing', 20)`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	srv := &Server{db: db}
	// Spliced into SQL, this ID would match every row and raise both counts.
	_, err = srv.UpdateChapters(ctx, &catalogpb.UpdateChaptersRequest{Id: `a' OR '1'='1`, TotalChapters: 99})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("UpdateChapters hostile id: code %v (%v), want NotFound", status.Code(err), err)
	}
	var sum int
	if err := db.QueryRowContext(ctx, `SELECT SUM(total_chapters) FROM manga`).Scan(&sum); err != nil {
		t.Fatalf("sum: %v", err)
	}
	if sum != 30 {
		t.Fatalf("total_chapters sum = %d after hostile update, want 30 (unchanged)", sum)
	}
}

const seedPath = "../../../data/manga_seed.json"

func TestSeedFileMeetsMinimums(t *testing.T) {
	db, err := catalog.OpenDB(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	n, err := catalog.Seed(context.Background(), db, seedPath)
	if err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if n < 30 {
		t.Fatalf("seeded %d manga, want >= 30", n)
	}
	resp, err := (&Server{db: db}).SearchManga(context.Background(), &catalogpb.SearchMangaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	genres := map[string]bool{}
	for _, m := range resp.GetManga() {
		for _, g := range m.GetGenres() {
			genres[g] = true
		}
	}
	if len(resp.GetManga()) != n || len(genres) < 4 {
		t.Fatalf("catalog has %d manga and %d genres, want %d and >= 4", len(resp.GetManga()), len(genres), n)
	}
}

func TestSeedOnlyWhenEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.db")
	ctx := context.Background()
	db, err := catalog.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Seed(ctx, db, seedPath); err != nil {
		t.Fatal(err)
	}
	// A chapter count changed after seeding must survive a restart.
	if _, err := db.ExecContext(ctx, `UPDATE manga SET total_chapters = 1234 WHERE id = 'one-piece'`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	db, err = catalog.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The file is not even read when rows exist, so a missing file is fine.
	if n, err := catalog.Seed(ctx, db, filepath.Join(t.TempDir(), "missing.json")); err != nil || n != 0 {
		t.Fatalf("second Seed = %d, %v; want 0, nil", n, err)
	}
	m, err := (&Server{db: db}).GetManga(ctx, &catalogpb.GetMangaRequest{Id: "one-piece"})
	if err != nil || m.GetTotalChapters() != 1234 {
		t.Fatalf("after restart: %v, %v; want total_chapters 1234", m, err)
	}
}

func TestSeedEmptyCatalogWithoutFileFails(t *testing.T) {
	db, err := catalog.OpenDB(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := catalog.Seed(context.Background(), db, filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("Seed with an empty table and no file succeeded, want error")
	}
}

// startCatalog serves a seeded catalog over real gRPC on a loopback port.
func startCatalog(t *testing.T) catalogpb.CatalogServiceClient {
	t.Helper()
	db, err := catalog.OpenDB(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := catalog.Seed(context.Background(), db, seedPath); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := NewGRPCServer(db)
	go gs.Serve(ln)
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return catalogpb.NewCatalogServiceClient(conn)
}

func TestSearchMangaOverGRPC(t *testing.T) {
	client := startCatalog(t)
	ctx := context.Background()
	cases := []struct {
		query string
		want  []string // ids, in title order
	}{
		{"piece", []string{"one-piece"}},
		{"  NARUTO ", []string{"naruto"}}, // case and surrounding spaces ignored
		{"chainsaw", []string{"chainsaw-man"}},
		{"oda", []string{"one-piece"}},                                    // author
		{"Eiichiro Oda", []string{"one-piece"}},                           // full author name
		{"Ch", []string{"bleach", "chainsaw-man", "fullmetal-alchemist"}}, // fragment: titles only, not "Haruichi"
		{"comed", nil}, // genre fragment does not match
		{"sci-fi", []string{"akira", "dr-stone", "ghost-in-the-shell", "pluto"}},
		{"Sports", []string{"blue-lock", "haikyu", "slam-dunk"}}, // genre
		{"ongoing", []string{"berserk", "blue-lock", "chainsaw-man", "frieren", "hunter-x-hunter", "made-in-abyss",
			"nana", "one-piece", "spy-x-family", "vagabond", "yotsuba"}}, // status
		{"V", []string{"kaguya-sama", "vagabond"}}, // one letter: titles only, not "adventure" genres
		{"no such manga", nil},
		{"%", nil}, // matched literally, not as a LIKE wildcard
	}
	for _, tc := range cases {
		resp, err := client.SearchManga(ctx, &catalogpb.SearchMangaRequest{Query: tc.query})
		if err != nil {
			t.Fatalf("SearchManga(%q): %v", tc.query, err)
		}
		var got []string
		for _, m := range resp.GetManga() {
			got = append(got, m.GetId())
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("SearchManga(%q) = %v, want %v", tc.query, got, tc.want)
		}
	}
	_, err := client.SearchManga(ctx, &catalogpb.SearchMangaRequest{Query: strings.Repeat("a", maxQueryLen+1)})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("long query: got %v, want InvalidArgument", err)
	}
}

func TestGetMangaOverGRPC(t *testing.T) {
	client := startCatalog(t)
	ctx := context.Background()
	m, err := client.GetManga(ctx, &catalogpb.GetMangaRequest{Id: "one-piece"})
	if err != nil {
		t.Fatalf("GetManga: %v", err)
	}
	if m.GetTitle() != "One Piece" || m.GetAuthor() != "Eiichiro Oda" || m.GetTotalChapters() != 1100 ||
		m.GetStatus() != "ongoing" || m.GetDescription() == "" || strings.Join(m.GetGenres(), ",") != "action,adventure,comedy" {
		t.Fatalf("GetManga(one-piece) = %v", m)
	}
	for id, want := range map[string]codes.Code{"does-not-exist": codes.NotFound, "": codes.InvalidArgument} {
		if _, err := client.GetManga(ctx, &catalogpb.GetMangaRequest{Id: id}); status.Code(err) != want {
			t.Errorf("GetManga(%q): got %v, want %s", id, err, want)
		}
	}
}

func TestUpdateChaptersOverGRPC(t *testing.T) {
	client := startCatalog(t)
	ctx := context.Background()
	m, err := client.UpdateChapters(ctx, &catalogpb.UpdateChaptersRequest{Id: "one-piece", TotalChapters: 1101})
	if err != nil {
		t.Fatalf("UpdateChapters: %v", err)
	}
	if m.GetTotalChapters() != 1101 || m.GetTitle() != "One Piece" {
		t.Fatalf("UpdateChapters returned %v, want One Piece with 1101 chapters", m)
	}
	if got, err := client.GetManga(ctx, &catalogpb.GetMangaRequest{Id: "one-piece"}); err != nil || got.GetTotalChapters() != 1101 {
		t.Fatalf("GetManga after update = %v, %v; want 1101 chapters stored", got, err)
	}

	cases := []struct {
		id    string
		total int32
		want  codes.Code
	}{
		{"one-piece", 1101, codes.InvalidArgument}, // same count is not a release
		{"one-piece", 1000, codes.InvalidArgument}, // chapter counts never decrease
		{"one-piece", -1, codes.InvalidArgument},
		{"", 5, codes.InvalidArgument},
		{"does-not-exist", 5, codes.NotFound},
	}
	for _, tc := range cases {
		_, err := client.UpdateChapters(ctx, &catalogpb.UpdateChaptersRequest{Id: tc.id, TotalChapters: tc.total})
		if status.Code(err) != tc.want {
			t.Errorf("UpdateChapters(%q, %d): got %v, want %s", tc.id, tc.total, err, tc.want)
		}
	}
	if got, _ := client.GetManga(ctx, &catalogpb.GetMangaRequest{Id: "one-piece"}); got.GetTotalChapters() != 1101 {
		t.Fatalf("rejected updates changed total_chapters to %d", got.GetTotalChapters())
	}
}
