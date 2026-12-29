#!/usr/bin/env fish
set -l root (path resolve (path dirname (status filename))/..)
set -l label local-lawyerbano
if set -q AO_SESSION_ID; set label $AO_SESSION_ID; end
set -l container lawyerbano-dev-$label
set -l image ghcr.io/pgmq/pg18-pgmq@sha256:bfb3537068ce453609744518ece92b178ac89dff53747d47ca6fab91c2fc66a6
if test (count $argv) != 1; echo 'Usage: fish scripts/local-db.fish start|stop'; exit 1; end
switch $argv[1]
 case start
  docker run --detach --rm --name $container --label ao.session=$label -e POSTGRES_PASSWORD=local-admin-only -e POSTGRES_DB=lawyerbano -p 127.0.0.1:55433:5432 -v $root/scripts/local-init.sql:/docker-entrypoint-initdb.d/00-init.sql:ro -v $root/scripts/queue-bootstrap.sql:/docker-entrypoint-initdb.d/01-queue-bootstrap.sql:ro $image; or exit 1
  for attempt in (seq 1 60)
   if docker exec $container pg_isready -U lawyerbano_owner -d lawyerbano >/dev/null 2>&1
    if docker logs $container 2>&1 | string match -q '*PostgreSQL init process complete*'; echo 'Local database ready on127.0.0.1:55433'; exit 0; end
   end
   sleep 1
  end
  docker logs $container
  exit 1
 case stop
  docker rm -f $container; or exit 1
 case '*'
  echo 'Usage: fish scripts/local-db.fish start|stop'
  exit 1
end
