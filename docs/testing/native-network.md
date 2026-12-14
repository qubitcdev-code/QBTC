# Disposable native network (#180)

QNR1 is an experimental local profile under #161 and #164. Its fixed
validator weights and reward schedule are test inputs. This command does
not activate a public network or migrate an existing ledger.

Run the complete rehearsal from the repository root with ten available
loopback ports and a Go toolchain matching go.mod.

```sh
go test -race -tags=devnet_integration -count=1 -timeout=5m -v -run '^TestNativeLabLoopbackNetwork$' ./cmd/qbtc-nativelab
```

The test provisions four validators and a non-signing observer. It spends
a genesis grant and an earned reward, stops validator 3, verifies progress
and missed rewards, then restarts it and checks resumed participation.
All five endpoints must independently agree at one execution height H.
The replay authenticates the successor at H+1 to bind the application and
results hashes. Participation at H describes votes for H-1. Report amounts
are decimal strings in atoms (10^-18 QBTC). The two fees burn two atoms.

For manual inspection, create a new private root and keep it out of Git.
Run each start command in its own terminal with the same root, using
indices 0 through 4. Index 4 is the observer. Stop with Ctrl-C.

```sh
go build -o /tmp/qbtc-nativelab ./cmd/qbtc-nativelab
root="$(mktemp -d)/network"
/tmp/qbtc-nativelab init --experimental --root "$root"
/tmp/qbtc-nativelab start --experimental --home "$root/node0"
# After height 6 is committed on node0
/tmp/qbtc-nativelab report --experimental --genesis "$root/node0/config/genesis.json" --rpc http://127.0.0.1:28657 --height 5
```

Never publish the fixture root, wallets, signing keys or private homes.
The Docker subnet option is reserved for an isolated internal bridge.

## Docker acceptance (#181)

Use a local Linux Docker host with Python 3.11+, passwordless access to
Docker through sudo, a local filesystem for bind mounts and an unused
private /24. Run as an unprivileged user from a clean checkout. On macOS,
run the Docker commands inside the local Linux VM, not over a remote
Docker context. Build for the guest architecture if cross-compiling.

```sh
rev=$(git rev-parse HEAD)
work=$(mktemp -d)
CGO_ENABLED=0 go build -trimpath -ldflags "-X main.revision=$rev" -o "$work/lab" ./cmd/qbtc-nativelab
python3 -B scripts/testnet-docker/native.py --binary "$work/lab" --revision "$rev" --subnet 172.29.205.0/24 --evidence "$work/evidence"
```

The harness creates an internal bridge with no published ports. Only
individual node homes are mounted. Wallets stay on the host. Successful
runs write result.json after cleanup. Check its revision and digests,
the two payment reports, consecutive outage reports, resumed vote and
the five matching node reports. A vote at H-1 determines eligibility
at H. During the measured outage all three online slots must earn equal
nonnegative increments and the offline slot must earn zero.

The summary JSON files alone cannot authenticate signatures. Keep the
archives with the public genesis and reports. Each run creates fresh keys
and a different chain.
If cleanup is uncertain, inspect the reported resource and its ownership
label before any manual action. Do not prune shared Docker resources.

## Replay after teardown (#186)

Record the genesis SHA-256 printed during provisioning and the final
execution height from the run separately from the evidence directory.
Supply those trusted values as GENESIS_SHA256 and HEIGHT below. Never
derive the trusted values from an untrusted bundle. Build a verifier
from the reviewed source on the machine doing the verification.

```sh
go build -trimpath -o "$work/verifier" ./cmd/qbtc-nativelab
python3 -B scripts/testnet-docker/native.py --binary "$work/verifier" \
  --verify-evidence "$work/evidence" --genesis-sha256 "$GENESIS_SHA256" --height "$HEIGHT"
```

Live acceptance performs this replay after Docker cleanup, before publishing
result.json. Standalone verification requires no Docker daemon, RPC endpoint,
wallet or node home. Both paths check the payment reports, reward anchor,
outage interval and resumed vote against the final observer history and
compare the five final reports. The archive proves signed chain decisions.
Container identity, shutdown, timing and resource measurements remain local
observations. A replica can serve another replica's valid history.

For a single endpoint, add `--archive NEW_FILE` to the report command above.
Use a private directory on a filesystem supporting hard links. The command
publishes only a complete file and refuses to overwrite an existing path.
For example, after separately authenticating the genesis, inspect height 3
inside a height 5 archive with the following command.

```sh
"$work/verifier" verify --experimental --genesis "$root/node0/config/genesis.json" \
  --archive "$work/example.qnr1" --height 5 --at 3
```

The local QNR1-history-v1 format uses canonical CometBFT JSON with a single
LF per record. The first line for height 5 is
`{"format":"QNR1-history-v1","height":"5"}`. For heights 1 through 5 each
signed commit is followed by its block and ordered results. Height 6 has
only the commit and block. Earlier checkpoints require verification through
the final signed successor and exact end of file. The limits are 4,096
execution heights, 8 MiB per record and 128 MiB total including line feeds.
The archive includes public transactions, signatures and addresses. Keep
it outside Git. This format targets short disposable tests only.

```sh
go test -race -count=1 -run 'TestArchive|TestOffline' ./internal/nativelab ./cmd/qbtc-nativelab
python3 -B scripts/testnet-docker/test_native.py
```
