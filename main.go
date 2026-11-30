// Command freeagent-mcp is an MCP server for one person's FreeAgent account.
//
// Usage:
//
//	freeagent-mcp login        # one-time browser login to FreeAgent, saves a token
//	freeagent-mcp              # MCP over stdio (Claude Code / Desktop)
//	freeagent-mcp serve-http   # MCP over HTTPS-behind-a-proxy, for a Claude custom connector
//	freeagent-mcp health       # container health check
package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	if cmd == "health" {
		return runHealth()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	// Optionally send FreeAgent traffic via a relay (e.g. Caddy), so the server
	// itself needs no internet access. Resource URLs stay canonical.
	httpCtx := context.Background()
	if up := os.Getenv("FREEAGENT_UPSTREAM"); up != "" {
		u, err := url.Parse(up)
		if err != nil || u.Host == "" {
			return fmt.Errorf("bad FREEAGENT_UPSTREAM %q", up)
		}
		base, _ := url.Parse(cfg.BaseURL())
		hc := &http.Client{Transport: &upstreamTransport{canonicalHost: base.Host, upstream: u, base: http.DefaultTransport}}
		httpCtx = context.WithValue(httpCtx, oauth2.HTTPClient, hc)
		ctx = context.WithValue(ctx, oauth2.HTTPClient, hc)
	}

	switch cmd {
	case "login":
		return runLogin(ctx, cfg)
	case "", "serve", "serve-http":
	default:
		return fmt.Errorf("unknown command %q (use login, serve, serve-http or health)", cmd)
	}

	ts := newTokenSource(httpCtx, cfg)
	client := &Client{
		BaseURL: cfg.BaseURL(),
		HTTP:    oauth2.NewClient(httpCtx, ts),
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "freeagent", Version: "0.2.0"}, nil)
	registerTools(server, client)
	registerWriteTools(server, client)

	if cmd == "serve-http" {
		return runRemote(ctx, cfg, server)
	}
	return server.Run(ctx, &mcp.StdioTransport{})
}
