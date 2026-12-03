package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	for _, k := range []string{"HTTP_ADDR", "TCP_ADDR", "UDP_ADDR", "GRPC_ADDR", "CATALOG_ADDR",
		"SERVER_DB", "CHAT_DB", "CATALOG_DB", "CATALOG_SEED", "CATALOG_TIMEOUT", "TCP_AUTH_TIMEOUT", "SERVER_URL", "JWT_SECRET", "ADMIN_TOKEN", "TOKEN_TTL"} {
		t.Setenv(k, "")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Config{
		HTTPAddr: ":8080", TCPAddr: ":9090", UDPAddr: ":9091", GRPCAddr: "127.0.0.1:9092",
		CatalogAddr: "127.0.0.1:9092", ServerDB: "backend.db", ChatDB: "chat.db", CatalogDB: "catalog.db",
		CatalogSeed:    "data/manga_seed.json",
		CatalogTimeout: 2 * time.Second, ServerURL: "http://127.0.0.1:8080",
		TCPAuthTimeout: 5 * time.Second, TokenTTL: 24 * time.Hour,
	}
	if cfg != want {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
}

func TestLoadOverride(t *testing.T) {
	t.Setenv("TCP_ADDR", "127.0.0.1:19090")
	t.Setenv("CATALOG_TIMEOUT", "750ms")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TCPAddr != "127.0.0.1:19090" || cfg.CatalogTimeout != 750*time.Millisecond {
		t.Fatalf("override ignored: %+v", cfg)
	}
}

func TestLoadRejectsBadDurations(t *testing.T) {
	for _, key := range []string{"CATALOG_TIMEOUT", "TCP_AUTH_TIMEOUT", "TOKEN_TTL"} {
		for _, v := range []string{"two seconds", "0s", "-1s"} {
			t.Run(key+"="+v, func(t *testing.T) {
				t.Setenv(key, v)
				if _, err := Load(); err == nil {
					t.Errorf("%s=%q: expected error", key, v)
				}
			})
		}
	}
}

func TestLoadDotEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("# comment\n\nMH_TEST_A = from-file\nMH_TEST_B=from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Unsetenv("MH_TEST_A")
	t.Cleanup(func() { os.Unsetenv("MH_TEST_A") })
	t.Setenv("MH_TEST_B", "from-env")
	if err := loadDotEnv(path); err != nil {
		t.Fatalf("loadDotEnv: %v", err)
	}
	if a, b := os.Getenv("MH_TEST_A"), os.Getenv("MH_TEST_B"); a != "from-file" || b != "from-env" {
		t.Fatalf("A=%q (want from-file), B=%q (want from-env: environment wins)", a, b)
	}
	if err := loadDotEnv(filepath.Join(t.TempDir(), "missing")); err != nil {
		t.Fatalf("missing file should be ignored: %v", err)
	}
	if err := os.WriteFile(path, []byte("NOEQUALS\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := loadDotEnv(path); err == nil {
		t.Fatal("malformed line: expected error")
	}
}
