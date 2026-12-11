// Package config holds every address, path and timeout of the three MangaHub
// programs. Values come from environment variables, then ./.env, then local defaults.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"
)

type Config struct {
	HTTPAddr       string        // HTTP_ADDR: Gin REST (and later WebSocket) listener
	TCPAddr        string        // TCP_ADDR: progress sync listener
	UDPAddr        string        // UDP_ADDR: chapter notification listener
	GRPCAddr       string        // GRPC_ADDR: catalog service listener
	CatalogAddr    string        // CATALOG_ADDR: where the server dials the catalog
	ServerDB       string        // SERVER_DB: server SQLite file
	ChatDB         string        // CHAT_DB: SQLite file holding the chat history
	CatalogDB      string        // CATALOG_DB: catalog SQLite file
	CatalogSeed    string        // CATALOG_SEED: JSON imported into an empty catalog.db
	CatalogTimeout time.Duration // CATALOG_TIMEOUT: deadline for each server -> catalog call
	TCPAuthTimeout time.Duration // TCP_AUTH_TIMEOUT: time a TCP client has to send its auth line
	ServerURL      string        // SERVER_URL: base URL the client calls
	JWTSecret      string        // JWT_SECRET: HMAC key for login tokens; empty means the server picks a random one
	AdminToken     string        // ADMIN_TOKEN: X-Admin-Token value for /api/admin; empty disables those routes
	TokenTTL       time.Duration // TOKEN_TTL: lifetime of a login token
}

// Load reads the environment, filling unset variables from ./.env (if the file
// exists). An unset or empty variable uses its default; a value that cannot be
// parsed is an error rather than a silent default.
func Load() (Config, error) {
	if err := loadDotEnv(".env"); err != nil {
		return Config{}, err
	}
	cfg := Config{
		HTTPAddr:    env("HTTP_ADDR", ":8080"),
		TCPAddr:     env("TCP_ADDR", ":9090"),
		UDPAddr:     env("UDP_ADDR", ":9091"),
		GRPCAddr:    env("GRPC_ADDR", "127.0.0.1:9092"), // loopback: UpdateChapters has no auth, only the server may call it
		CatalogAddr: env("CATALOG_ADDR", "127.0.0.1:9092"),
		ServerDB:    env("SERVER_DB", "backend.db"),
		ChatDB:      env("CHAT_DB", "chat.db"),
		CatalogDB:   env("CATALOG_DB", "catalog.db"),
		CatalogSeed: env("CATALOG_SEED", "data/manga_seed.json"),
		ServerURL:   env("SERVER_URL", "http://127.0.0.1:8080"),
		JWTSecret:   os.Getenv("JWT_SECRET"),
		AdminToken:  os.Getenv("ADMIN_TOKEN"),
	}
	for _, d := range []struct {
		key, def string
		dst      *time.Duration
	}{
		{"CATALOG_TIMEOUT", "2s", &cfg.CatalogTimeout},
		{"TCP_AUTH_TIMEOUT", "5s", &cfg.TCPAuthTimeout},
		{"TOKEN_TTL", "24h", &cfg.TokenTTL},
	} {
		v, err := time.ParseDuration(env(d.key, d.def))
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", d.key, err)
		}
		if v <= 0 {
			return Config{}, fmt.Errorf("%s: must be positive, got %s", d.key, v)
		}
		*d.dst = v
	}
	return cfg, nil
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// loadDotEnv copies KEY=VALUE lines of path into the process environment.
// Variables already set in the environment win, so a shell or script can still
// override one value. A missing file is not an error.
func loadDotEnv(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return fmt.Errorf("%s:%d: want KEY=VALUE, got %q", path, n, line)
		}
		if _, set := os.LookupEnv(key); set {
			continue
		}
		if err := os.Setenv(key, strings.TrimSpace(val)); err != nil {
			return fmt.Errorf("%s:%d: %w", path, n, err)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}
