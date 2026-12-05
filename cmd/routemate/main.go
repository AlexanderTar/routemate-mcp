// Command routemate is the RouteMate London journey server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/hosted"
	"github.com/AlexanderTar/routemate-mcp/internal/mcpserver"
	"github.com/AlexanderTar/routemate-mcp/internal/plan"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// apiKeyEnv holds the local user's own backend key.
const apiKeyEnv = "TFL_APP_KEY"

// stripeKeyEnv holds the hosted server's Stripe secret key.
const stripeKeyEnv = "ROUTEMATE_STRIPE_SECRET_KEY"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "routemate: "+err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "admin" {
		// Deleting an account from here cancels its subscription too.
		return hosted.RunAdmin(ctx, args[1:], os.Stdout, hosted.Options{
			Stripe: hosted.StripeConfig{SecretKey: os.Getenv(stripeKeyEnv)},
		})
	}
	if len(args) == 0 || args[0] != "serve" {
		return fmt.Errorf("usage: routemate serve (--stdio|--http|--hosted) | routemate admin COMMAND")
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	stdio := fs.Bool("stdio", false, "serve over stdio")
	httpMode := fs.Bool("http", false, "serve over streamable HTTP")
	hostedMode := fs.Bool("hosted", false, "serve hosted mode with sign-in and billing")
	addr := fs.String("addr", "127.0.0.1:8080", "listen address for --http")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	modes := 0
	for _, m := range []bool{*stdio, *httpMode, *hostedMode} {
		if m {
			modes++
		}
	}
	if modes != 1 {
		return fmt.Errorf("serve needs exactly one of --stdio, --http or --hosted")
	}
	if *hostedMode {
		// SetupLogging installs the redacted JSON logger as the slog
		// default that every handler logs through; runHosted relies on
		// that default rather than setting its own.
		return runHosted(ctx, hosted.SetupLogging(os.Stderr))
	}
	server, err := localServer()
	if err != nil {
		return err
	}
	if *stdio {
		if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
			return err
		}
		return nil
	}
	return serveHTTP(ctx, *addr, server)
}

// localServer builds the server on the user's own backend key.
func localServer() (*mcp.Server, error) {
	apiKey := os.Getenv(apiKeyEnv)
	if apiKey == "" {
		return nil, fmt.Errorf("set %s to your own open data API key", apiKeyEnv)
	}
	tokenKey, err := plan.TokenKey()
	if err != nil {
		return nil, err
	}
	client := tfl.New(apiKey, tfl.WithHTTPClient(&http.Client{Timeout: 30 * time.Second}))
	return mcpserver.New(mcpserver.Config{Client: client, TokenKey: tokenKey}), nil
}

// serveHTTP serves /mcp until ctx ends. Cross-origin browser requests are
// refused: the local endpoint has no sign-in.
func serveHTTP(ctx context.Context, addr string, server *mcp.Server) error {
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.NewCrossOriginProtection().Handler(mcpserver.Handler(server)))
	httpServer := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	stop := context.AfterFunc(ctx, func() {
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdown)
	})
	defer stop()
	fmt.Fprintf(os.Stderr, "routemate: serving MCP on http://%s/mcp\n", addr)
	if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
