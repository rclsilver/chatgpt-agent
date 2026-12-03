// Command chatgpt-agent is the backend of the chatgpt-agent Firefox extension.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rclsilver/chatgpt-agent/internal/api"
	"github.com/rclsilver/chatgpt-agent/internal/auth"
	"github.com/rclsilver/chatgpt-agent/internal/config"
	"github.com/rclsilver/chatgpt-agent/internal/events"
	"github.com/rclsilver/chatgpt-agent/internal/immich"
	"github.com/rclsilver/chatgpt-agent/internal/store"
	"github.com/rclsilver/chatgpt-agent/internal/upload"
)

// Phone uploads allowed per client IP and window.
const (
	uploadRateLimit  = 30
	uploadRateWindow = 10 * time.Minute
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: chatgpt-agent serve")
		os.Exit(2)
	}
	if err := serve(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func serve() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()

	discoveryCtx, cancelDiscovery := context.WithTimeout(ctx, 30*time.Second)
	verifier, err := auth.New(discoveryCtx, cfg.OIDCIssuer, cfg.OIDCClientID, cfg.OIDCAllowedUsers)
	cancelDiscovery()
	if err != nil {
		return err
	}

	hub := events.NewHub(st, cfg.CartMax)
	// Upload tokens live in memory only: a restart invalidates the QR codes
	// currently shown.
	tokens := upload.NewTokens(cfg.UploadTTL, time.Now)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	mux.Handle("/api/", api.New(api.Deps{
		Store:  st,
		Immich: immich.New(cfg.ImmichURL, cfg.ImmichAPIKey, immichHTTPClient()),
		Auth:   verifier.Middleware,
		Events: hub,
		Tokens: tokens,
		Cfg:    cfg,
	}))

	// Public phone upload page: protected by its token, not by Keycloak.
	mux.Handle("/u/", upload.NewHandler(tokens, st, hub, cfg.CartMax,
		upload.NewLimiter(uploadRateLimit, uploadRateWindow, time.Now)))

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: it would cut big downloads; /api/events also bounds
		// each of its writes itself.
	}

	// Shutdown waits for idle connections: end the SSE streams first.
	srv.RegisterOnShutdown(hub.Close)

	errc := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", cfg.Listen)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
		close(errc)
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// immichHTTPClient has no overall Client.Timeout, which would also cut long
// downloads of big originals: Immich must start answering within 30 s, JSON
// calls are bounded by a per-request context in the api package, and streams
// end when the browser goes away.
func immichHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: tr}
}
