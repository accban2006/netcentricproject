// Command client runs the MangaHub terminal client.
package main

import (
	"log"
	"net"
	"net/url"
	"os"
	"strings"

	"mangahub/internal/config"
	"mangahub/internal/view/client"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Printf("client: config: %v", err)
		os.Exit(1)
	}
	app := client.New(cfg.ServerURL, onServerHost(cfg.ServerURL, cfg.TCPAddr), onServerHost(cfg.ServerURL, cfg.UDPAddr))
	// Arguments name a saved sign-in slot (start.sh passes one per ttyd tab URL);
	// with none, every start begins signed out.
	app.KeepSignIn(strings.Join(os.Args[1:], " "))
	if err := app.Run(); err != nil {
		log.Printf("client: %v", err)
		os.Exit(1)
	}
}

// onServerHost puts a port-only address (the TCP/UDP defaults) on the
// SERVER_URL host, so a client on another machine only needs SERVER_URL.
func onServerHost(serverURL, addr string) string {
	u, err := url.Parse(serverURL)
	if !strings.HasPrefix(addr, ":") || err != nil || u.Hostname() == "" {
		return addr
	}
	return net.JoinHostPort(u.Hostname(), addr[1:])
}
