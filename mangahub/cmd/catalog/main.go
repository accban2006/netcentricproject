// Command catalog runs the Manga Catalog gRPC service.
package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mangahub/internal/config"
	"mangahub/internal/controller/catalogrpc"
	"mangahub/internal/model/catalog"
)

const shutdownTimeout = 5 * time.Second

func main() {
	if err := run(); err != nil {
		log.Printf("catalog: %v", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	db, err := catalog.OpenDB(cfg.CatalogDB)
	if err != nil {
		return err
	}
	defer func() {
		if err := db.Close(); err != nil {
			log.Printf("catalog: close db: %v", err)
		}
	}()

	n, err := catalog.Seed(context.Background(), db, cfg.CatalogSeed)
	if err != nil {
		return fmt.Errorf("seed catalog: %w", err)
	}
	if n > 0 {
		log.Printf("catalog: imported %d manga from %s", n, cfg.CatalogSeed)
	}

	ln, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		return fmt.Errorf("grpc listen on %s: %w", cfg.GRPCAddr, err)
	}
	gs := catalogrpc.NewGRPCServer(db)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() { serveErr <- gs.Serve(ln) }()
	log.Printf("catalog: gRPC listening on %s (db %s)", ln.Addr(), cfg.CatalogDB)

	var runErr error
	select {
	case <-ctx.Done():
		log.Printf("catalog: shutting down")
	case runErr = <-serveErr:
		runErr = fmt.Errorf("grpc serve: %w", runErr)
	}

	stopped := make(chan struct{})
	go func() { gs.GracefulStop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(shutdownTimeout):
		log.Printf("catalog: graceful stop timed out, forcing stop")
		gs.Stop()
		<-stopped
	}
	return runErr
}
