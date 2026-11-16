package main

import (
	"context"
	"os"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/jackc/pgx/v5"
)

func main() {
	log := observability.New(os.Stdout)
	cfg, err := config.Load()
	if err != nil || cfg.Environment != "development" || len(os.Args) != 2 || os.Args[1] != "--local-sample" {
		log.Error("seed requires development configuration and --local-sample")
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := db.Migrate(ctx, cfg.MigrationDatabaseURL); err != nil {
		log.Error("seed migration failed")
		os.Exit(1)
	}
	conn, err := pgx.Connect(ctx, cfg.MigrationDatabaseURL)
	if err != nil {
		log.Error("seed connection failed")
		os.Exit(1)
	}
	defer conn.Close(context.Background())
	_, err = conn.Exec(ctx, `INSERT INTO app.courses(id,slug,title,summary,description,published,content_approval_ref) VALUES
 ('11111111-1111-4111-8111-111111111111','local-contract-law','Local development: Contract Law','Sample course for local interface checks.','This is sample development content, not a published LawyerBano offer.',true,'local-development-content-only') ON CONFLICT(id) DO NOTHING;
 UPDATE app.courses SET content_approval_ref='local-development-content-only' WHERE id='11111111-1111-4111-8111-111111111111' AND slug='local-contract-law' AND title='Local development: Contract Law';
 INSERT INTO app.batches(id,course_id,title,starts_at,ends_at,sales_open_at,sales_close_at,price_paise,instructor_names,published) VALUES
 ('22222222-2222-4222-8222-222222222222','11111111-1111-4111-8111-111111111111','Local sample batch',now()+interval '14 days',now()+interval '30 days',now()-interval '1 day',now()+interval '13 days',10000,ARRAY['Local sample instructor'],true) ON CONFLICT(id) DO NOTHING`)
	if err != nil {
		log.Error("local sample insertion failed")
		os.Exit(1)
	}
	log.Info("local sample present", "checkout", false, "batch_offer", false)
}
