package main

import (
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestOperationsConstructorRequiresIdentityGraph(t *testing.T) {
	pool := &pgxpool.Pool{}
	accounts := db.NewIdentityStore(pool, nil)
	if newServerOperations(nil, accounts) != nil || newServerOperations(pool, nil) != nil {
		t.Fatal("missing identity graph became configured")
	}
	options := newServerOperations(pool, accounts)
	if options == nil || len(options.Rules) != 0 {
		t.Fatal("constructor supplied approval or lost the repository")
	}
	if _, ok := options.Repository.(*db.OperationalStore); !ok {
		t.Fatal("constructor did not use the operational store")
	}
}
