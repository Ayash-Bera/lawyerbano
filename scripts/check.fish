#!/usr/bin/env fish
set -l root (path resolve (path dirname (status filename))/..)
cd $root; or exit 1
set -gx GOMODCACHE $root/.local/gomod
set -gx GOCACHE $root/.local/gocache
go test ./...; or exit 1
go vet ./...; or exit 1
go build ./...; or exit 1
echo 'backend checks passed'
