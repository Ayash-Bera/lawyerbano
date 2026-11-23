package main

import (
	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/jackc/pgx/v5/pgxpool"
)

func newServerOperations(pool *pgxpool.Pool, accounts *db.IdentityStore) *api.OperationalOptions {
	if pool == nil || accounts == nil {
		return nil
	}
	return &api.OperationalOptions{Repository: db.NewOperationalStore(pool, accounts)}
}
