package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func main() {
	if err := run(); err != nil {
		observability.New(os.Stderr).Error("bootstrap refused", "error_class", "security_operation")
		os.Exit(1)
	}
}
func run() error {
	account := flag.String("account-id", "", "Existing verified, profile-complete account UUID")
	operation := flag.String("operation-id", "", "Stable UUID reused when recovering this operation")
	flag.Parse()
	if _, err := uuid.Parse(*account); err != nil {
		return errors.New("account UUID required")
	}
	if _, err := uuid.Parse(*operation); err != nil {
		return errors.New("operation UUID required")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if !cfg.Identity.Enabled {
		return recovery.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := db.Migrate(ctx, cfg.MigrationDatabaseURL); err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	journal, err := recovery.NewR2Journal(cfg.Identity.Journal)
	if err != nil {
		return err
	}
	store := db.NewIdentityStore(pool, journal)
	if err := store.CheckHistory(ctx); err != nil {
		return err
	}
	result, err := store.Bootstrap(ctx, *account, *operation)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
