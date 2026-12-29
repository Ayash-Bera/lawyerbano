#!/usr/bin/env fish
set -l root (path resolve (path dirname (status filename))/..)
cd $root; or exit 1
set -l package ./internal/db
if test (count $argv) -gt 0
 if test "$argv[1]" != api; echo 'supported optional target: api' >&2; exit 1; end
 set package ./internal/api
end
set -l container lawyerbano-test-(random)
set -l label local-lawyerbano
if set -q AO_SESSION_ID; set label $AO_SESSION_ID; end
set -l image ghcr.io/pgmq/pg18-pgmq@sha256:bfb3537068ce453609744518ece92b178ac89dff53747d47ca6fab91c2fc66a6
# Frequent unpaced checkpoints limit accumulated fixture churn before restore cleanup.
docker run --detach --rm --name $container --label ao.session=$label -e POSTGRES_PASSWORD=local-admin-only -e POSTGRES_DB=lawyerbano_test -p 127.0.0.1::5432 -v $root/scripts/local-init.sql:/docker-entrypoint-initdb.d/00-init.sql:ro $image postgres -c checkpoint_timeout=30s -c checkpoint_completion_target=0 >/dev/null; or exit 1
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
if not string match -rq '^18[0-9]{4}\|30s\|0\|on\|on\|on$' -- "$settings"
 echo 'unexpected disposable database checkpoint or durability settings' >&2
 exit 1
end
echo "disposable database settings (version|checkpoint_timeout|checkpoint_completion_target|fsync|full_page_writes|synchronous_commit): $settings"
set -l port (docker port $container 5432/tcp | string split :)[-1]
env GOMODCACHE=$root/.local/gomod GOCACHE=$root/.local/gocache TEST_MIGRATION_DATABASE_URL="postgres://lawyerbano_owner:local-owner-only@127.0.0.1:$port/lawyerbano_test?sslmode=disable" TEST_DATABASE_URL="postgres://lawyerbano_app:local-runtime-only@127.0.0.1:$port/lawyerbano_test?sslmode=disable" go test -count=1 -race $package
or exit 1
set -l targets (docker exec $container psql -XAt -U postgres -d postgres -c "SELECT count(*) FROM pg_database WHERE datname LIKE 'drill-%'"); or exit 1
if test "$targets" != 0; echo 'disposable restore target cleanup incomplete' >&2; exit 1; end
echo 'disposable restore targets removed'
echo 'database integration passed'
