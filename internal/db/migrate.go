package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/golang-migrate/migrate/v4"
	migratepgx "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

//go:embed migrations/*.sql
var migrations embed.FS

func Migrate(ctx context.Context, url string) (result error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return fmt.Errorf("parse migration configuration: %w", err)
	}
	cfg.ConnectTimeout = 5 * time.Second
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	var mu sync.Mutex
	var connections []net.Conn
	var stops []func() bool
	instance := stdlib.OpenDB(*cfg, stdlib.OptionAfterConnect(func(_ context.Context, conn *pgx.Conn) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		socket := conn.PgConn().Conn()
		// The migration driver uses background contexts while taking its first lock.
		stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
		mu.Lock()
		connections = append(connections, socket)
		stops = append(stops, stop)
		mu.Unlock()
		setup, cancelSetup := context.WithTimeout(ctx, 5*time.Second)
		defer cancelSetup()
		if _, err := conn.Exec(setup, "SET statement_timeout='30s'; SET lock_timeout='20s'"); err != nil {
			return fmt.Errorf("set migration budgets: %w", err)
		}
		var statement, lock string
		if err := conn.QueryRow(setup, "SELECT current_setting('statement_timeout'),current_setting('lock_timeout')").Scan(&statement, &lock); err != nil {
			return fmt.Errorf("verify migration budgets: %w", err)
		}
		if statement != "30s" || lock != "20s" {
			return errors.New("migration budgets were not applied")
		}
		return nil
	}))
	instance.SetMaxOpenConns(1)
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		for _, stop := range stops {
			stop()
		}
		for _, socket := range connections {
			if err := socket.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				result = errors.Join(result, fmt.Errorf("close migration transport: %w", err))
			}
		}
		result = errors.Join(result, instance.Close())
	}()
	if err = instance.PingContext(ctx); err != nil {
		return fmt.Errorf("connect migration database: %w", err)
	}
	driver, err := migratepgx.WithInstance(instance, &migratepgx.Config{SchemaName: "public", StatementTimeout: 30 * time.Second})
	if err != nil {
		return fmt.Errorf("initialize migrations: %w", err)
	}
	source, err := iofs.New(migrations, "migrations")
	if err != nil {
		_ = driver.Close()
		return fmt.Errorf("open embedded migrations: %w", err)
	}
	runner, err := migrate.NewWithInstance("iofs", source, "pgx5", driver)
	if err != nil {
		_ = driver.Close()
		_ = source.Close()
		return fmt.Errorf("create migration runner: %w", err)
	}
	defer func() { a, b := runner.Close(); result = errors.Join(result, a, b) }()
	runner.LockTimeout = 25 * time.Second
	stop := context.AfterFunc(ctx, func() { runner.GracefulStop <- true })
	defer stop()
	if err := runner.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("apply migrations: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}
