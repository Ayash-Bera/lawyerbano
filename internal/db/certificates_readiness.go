package db

import (
	"context"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/jackc/pgx/v5"
)

type CertificateCountedReadiness struct {
	store             *CertificateStore
	epoch, revision   int64
	schema, inventory string
}

func (r CertificateCountedReadiness) ValidateFor(s *CertificateStore) error {
	if s == nil || !s.counted || r.store != s || r.epoch < 1 || r.revision < 1 || !certificateCapacityDigest(r.schema) || !certificateCapacityDigest(r.inventory) {
		return certificates.ErrUnavailable
	}
	return nil
}
func (r CertificateCountedReadiness) Epoch() int64         { return r.epoch }
func (r CertificateCountedReadiness) Revision() int64      { return r.revision }
func (r CertificateCountedReadiness) SchemaDigest() string { return r.schema }

func (s *CertificateStore) CheckCountedReadiness(ctx context.Context) (CertificateCountedReadiness, error) {
	var zero CertificateCountedReadiness
	if s == nil || !s.counted || s.attendance == nil || s.payments == nil {
		return zero, certificates.ErrUnavailable
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return zero, err
	}
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (CertificateCountedReadiness, error) {
		if err := s.lockProof(ctx, tx, p); err != nil {
			return zero, err
		}
		schema, err := certificateCountedSchemaAt(ctx, tx)
		if err != nil {
			return zero, err
		}
		var legacyWork bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.certificate_tasks t LEFT JOIN app.certificate_capacity_charges c ON c.operation_id=t.source_operation WHERE t.state IN('pending','running') AND c.operation_id IS NULL)`).Scan(&legacyWork); err != nil {
			return zero, err
		}
		if legacyWork {
			return zero, certificates.ErrRecovery
		}
		for _, o := range p.History.Operations {
			var in certificateIntent
			if certificateDecode(o.Intent, &in) != nil {
				return zero, certificates.ErrRecovery
			}
			if in.CapacityGraph != nil {
				if err = s.checkCertificateTaskInventoryAt(ctx, tx, p.History, o, false); err != nil {
					return zero, err
				}
			}
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return zero, err
		}
		return CertificateCountedReadiness{store: s, epoch: p.History.Epoch, revision: p.History.Revision, schema: schema, inventory: certificateHash(certificateJSON(p.History))}, nil
	})
}

func certificateMigrationFunction(path, name string) (string, error) {
	raw, err := migrations.ReadFile("migrations/" + path)
	if err != nil {
		return "", err
	}
	text := string(raw)
	start := strings.Index(text, "FUNCTION app."+name+"(")
	if start < 0 {
		return "", certificates.ErrUnavailable
	}
	text = text[start:]
	start = strings.Index(text, "$$")
	if start < 0 {
		return "", certificates.ErrUnavailable
	}
	text = text[start+2:]
	end := strings.Index(text, "$$;")
	if end < 0 {
		return "", certificates.ErrUnavailable
	}
	return strings.TrimSpace(text[:end]), nil
}

func certificateCountedTableShapeAt(ctx context.Context, tx pgx.Tx, table string) (string, error) {
	var shape string
	err := tx.QueryRow(ctx, `SELECT jsonb_build_object(
 'columns',(SELECT jsonb_agg(jsonb_build_array(a.attname,format_type(a.atttypid,a.atttypmod),a.attnotnull,a.attidentity,a.attgenerated,pg_get_expr(d.adbin,d.adrelid)) ORDER BY a.attnum) FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped),
 'constraints',(SELECT jsonb_agg(jsonb_build_array(k.conname,k.contype,k.condeferrable,k.condeferred,k.convalidated,pg_get_constraintdef(k.oid)) ORDER BY k.conname) FROM pg_constraint k WHERE k.conrelid=c.oid AND k.contype<>'n'),
 'triggers',(SELECT jsonb_agg(jsonb_build_array(t.tgname,t.tgenabled,pg_get_triggerdef(t.oid)) ORDER BY t.tgname) FROM pg_trigger t WHERE t.tgrelid=c.oid AND NOT t.tgisinternal),
 'policies',(SELECT jsonb_agg(jsonb_build_array(p.polname,p.polcmd,p.polpermissive,(SELECT jsonb_agg(r.rolname ORDER BY r.rolname) FROM pg_roles r WHERE r.oid=ANY(p.polroles)),pg_get_expr(p.polqual,p.polrelid),pg_get_expr(p.polwithcheck,p.polrelid)) ORDER BY p.polname) FROM pg_policy p WHERE p.polrelid=c.oid))::text
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='app' AND c.relname=$1`, table).Scan(&shape)
	return shape, err
}

func certificateCountedSchemaAt(ctx context.Context, tx pgx.Tx) (string, error) {
	var parts []string
	functions := []struct{ name, signature, migration string }{
		{"immutable_catalog_version", "app.immutable_catalog_version()", "000006_catalogue_admin.up.sql"},
		{"protect_certificate_operation", "app.protect_certificate_operation()", "000037_certificates.up.sql"},
		{"protect_certificate_task", "app.protect_certificate_task()", "000037_certificates.up.sql"},
		{"read_job", "app.read_job()", "000047_certificate_queue_exclusion.up.sql"},
		{"read_product_job", "app.read_product_job(boolean,boolean,boolean,boolean,boolean)", "000047_certificate_queue_exclusion.up.sql"},
		{"protect_certificate_capacity_reservation", "app.protect_certificate_capacity_reservation()", "000050_certificate_counted.up.sql"},
		{"protect_certificate_command_channel", "app.protect_certificate_command_channel()", "000050_certificate_counted.up.sql"},
		{"check_certificate_counted_capacity", "app.check_certificate_counted_capacity()", "000050_certificate_counted.up.sql"},
		{"exhaust_expired_certificate_command_tasks", "app.exhaust_expired_certificate_command_tasks(uuid)", "000050_certificate_counted.up.sql"},
		{"peek_certificate_job", "app.peek_certificate_job(bigint)", "000050_certificate_counted.up.sql"},
	}
	for _, f := range functions {
		expected, err := certificateMigrationFunction(f.migration, f.name)
		if err != nil {
			return "", err
		}
		var source, owner string
		var settings []string
		var securityDefiner, publicExecute, runtimeExecute bool
		err = tx.QueryRow(ctx, `SELECT p.prosrc,p.proconfig,p.prosecdef,coalesce((SELECT bool_or(a.grantee=0 AND a.privilege_type='EXECUTE') FROM aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) a),false),has_function_privilege('lawyerbano_runtime',p.oid,'EXECUTE'),pg_get_userbyid(p.proowner) FROM pg_proc p WHERE p.oid=$1::regprocedure`, f.signature).Scan(&source, &settings, &securityDefiner, &publicExecute, &runtimeExecute, &owner)
		if err != nil {
			return "", err
		}
		wantDefiner := f.name == "read_job" || f.name == "read_product_job" || f.name == "exhaust_expired_certificate_command_tasks" || f.name == "peek_certificate_job"
		if strings.TrimSpace(source) != expected || len(settings) != 1 || settings[0] != "search_path=pg_catalog" || securityDefiner != wantDefiner || publicExecute || runtimeExecute != wantDefiner || owner != "lawyerbano_owner" {
			return "", certificates.ErrRecovery
		}
		parts = append(parts, f.signature, source)
	}
	tables := []struct {
		name, shape string
		updates     []string
	}{
		{"certificate_capacity_reservations", "bfb49e1dbea7929a98f602c47e315dd133adee0b8affcc17660904f582619bee", []string{"reserved_operations", "reserved_receipts", "state"}},
		{"certificate_capacity_charges", "5752b2c8a22fdb81e9432c0bc547dccb25bc381ec847c39ddf08d3de96d891ff", []string{}},
		{"certificate_command_channels", "904e53363f2d5d56be7b95ba20cc2153a2127081a5f983e4c15758a7bb471a2d", []string{"generation", "root_operation_id", "state"}},
	}
	for _, table := range tables {
		shape, err := certificateCountedTableShapeAt(ctx, tx, table.name)
		if err != nil {
			return "", err
		}
		if certificateHash([]byte(shape)) != table.shape {
			return "", certificates.ErrRecovery
		}
		var privileges bool
		err = tx.QueryRow(ctx, `SELECT c.relrowsecurity AND c.relforcerowsecurity AND pg_get_userbyid(c.relowner)='lawyerbano_owner'
 AND has_table_privilege('lawyerbano_runtime',c.oid,'SELECT') AND has_table_privilege('lawyerbano_runtime',c.oid,'INSERT')
 AND NOT has_table_privilege('lawyerbano_runtime',c.oid,'UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
 AND NOT EXISTS(SELECT 1 FROM aclexplode(coalesce(c.relacl,acldefault('r',c.relowner))) a WHERE a.grantee=0)
 AND NOT EXISTS(SELECT 1 FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
   AND (has_column_privilege('lawyerbano_runtime',c.oid,a.attnum,'UPDATE') <> (a.attname=ANY($2::text[]))
     OR has_column_privilege('lawyerbano_runtime',c.oid,a.attnum,'REFERENCES')
     OR EXISTS(SELECT 1 FROM aclexplode(a.attacl) acl WHERE acl.grantee=0)))
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='app' AND c.relname=$1`, table.name, table.updates).Scan(&privileges)
		if err != nil {
			return "", err
		}
		if !privileges {
			return "", certificates.ErrRecovery
		}
		parts = append(parts, table.name, shape)
	}
	var capacityTrigger bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_trigger WHERE tgrelid='app.certificate_operations'::regclass AND tgname='certificate_original_capacity' AND tgdeferrable AND tginitdeferred AND tgenabled='O' AND tgfoid='app.check_certificate_counted_capacity()'::regprocedure AND tgtype=5 AND tgqual IS NULL)`).Scan(&capacityTrigger); err != nil {
		return "", err
	}
	if !capacityTrigger {
		return "", certificates.ErrRecovery
	}
	for _, invariant := range []struct{ table, trigger, function string }{
		{"certificate_operations", "certificate_operation_immutable", "app.protect_certificate_operation()"},
		{"certificate_tasks", "certificate_task_identity", "app.protect_certificate_task()"},
	} {
		var protected bool
		if err := tx.QueryRow(ctx, `SELECT c.relrowsecurity AND c.relforcerowsecurity
 AND NOT has_table_privilege('lawyerbano_runtime',c.oid,'DELETE,TRUNCATE,TRIGGER')
 AND EXISTS(SELECT 1 FROM pg_trigger t WHERE t.tgrelid=c.oid AND t.tgname=$2 AND t.tgfoid=$3::regprocedure AND t.tgtype=27 AND t.tgqual IS NULL AND t.tgnargs=0 AND t.tgattr=''::int2vector AND NOT t.tgdeferrable AND NOT t.tginitdeferred AND t.tgenabled='O')
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='app' AND c.relname=$1`, invariant.table, invariant.trigger, invariant.function).Scan(&protected); err != nil {
			return "", err
		}
		if !protected {
			return "", certificates.ErrRecovery
		}
	}
	return certificateHash(certificateJSON(parts)), nil
}
