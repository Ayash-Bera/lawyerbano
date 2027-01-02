#!/usr/bin/env fish
set -l root (path resolve (path dirname (status filename))/..)
cd $root; or exit 1
argparse 'image=' 'database-dir=' 'db-image=' 'preview' 'port=' 'origin=' -- $argv; or exit 1
if not set -q AO_SESSION_ID; or not set -q _flag_image; or not set -q _flag_database_dir; or not set -q _flag_db_image
 echo 'usage: AO_SESSION_ID=<owner> fish scripts/test-scanner.fish --image sha256:<local-image> --db-image sha256:<local-pg17-image> --database-dir /absolute/frozen-database [--preview --port 19193 --origin http://127.0.0.1:3000]' >&2
 exit 1
end
for image in $_flag_image $_flag_db_image
 if not string match -rq '^sha256:[a-f0-9]{64}$' -- $image
  echo 'Exact locally inspected image IDs are required' >&2; exit 1
 end
 docker image inspect $image >/dev/null; or exit 1
end
set -l database (path resolve $_flag_database_dir)
if not test -d $database; or not test -f $database/main.cvd; or not test -f $database/daily.cld; or not test -f $database/bytecode.cvd
 echo 'Frozen official main.cvd, daily.cld and bytecode.cvd are required' >&2; exit 1
end
set -l work (mktemp -d /tmp/lawyerbano-scanner-XXXXXX); or exit 1
set -l suffix (path basename $work)
set -l network $suffix-network
set -l postgres $suffix-db
set -l scanner $suffix-runtime
set -g scanner_forward_pid
set -l port 19193
set -l origin http://127.0.0.1:3000
if set -q _flag_port; set port $_flag_port; end
if set -q _flag_origin; set origin $_flag_origin; end
if not string match -rq '^[1-9][0-9]{3,4}$' -- $port; or test $port -gt 65535
 echo 'Invalid local preview port' >&2; exit 1
end
if not string match -rq '^http://(127\.0\.0\.1|localhost):[1-9][0-9]{3,4}$' -- $origin
 echo 'Loopback frontend origin required' >&2; exit 1
end
function cleanup_scanner_fixture --on-event fish_exit --inherit-variable scanner --inherit-variable postgres --inherit-variable network
 if test -n "$scanner_forward_pid"
  command kill -TERM -- -$scanner_forward_pid >/dev/null 2>&1
  wait $scanner_forward_pid >/dev/null 2>&1
 end
 docker rm -f $scanner >/dev/null 2>&1
 docker rm -f $postgres >/dev/null 2>&1
 docker network rm $network >/dev/null 2>&1
end
function terminate_scanner_fixture --on-signal TERM; exit 143; end
function interrupt_scanner_fixture --on-signal INT; exit 130; end
set -gx GOMODCACHE $root/.local/gomod
set -gx GOCACHE $root/.local/gocache
echo "Scanner fixture logs and binaries: $work"
for package in attachments db
 env CGO_ENABLED=1 go test -c -race -tags=netgo,osusergo -ldflags '-linkmode=external -extldflags=-static' ./internal/$package -o $work/$package.test >$work/build-$package.log 2>&1
 set -l result $status
 printf '%s\n' $result >$work/build-$package.exit
 if test $result -ne 0; cat $work/build-$package.log; exit $result; end
end
set -l isolation --read-only --no-healthcheck --memory=4g --cpus=2 --pids-limit=128 --tmpfs /tmp:rw,nosuid,size=256m
set -l mounts -v $work:/fixtures:ro -v $database:/database:ro
if not set -q _flag_preview
 docker run --rm --name $scanner --label ao.session=$AO_SESSION_ID --network none $isolation $mounts --entrypoint /fixtures/attachments.test -e TEST_MANAGED_SCANNER=1 $_flag_image -test.run '^TestManagedScannerReal$' -test.v -test.timeout 5m >$work/real.log 2>&1
 set -l result $status
 printf '%s\n' $result >$work/real.exit
 cat $work/real.log
 if test $result -ne 0; exit $result; end
end
docker network create --internal --label ao.session=$AO_SESSION_ID $network >/dev/null; or exit 1
docker run --detach --rm --name $postgres --label ao.session=$AO_SESSION_ID --network $network -e POSTGRES_PASSWORD=local-admin-only -e POSTGRES_DB=lawyerbano_test -v $root/scripts/local-init.sql:/docker-entrypoint-initdb.d/00-init.sql:ro -v $root/scripts/queue-bootstrap.sql:/docker-entrypoint-initdb.d/01-queue-bootstrap.sql:ro $_flag_db_image postgres -c checkpoint_timeout=30s -c checkpoint_completion_target=0 >/dev/null; or exit 1
set -l ready false
for attempt in (seq 1 30)
 if docker exec $postgres pg_isready -U lawyerbano_owner -d lawyerbano_test >/dev/null 2>&1
  if docker logs $postgres 2>&1 | string match -q '*PostgreSQL init process complete*'; set ready true; break; end
 end
 sleep 1
end
if test $ready != true; docker logs $postgres; exit 1; end
set -l db_settings (docker exec $postgres psql -XAt -U postgres -d lawyerbano_test -c "SELECT current_setting('server_version_num'),extversion,current_setting('fsync'),current_setting('full_page_writes'),current_setting('synchronous_commit') FROM pg_extension WHERE extname='pgmq'"); or exit 1
if test "$db_settings" != '170012|1.5.1|on|on|on'; echo "Unexpected disposable database: $db_settings" >&2; exit 1; end
echo "Disposable database: $db_settings"
set -l database_env -e TEST_MANAGED_SCANNER=1 -e 'TEST_MIGRATION_DATABASE_URL=postgres://lawyerbano_owner:local-owner-only@127.0.0.1:5432/lawyerbano_test?sslmode=disable' -e 'TEST_DATABASE_URL=postgres://lawyerbano_app:local-runtime-only@127.0.0.1:5432/lawyerbano_test?sslmode=disable'
set -l pattern '^TestAssessmentManaged(ResourcePipeline|ScannerRoutes)$'
set -l limit 5m
set -l preview_env
if set -q _flag_preview
 command -s socat >/dev/null; and command -s setsid >/dev/null; or begin
  echo 'Preview requires local socat and setsid' >&2; exit 1
 end
 set -l address (docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' $postgres); or exit 1
 if not string match -rq '^([0-9]{1,3}\.){3}[0-9]{1,3}$' -- $address; exit 1; end
 status job-control none
 setsid --wait socat -T30 TCP4-LISTEN:$port,bind=127.0.0.1,reuseaddr,fork,max-children=16 TCP4:$address:$port >$work/forward.log 2>&1 &
 set -g scanner_forward_pid $last_pid
 sleep 0.1
 set -l forward_group (ps -o pgid= -p $scanner_forward_pid | string trim)
 if test "$forward_group" != "$scanner_forward_pid"
  command kill $scanner_forward_pid >/dev/null 2>&1
  wait $scanner_forward_pid >/dev/null 2>&1
  set -g scanner_forward_pid
  echo 'Owned loopback forwarder did not start' >&2; exit 1
 end
 set pattern '^TestAssessmentManagedScannerPreview$'
 set limit 45m
 set preview_env -e TEST_SCANNER_PREVIEW_ADDR=127.0.0.1:$port -e TEST_ASSESSMENT_PREVIEW_ORIGIN=$origin
 echo "Local browser fixture: http://127.0.0.1:$port/__test/scanner/fixture"
end
docker run --rm --name $scanner --label ao.session=$AO_SESSION_ID --network container:$postgres $isolation $mounts $database_env $preview_env --entrypoint /fixtures/db.test $_flag_image -test.run $pattern -test.v -test.timeout $limit >$work/pipeline.log 2>&1
set -l result $status
printf '%s\n' $result >$work/pipeline.exit
cat $work/pipeline.log
exit $result
