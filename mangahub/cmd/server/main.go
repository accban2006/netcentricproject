// Command server runs the Gin HTTP API and WebSocket chat plus the TCP and UDP listeners.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mangahub/internal/config"
	"mangahub/internal/controller/auth"
	"mangahub/internal/controller/httpapi"
	"mangahub/internal/controller/tcphub"
	"mangahub/internal/controller/udpnotify"
	"mangahub/internal/controller/wshub"
	"mangahub/internal/model/catalogclient"
	"mangahub/internal/model/chatlog"
	"mangahub/internal/model/store"
)

const (
	shutdownTimeout = 5 * time.Second
	minSecretLen    = 16
)

func main() {
	if err := run(); err != nil {
		log.Printf("server: %v", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	secret := cfg.JWTSecret
	switch {
	case secret == "":
		secret = rand.Text()
		log.Printf("server: JWT_SECRET not set; using a random secret, tokens become invalid when the server restarts")
	case len(secret) < minSecretLen:
		return fmt.Errorf("config: JWT_SECRET must be at least %d characters", minSecretLen)
	}
	switch {
	case cfg.AdminToken == "":
		log.Printf("server: ADMIN_TOKEN not set; POST /api/admin/manga/:id/release answers 403")
	case len(cfg.AdminToken) < minSecretLen:
		return fmt.Errorf("config: ADMIN_TOKEN must be at least %d characters", minSecretLen)
	}

	st, err := store.Open(cfg.ServerDB)
	if err != nil {
		return err
	}
	defer logClose("db", st.Close)
	tokens := auth.NewTokens(secret, cfg.TokenTTL, st.UserExists)

	history, err := chatlog.Open(cfg.ChatDB)
	if err != nil {
		return err
	}
	defer logClose("chat db", history.Close)

	cat, err := catalogclient.New(cfg.CatalogAddr, cfg.CatalogTimeout)
	if err != nil {
		return err
	}
	defer logClose("catalog client", cat.Close)

	// Bind everything before serving so a busy port fails fast with exit code 1.
	httpLn, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("http listen on %s: %w", cfg.HTTPAddr, err)
	}
	tcpLn, err := net.Listen("tcp", cfg.TCPAddr)
	if err != nil {
		logClose("http listener", httpLn.Close)
		return fmt.Errorf("tcp listen on %s: %w", cfg.TCPAddr, err)
	}
	udpConn, err := listenUDP(cfg.UDPAddr)
	if err != nil {
		logClose("http listener", httpLn.Close)
		logClose("tcp listener", tcpLn.Close)
		return err
	}
	hub := tcphub.New(tokens, cfg.TCPAuthTimeout)
	notifier := udpnotify.New(udpConn, tokens)
	chat := wshub.New(history)
	return serve(cfg, httpapi.NewRouter(cat, st, tokens, hub, notifier, chat, cfg.AdminToken), hub, notifier, chat, httpLn, tcpLn, udpConn)
}

func listenUDP(addr string) (*net.UDPConn, error) {
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("udp address %s: %w", addr, err)
	}
	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return nil, fmt.Errorf("udp listen on %s: %w", addr, err)
	}
	return conn, nil
}

// serve runs the three listeners until Ctrl+C/SIGTERM or until one fails,
// then stops all of them and waits for their goroutines to return.
func serve(cfg config.Config, handler http.Handler, hub *tcphub.Hub, notifier *udpnotify.Server, chat *wshub.Hub, httpLn, tcpLn net.Listener, udpConn *net.UDPConn) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	errs := make(chan error, 3)
	go func() {
		if err := srv.Serve(httpLn); !errors.Is(err, http.ErrServerClosed) {
			errs <- fmt.Errorf("http serve: %w", err)
			return
		}
		errs <- nil
	}()
	go func() { errs <- hub.Serve(tcpLn) }()
	go func() { errs <- notifier.Serve() }()
	log.Printf("server: HTTP+WS %s, TCP %s, UDP %s, catalog at %s (db %s, chat db %s)",
		httpLn.Addr(), tcpLn.Addr(), udpConn.LocalAddr(), cfg.CatalogAddr, cfg.ServerDB, cfg.ChatDB)

	running := 3
	var runErr error
	select {
	case <-ctx.Done():
		log.Printf("server: shutting down")
	case runErr = <-errs:
		running--
		if runErr == nil {
			runErr = errors.New("a listener stopped unexpectedly")
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("server: http shutdown: %v", err)
		logClose("http server", srv.Close)
	}
	chat.Close() // Shutdown does not close upgraded WebSocket connections
	logClose("tcp listener", tcpLn.Close)
	logClose("udp listener", udpConn.Close)
	for ; running > 0; running-- {
		if err := <-errs; err != nil {
			log.Printf("server: %v", err)
		}
	}
	return runErr
}

func logClose(what string, closeFn func() error) {
	if err := closeFn(); err != nil && !errors.Is(err, net.ErrClosed) {
		log.Printf("server: close %s: %v", what, err)
	}
}
