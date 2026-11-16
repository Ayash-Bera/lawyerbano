package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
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
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return fmt.Errorf("parse migration configuration: %w", err)
	}
	cfg.ConnectTimeout = 5 * time.Second
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	cfg.RuntimeParams["statement_timeout"] = "30000"
	cfg.RuntimeParams["lock_timeout"] = "20000"
	instance := stdlib.OpenDB(*cfg)
	instance.SetMaxOpenConns(2)
	defer func() { result = errors.Join(result, instance.Close()) }()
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
