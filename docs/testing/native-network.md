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

The JSON files summarize live verification. They omit private keys and
full signed block histories, so they cannot independently replay signatures
offline. Repeating the run creates fresh keys and a different chain.
If cleanup is uncertain, inspect the reported resource and its ownership
label before any manual action. Do not prune shared Docker resources.
