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
