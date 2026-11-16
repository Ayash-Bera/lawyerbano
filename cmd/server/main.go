package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
)

func main() {
	if err := run(); err != nil {
		os.Exit(1)
	}
}
func run() error {
	log := observability.New(os.Stdout)
	cfg, err := config.Load()
	if err != nil {
		log.Error("configuration rejected", "error_class", "invalid_configuration")
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := db.Migrate(ctx, cfg.MigrationDatabaseURL); err != nil {
		log.Error("startup migration failed", "error_class", "database_migration")
		return fmt.Errorf("migrate database: %w", err)
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("runtime database unavailable", "error_class", "database_connection")
		return err
	}
	defer pool.Close()
	store := db.NewStore(pool, cfg.RateLimitKey)
	host := "127.0.0.1"
	if cfg.Environment == "production" {
		host = ""
	}
	server := &http.Server{Addr: net.JoinHostPort(host, strconv.Itoa(cfg.Port)), Handler: api.New(api.Options{Catalog: store, Leads: store, Ready: pool.Ping, Origins: cfg.AllowedOrigins, Logger: log}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	log.Info("public API starting", "port", cfg.Port, "authentication", false, "checkout", false)
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("HTTP listener failed")
			return fmt.Errorf("serve HTTP: %w", err)
		}
		return nil
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return fmt.Errorf("shutdown HTTP: %w", err)
		}
		err := <-done
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		log.Info("public API stopped")
		return nil
	}
}
