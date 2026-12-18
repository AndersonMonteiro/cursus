// Command api serves the Cursus HTTP API.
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

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/auth"
	"github.com/AndersonMonteiro/cursus/internal/binding"
	"github.com/AndersonMonteiro/cursus/internal/config"
	"github.com/AndersonMonteiro/cursus/internal/health"
	"github.com/AndersonMonteiro/cursus/internal/postgres"
	"github.com/AndersonMonteiro/cursus/internal/registry"
	runs "github.com/AndersonMonteiro/cursus/internal/run"
	"github.com/AndersonMonteiro/cursus/internal/spec"
	"github.com/AndersonMonteiro/cursus/internal/temporal"
)

const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 15 * time.Second
	// Counted from the end of the request headers, so it covers the reading
	// of the body and the handler as well as the writing of the answer.
	writeTimeout    = 30 * time.Second
	idleTimeout     = 120 * time.Second
	shutdownTimeout = 10 * time.Second
)

type timeouts struct {
	readHeader, read, write, idle time.Duration
}

func newServer(addr string, handler http.Handler, t timeouts) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: t.readHeader,
		ReadTimeout:       t.read,
		WriteTimeout:      t.write,
		IdleTimeout:       t.idle,
	}
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "api:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadAPI(os.Getenv)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel})).
		With("service", "api")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := postgres.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	temporalClient, err := temporal.NewClient(cfg.TemporalAddress, cfg.TemporalNamespace, logger)
	if err != nil {
		return err
	}
	defer temporalClient.Close()

	// Replacing the issuer means constructing another auth.Verifier here.
	verifier, err := auth.NewHS256Verifier(cfg.TokenSigningKey, time.Now)
	if err != nil {
		return fmt.Errorf("%s: %w", config.EnvTokenSigningKey, err)
	}

	auditStore := audit.NewStore(time.Now)
	reg := registry.New(pool, auditStore, spec.NewValidator(), time.Now, logger)
	bindings := binding.New(pool, auditStore, time.Now, logger)
	runAPI := runs.NewAPI(runs.New(pool, auditStore, time.Now, logger),
		temporal.NewStarter(temporalClient, cfg.TemporalTaskQueue), runs.DefaultStartTimeout)
	handler := routes(logger, verifier, health.Readiness(logger, cfg.ReadinessTimeout,
		postgres.NewChecker(pool),
		temporal.NewChecker(temporalClient),
	), reg, bindings, runAPI)

	server := newServer(cfg.Addr, handler, timeouts{
		readHeader: readHeaderTimeout,
		read:       readTimeout,
		write:      writeTimeout,
		idle:       idleTimeout,
	})
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.ListenAndServe() }()
	logger.Info("listening", "addr", cfg.Addr)

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}

	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// routes mounts the health endpoints in the open and everything else behind
// authentication. API endpoints are registered on the inner mux, so a new
// route is authenticated unless it is deliberately added to the outer one.
func routes(logger *slog.Logger, verifier auth.Verifier, readiness http.Handler, reg *registry.Registry, bindings *binding.Store, runAPI *runs.API) http.Handler {
	authenticated := http.NewServeMux()
	reg.Routes(authenticated)
	bindings.Routes(authenticated)
	runAPI.Routes(authenticated)
	// The catch-all also takes the place of the mux's 405: a known path with
	// another method answers this 404.
	authenticated.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		apierror.Write(w, http.StatusNotFound, apierror.CodeNotFound, "no such path")
	})

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.Liveness())
	mux.Handle("GET /readyz", readiness)
	mux.Handle("/", auth.Authenticate(verifier, logger)(authenticated))
	return mux
}
