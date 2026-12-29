package db

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

var certificateRecoveryRequired = []string{"accounts", "authorization_anchors", "security_guard", "security_operations", "financial_guard", "financial_operations", "live_guard", "live_operations", "purchase_enrollments", "purchase_outbox", "classes", "class_revisions", "class_heads", "host_accounts", "host_requests", "host_heads", "host_observations", "host_fact_heads", "host_readiness", "schedule_requests", "schedule_dispatches", "schedule_results", "schedule_result_heads", "schedule_reservations", "attendance_heads", "attendance_evaluations", "attendance_manifests", "certificate_guard", "certificate_operations", "certificate_curricula", "certificate_finalizations", "certificate_families", "certificate_acceptances", "certificate_issues", "certificate_status_history", "certificate_status", "certificate_artifacts", "certificate_render_digests", "certificate_tasks", "certificate_notifications", "certificate_grants", "certificate_command_channels", "certificate_capacity_reservations", "certificate_capacity_charges"}

func certificateRecoveryNamesAt(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `WITH RECURSIVE selected(oid) AS (
 SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='app' AND c.relkind='r' AND (
 c.relname ~ '^(certificate_|attendance_|live_|media_|host_|schedule_|class_|finance_|financial_|payment_|purchase_|refund_|document_|checkout_|tax_profile_|security_|identity_|retired_session_|catalog_)'
 OR c.relname=ANY($1::text[]))
 UNION SELECT con.confrelid FROM pg_constraint con JOIN selected s ON s.oid=con.conrelid WHERE con.contype='f'
) SELECT c.relname FROM selected s JOIN pg_class c ON c.oid=s.oid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='app' ORDER BY c.relname`, []string{"accounts", "authorization_anchors", "permission_grants", "instructor_assignments", "courses", "batches", "classes"})
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
		if len(names) > recovery.MaxCertificateTables {
			return nil, recovery.ErrHeld
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for _, required := range certificateRecoveryRequired {
		if !slices.Contains(names, required) {
			return nil, fmt.Errorf("recovery table %s missing: %w", required, recovery.ErrHeld)
		}
	}
	return names, nil
}

func certificateRecoveryDomain(name string) recovery.Domain {
	if name == "classes" {
		return recovery.Live
	}
	if strings.HasPrefix(name, "certificate_") {
		return recovery.Certificate
	}
	for _, prefix := range []string{"attendance_", "live_", "media_", "host_", "schedule_", "class_"} {
		if strings.HasPrefix(name, prefix) {
			return recovery.Live
		}
	}
	for _, prefix := range []string{"finance_", "financial_", "payment_", "purchase_", "refund_", "document_", "checkout_", "tax_profile_"} {
		if strings.HasPrefix(name, prefix) {
			return recovery.Finance
		}
	}
	return recovery.Security
}

func lockCertificateRecoveryAt(ctx context.Context, tx pgx.Tx, held bool) (int64, string, error) {
	if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"); err != nil {
		return 0, "", err
	}
	var singleton bool
	if err := tx.QueryRow(ctx, "SELECT singleton FROM app.security_guard WHERE singleton FOR UPDATE").Scan(&singleton); err != nil {
		return 0, "", err
	}
	var epoch int64
	var actualHeld bool
	var database string
	if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
		return 0, "", err
	}
	if err := tx.QueryRow(ctx, "SELECT held,current_database() FROM app.recovery_barrier WHERE singleton").Scan(&actualHeld, &database); err != nil {
		return 0, "", err
	}
	if actualHeld != held || epoch < 1 {
		return 0, "", recovery.ErrHeld
	}
	names, err := certificateRecoveryNamesAt(ctx, tx)
	if err != nil {
		return 0, "", err
	}
	for _, name := range names {
		if _, err = tx.Exec(ctx, "LOCK TABLE "+pgx.Identifier{"app", name}.Sanitize()+" IN ACCESS SHARE MODE"); err != nil {
			return 0, "", err
		}
	}
	return epoch, database, nil
}

func certificateRecoverySchemaAt(ctx context.Context, tx pgx.Tx, name string) (recovery.TableSchema, error) {
	s := recovery.TableSchema{Version: 2, Name: name, Domain: certificateRecoveryDomain(name), Columns: []recovery.Column{}, PrimaryKey: []string{}}
	rows, err := tx.Query(ctx, `SELECT a.attname,format_type(a.atttypid,a.atttypmod),NOT a.attnotnull FROM pg_attribute a WHERE a.attrelid=$1::regclass AND a.attnum>0 AND NOT a.attisdropped ORDER BY a.attnum`, "app."+name)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var c recovery.Column
		var typ string
		if err = rows.Scan(&c.Name, &typ, &c.Nullable); err != nil {
			rows.Close()
			return s, err
		}
		c.Type = recovery.ColumnType(typ)
		if !c.Type.Valid() {
			rows.Close()
			return s, fmt.Errorf("recovery column %s.%s type %s: %w", name, c.Name, typ, recovery.ErrHeld)
		}
		s.Columns = append(s.Columns, c)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return s, err
	}
	rows.Close()
	if err = tx.QueryRow(ctx, `SELECT coalesce(array_agg(a.attname ORDER BY k.ordinality),'{}'::name[]) FROM pg_constraint c CROSS JOIN LATERAL unnest(c.conkey) WITH ORDINALITY k(attnum,ordinality) JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.attnum WHERE c.conrelid=$1::regclass AND c.contype='p'`, "app."+name).Scan(&s.PrimaryKey); err != nil {
		return s, err
	}
	var descriptor string
	err = tx.QueryRow(ctx, `SELECT jsonb_build_object(
	 'owner',pg_get_userbyid(c.relowner),
	 'defaults',(SELECT coalesce(jsonb_agg(jsonb_build_array(a.attname,a.attidentity,a.attgenerated,pg_get_expr(d.adbin,d.adrelid)) ORDER BY a.attnum),'[]') FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped),
	 'column_acls',(SELECT coalesce(jsonb_agg(jsonb_build_array(a.attname,(SELECT coalesce(jsonb_agg(jsonb_build_array(pg_get_userbyid(x.grantor),CASE WHEN x.grantee=0 THEN 'public' ELSE pg_get_userbyid(x.grantee) END,x.privilege_type,x.is_grantable) ORDER BY pg_get_userbyid(x.grantor),CASE WHEN x.grantee=0 THEN 'public' ELSE pg_get_userbyid(x.grantee) END,x.privilege_type,x.is_grantable),'[]') FROM aclexplode(a.attacl) x)) ORDER BY a.attnum),'[]') FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped),
     'constraints',(SELECT coalesce(jsonb_agg(pg_get_constraintdef(oid,true) ORDER BY conname),'[]') FROM pg_constraint WHERE conrelid=c.oid),
 'triggers',(SELECT coalesce(jsonb_agg(jsonb_build_array(pg_get_triggerdef(t.oid,true),t.tgenabled,pg_get_functiondef(t.tgfoid),pg_get_userbyid(p.proowner),(SELECT coalesce(jsonb_agg(jsonb_build_array(pg_get_userbyid(x.grantor),CASE WHEN x.grantee=0 THEN 'public' ELSE pg_get_userbyid(x.grantee) END,x.privilege_type,x.is_grantable) ORDER BY pg_get_userbyid(x.grantor),CASE WHEN x.grantee=0 THEN 'public' ELSE pg_get_userbyid(x.grantee) END,x.privilege_type,x.is_grantable),'[]') FROM aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) x)) ORDER BY t.tgname),'[]') FROM pg_trigger t JOIN pg_proc p ON p.oid=t.tgfoid WHERE t.tgrelid=c.oid AND NOT t.tgisinternal),
 'indexes',(SELECT coalesce(jsonb_agg(pg_get_indexdef(i.indexrelid) ORDER BY ic.relname),'[]') FROM pg_index i JOIN pg_class ic ON ic.oid=i.indexrelid WHERE i.indrelid=c.oid),
 'rls',c.relrowsecurity,'forced',c.relforcerowsecurity,'acl',c.relacl::text,
 'policies',(SELECT coalesce(jsonb_agg(jsonb_build_array(polname,polcmd,polpermissive,(SELECT coalesce(jsonb_agg(CASE WHEN role_oid=0 THEN 'public' ELSE pg_get_userbyid(role_oid) END ORDER BY CASE WHEN role_oid=0 THEN 'public' ELSE pg_get_userbyid(role_oid) END),'[]') FROM unnest(polroles) role_oid),pg_get_expr(polqual,polrelid),pg_get_expr(polwithcheck,polrelid)) ORDER BY polname),'[]') FROM pg_policy WHERE polrelid=c.oid))::text FROM pg_class c WHERE c.oid=$1::regclass`, "app."+name).Scan(&descriptor)
	if err != nil {
		return s, err
	}
	s.ConstraintDigest = recovery.DigestBytes([]byte(descriptor))
	if (recovery.TableImage{Schema: s, Rows: [][]recovery.Cell{}}).Validate() != nil {
		return s, recovery.ErrHeld
	}
	return s, nil
}

func certificateRecoveryTablesAt(ctx context.Context, tx pgx.Tx, withRows bool) ([]recovery.TableImage, []recovery.BinaryFieldPart, error) {
	if _, err := certificateCountedSchemaAt(ctx, tx); err != nil {
		return nil, nil, fmt.Errorf("certificate recovery execution schema: %w", err)
	}
	names, err := certificateRecoveryNamesAt(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	tables := []recovery.TableImage{}
	parts := []recovery.BinaryFieldPart{}
	totalRows := 0
	totalBytes := 0
	for _, name := range names {
		schema, err := certificateRecoverySchemaAt(ctx, tx, name)
		if err != nil {
			return nil, nil, err
		}
		table := recovery.TableImage{Schema: schema, Rows: [][]recovery.Cell{}}
		if withRows {
			columns := make([]string, len(schema.Columns))
			keys := make([]string, len(schema.PrimaryKey))
			for i, c := range schema.Columns {
				columns[i] = pgx.Identifier{c.Name}.Sanitize() + "::text"
			}
			for i, k := range schema.PrimaryKey {
				keys[i] = pgx.Identifier{k}.Sanitize()
			}
			rows, err := tx.Query(ctx, "SELECT ARRAY["+strings.Join(columns, ",")+"]::text[] FROM "+pgx.Identifier{"app", name}.Sanitize()+" ORDER BY "+strings.Join(keys, ",")+" LIMIT 10001")
			if err != nil {
				return nil, nil, err
			}
			for rows.Next() {
				var values []*string
				if err = rows.Scan(&values); err != nil {
					rows.Close()
					return nil, nil, err
				}
				row := make([]recovery.Cell, len(values))
				for i, v := range values {
					if v == nil {
						row[i].Null = true
					} else {
						row[i].Text = *v
						totalBytes += len(*v)
					}
				}
				logical, fields, err := recovery.SplitBinaryFields(schema, row)
				if err != nil {
					rows.Close()
					return nil, nil, fmt.Errorf("split %s: %w", name, err)
				}
				table.Rows = append(table.Rows, logical)
				parts = append(parts, fields...)
				totalRows++
				if len(table.Rows) > recovery.MaxTableRows || totalRows > recovery.MaxRows || totalBytes > recovery.MaxSnapshotBytes {
					rows.Close()
					return nil, nil, recovery.ErrHeld
				}
			}
			if err = rows.Err(); err != nil {
				rows.Close()
				return nil, nil, err
			}
			rows.Close()
		}
		tables = append(tables, table)
	}
	return tables, parts, nil
}
