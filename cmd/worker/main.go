// Command worker hosts the Temporal workers that execute agent runs.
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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/binding"
	"github.com/AndersonMonteiro/cursus/internal/config"
	"github.com/AndersonMonteiro/cursus/internal/guardrail"
	"github.com/AndersonMonteiro/cursus/internal/health"
	"github.com/AndersonMonteiro/cursus/internal/model"
	"github.com/AndersonMonteiro/cursus/internal/model/fake"
	"github.com/AndersonMonteiro/cursus/internal/postgres"
	runs "github.com/AndersonMonteiro/cursus/internal/run"
	"github.com/AndersonMonteiro/cursus/internal/temporal"
	"github.com/AndersonMonteiro/cursus/internal/temporal/runtime"
	"github.com/AndersonMonteiro/cursus/internal/tool"
)

// fakeProvider is the name the scripted provider is registered under, which
// is the one the specs of the examples state.
const fakeProvider = "example"

const (
	readHeaderTimeout = 5 * time.Second
	shutdownTimeout   = 10 * time.Second
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "worker:", err)
		os.Exit(1)
	}
}

// run connects to the dependencies, starts the worker of runs, and serves
// the health endpoints.
func run() error {
	cfg, err := config.LoadWorker(os.Getenv)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel})).
		With("service", "worker")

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

	loop, err := newLoop(cfg, pool, logger)
	if err != nil {
		return err
	}
	worker := runtime.NewWorker(temporalClient, cfg.TemporalTaskQueue, loop, logger, runtime.DefaultOptions())
	if err := worker.Start(); err != nil {
		return fmt.Errorf("start the worker: %w", err)
	}
	defer worker.Stop()
	logger.Info("polling", "task_queue", cfg.TemporalTaskQueue)

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.Liveness())
	mux.Handle("GET /readyz", health.Readiness(logger, cfg.ReadinessTimeout,
		postgres.NewChecker(pool),
		temporal.NewChecker(temporalClient),
	))

	server := &http.Server{Addr: cfg.Addr, Handler: mux, ReadHeaderTimeout: readHeaderTimeout}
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

// newLoop wires what a run executes with. No adapter of a tool type and no
// provider other than the fake exist yet, so a call of a tool ends before
// any credential is asked for, and a run whose provider is not registered
// fails with its reason recorded.
func newLoop(cfg config.Config, pool *pgxpool.Pool, logger *slog.Logger) (*runs.Loop, error) {
	providers := model.NewRegistry()
	if cfg.FakeModelScript != "" {
		script, err := fake.Load(cfg.FakeModelScript)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", config.EnvFakeModelScript, err)
		}
		if err := providers.Register(fakeProvider, fake.New(script)); err != nil {
			return nil, err
		}
		logger.Warn("the fake model provider is registered", "provider", fakeProvider, "script", cfg.FakeModelScript)
	}
	bindings := binding.NewSource(pool)
	dispatcher := tool.NewDispatcher(tool.NewRegistry(), bindings, noCredentials{})
	store := runs.New(pool, audit.NewStore(time.Now), time.Now, logger)
	return runs.NewLoop(store, providers, guardrail.Pipeline{}, dispatcher, bindings, runs.RefuseSensitive{}), nil
}

// noCredentials stands where the source of run tokens goes (ADR-0008).
type noCredentials struct{}

func (noCredentials) Credential(context.Context, tool.Request, tool.Binding) (tool.Credential, error) {
	return tool.Credential{}, errors.New("no source of credentials is built yet")
}
