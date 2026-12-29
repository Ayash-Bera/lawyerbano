#!/usr/bin/env fish
set -l root (path resolve (path dirname (status filename))/..)
cd $root; or exit 1
argparse 'paid' -- $argv; or exit 1
set -l paid 0
if set -q _flag_paid; set paid 1; end
set -l address 127.0.0.1:19191
set -l origin http://127.0.0.1:3000
if test (count $argv) -ge 1; set origin $argv[1]; end
if test (count $argv) -ge 2; set address $argv[2]; end
if not string match -rq '^http://(127\.0\.0\.1|localhost):[0-9]+$' -- $origin
 echo 'preview origin must be a loopback HTTP origin' >&2; exit 1
end
if not string match -rq '^127\.0\.0\.1:[0-9]+$' -- $address
 echo 'preview API must bind loopback' >&2; exit 1
end
set -l container lawyerbano-assessment-preview-(random)
set -l label local-lawyerbano
if set -q AO_SESSION_ID; set label $AO_SESSION_ID; end
docker run --detach --rm --name $container --label ao.session=$label -e POSTGRES_PASSWORD=local-admin-only -e POSTGRES_DB=lawyerbano_test -p 127.0.0.1::5432 -v $root/scripts/local-init.sql:/docker-entrypoint-initdb.d/00-init.sql:ro -v $root/scripts/queue-bootstrap.sql:/docker-entrypoint-initdb.d/01-queue-bootstrap.sql:ro ghcr.io/pgmq/pg18-pgmq@sha256:bfb3537068ce453609744518ece92b178ac89dff53747d47ca6fab91c2fc66a6 >/dev/null; or exit 1
function cleanup_assessment_preview --on-event fish_exit --inherit-variable container
 docker rm -f $container >/dev/null 2>&1
end
set -l ready false
for attempt in (seq 1 60)
 if docker exec $container pg_isready -U lawyerbano_owner -d lawyerbano_test >/dev/null 2>&1
  if docker logs $container 2>&1 | string match -q '*PostgreSQL init process complete*'; set ready true; break; end
 end
 sleep 1
end
if test $ready != true; echo 'disposable preview database unavailable' >&2; exit 1; end
set -l port (docker port $container 5432/tcp | string split :)[-1]
env TEST_MIGRATION_DATABASE_URL="postgres://lawyerbano_owner:local-owner-only@127.0.0.1:$port/lawyerbano_test?sslmode=disable" TEST_DATABASE_URL="postgres://lawyerbano_app:local-runtime-only@127.0.0.1:$port/lawyerbano_test?sslmode=disable" TEST_ASSESSMENT_PREVIEW_ADDR=$address TEST_ASSESSMENT_PREVIEW_ORIGIN=$origin TEST_ASSESSMENT_PREVIEW_PAID=$paid go test -count=1 -timeout=2h ./internal/db -run '^TestAssessmentPreview$' -v
