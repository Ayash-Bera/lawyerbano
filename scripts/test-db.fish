#!/usr/bin/env fish
set -l root (path resolve (path dirname (status filename))/..)
cd $root; or exit 1
argparse 'pg17' 'run=' -- $argv; or exit 1
set -l package ./internal/db
if test (count $argv) -gt 0
 if test (count $argv) != 1; or not contains -- $argv[1] api server
  echo 'usage: test-db.fish [--pg17] [--run TEST_PATTERN] [api|server]' >&2; exit 1
 end
 set package ./internal/api
 if test "$argv[1]" = server; set package ./cmd/server; end
end
set -l container lawyerbano-test-(random)
set -l label local-lawyerbano
if set -q AO_SESSION_ID; set label $AO_SESSION_ID; end
set -l image ghcr.io/pgmq/pg18-pgmq@sha256:bfb3537068ce453609744518ece92b178ac89dff53747d47ca6fab91c2fc66a6
set -l version_pattern '^18[0-9]{4}\|30s\|0\|on\|on\|on$'
set -l extension_version 1.10.0
if set -q _flag_pg17
 set image lawyerbano-pg17-pgmq151
 set version_pattern '^170012\|30s\|0\|on\|on\|on$'
 set extension_version 1.5.1
 docker build --build-arg AO_SESSION_ID=$label -t $image - < $root/scripts/pgmq-1.5.1.Dockerfile; or exit 1
end
# Frequent unpaced checkpoints limit accumulated fixture churn before restore cleanup.
docker run --detach --rm --name $container --label ao.session=$label -e POSTGRES_PASSWORD=local-admin-only -e POSTGRES_DB=lawyerbano_test -p 127.0.0.1::5432 -v $root/scripts/local-init.sql:/docker-entrypoint-initdb.d/00-init.sql:ro -v $root/scripts/queue-bootstrap.sql:/docker-entrypoint-initdb.d/01-queue-bootstrap.sql:ro $image postgres -c checkpoint_timeout=30s -c checkpoint_completion_target=0 >/dev/null; or exit 1
function cleanup_test_db --on-event fish_exit --inherit-variable container
 docker rm -f $container >/dev/null 2>&1
end
set -l ready false
for attempt in (seq 1 60)
 if docker exec $container pg_isready -U lawyerbano_owner -d lawyerbano_test >/dev/null 2>&1
  if docker logs $container 2>&1 | string match -q '*PostgreSQL init process complete*'; set ready true; break; end
 end
 sleep 1
end
if test $ready != true; docker logs $container; exit 1; end
set -l settings (docker exec $container psql -XAt -U postgres -d postgres -c "SELECT current_setting('server_version_num'),current_setting('checkpoint_timeout'),current_setting('checkpoint_completion_target'),current_setting('fsync'),current_setting('full_page_writes'),current_setting('synchronous_commit')"); or exit 1
if not string match -rq "$version_pattern" -- "$settings"
 echo 'unexpected disposable database checkpoint or durability settings' >&2
 exit 1
end
echo "disposable database settings (version|checkpoint_timeout|checkpoint_completion_target|fsync|full_page_writes|synchronous_commit): $settings"
set -l extension (docker exec $container psql -XAt -U postgres -d lawyerbano_test -c "SELECT extversion,pg_get_userbyid(extowner),extowner=(SELECT datdba FROM pg_database WHERE datname=current_database()) FROM pg_extension WHERE extname='pgmq'"); or exit 1
if test "$extension" != "$extension_version|postgres|t"
 echo 'unexpected disposable extension version or ownership' >&2
 exit 1
end
echo "disposable extension (version|owner|database owner matches): $extension"
set -l port (docker port $container 5432/tcp | string split :)[-1]
set -l checks -count=1 -race -timeout=45m
if set -q _flag_run; set -a checks -run $_flag_run -v; end
env GOMODCACHE=$root/.local/gomod GOCACHE=$root/.local/gocache TEST_MIGRATION_DATABASE_URL="postgres://lawyerbano_owner:local-owner-only@127.0.0.1:$port/lawyerbano_test?sslmode=disable" TEST_DATABASE_URL="postgres://lawyerbano_app:local-runtime-only@127.0.0.1:$port/lawyerbano_test?sslmode=disable" go test $checks $package
or exit 1
set -l targets (docker exec $container psql -XAt -U postgres -d postgres -c "SELECT count(*) FROM pg_database WHERE datname LIKE 'drill-%'"); or exit 1
if test "$targets" != 0; echo 'disposable restore target cleanup incomplete' >&2; exit 1; end
echo 'disposable restore targets removed'
echo 'database integration passed'
