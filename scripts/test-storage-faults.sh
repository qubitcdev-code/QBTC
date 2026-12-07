#!/bin/sh
set -eu

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go mod download go.etcd.io/bbolt
bbolt=$(go list -m -f '{{.Dir}}' go.etcd.io/bbolt)
cp -R "$bbolt" "$tmp/bbolt"
chmod -R u+w "$tmp/bbolt"

# Instrument only the disposable dependency used by the recovery tests.
python3 - "$tmp/bbolt/tx.go" <<'PY'
import pathlib
import sys

path = pathlib.Path(sys.argv[1])
source = path.read_text()
for point in ("beforeSyncDataPages", "beforeSyncMetaPage"):
    hook = f"// gofail: var {point} struct{{}}"
    if source.count(hook) != 1:
        raise SystemExit(f"bbolt hook changed: {point}")
    source = source.replace(hook, "\n\t\t".join([
        f"// gofail: var {point} string",
        f'// if {point} == "terminate" {{',
        '//     fmt.Println("QBTC storage fault reached")',
        '//     time.Sleep(time.Minute)',
        '// }',
        f"// return errors.New({point})",
    ]))
meta_hook = "// gofail: var beforeSyncMetaPage string"
source = source.replace(meta_hook, (
    "if QBTCBeforeMetaSync != nil { QBTCBeforeMetaSync() }\n\t\t" + meta_hook
))
source += "\nvar QBTCBeforeMetaSync func()\n"
path.write_text(source)
PY
go run go.etcd.io/gofail enable "$tmp/bbolt"
cp go.mod go.sum "$tmp/"
go mod edit -modfile="$tmp/go.mod" -replace="go.etcd.io/bbolt=$tmp/bbolt"
go test -modfile="$tmp/go.mod" -tags=boltfault -race -count=1 ./...
