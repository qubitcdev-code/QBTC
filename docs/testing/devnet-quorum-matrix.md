# Four-validator network fault matrix

The matrix expands the short integration test to all NET-02 through NET-05 validator combinations in the [devnet acceptance plan](devnet-acceptance-v0.1.md). The test uses a fresh local network for each case. It uses disposable test identities and separate temporary homes, ports, and databases.

## Run

Run from the repository root on a host that permits local loopback sockets. The two build tags select the full observation windows. Two cases run concurrently.

```sh
go test -race -tags='devnet_integration devnet_fault_matrix' \
  -run '^TestFourValidatorRecoveryMatrix$' -parallel 2 -count=1 -timeout=12m -json ./devnet
```

For release validation, first [verify the candidate archive](testnet-package.md#verify-and-extract-a-candidate). Set `QBTC_TEST_NODE_BINARY` to the absolute path of its extracted `qbtc-node` and run the same command from the reviewed harness checkout. The matrix will initialize, start, and restart the validators through the CLI using the package's default consensus profile. Record the package version, source revision, and archive digest. Leaving the variable unset runs the source integration fixture with its shorter consensus timeouts.

The suite covers four one-validator outages and the six possible two-validator pairs. A pair test stops two processes, drains prior votes for 10 seconds, and records an authenticated height on each survivor. It then submits a fresh transfer and checks that both heights remain fixed throughout the 60-second observation window.

After restoring a third validator from its original home, the test confirms the queued transfer and then confirms a fresh transfer from another spendable outpoint. It verifies exact submitted bytes, the expected state transition, and the burned fee total. After restoring the fourth validator it independently replays each validator's history to the same execution height, authenticates the state and result commitments, and checks the actual UTXOs reported by each running node.

The test output identifies each scenario, observation time, transfer body and transport IDs, block and application hashes, result hash, and recovery time. The reported durable deadline is an upper bound because the confirmation helper also obtains the signed successor before returning. Keep the source revision, command output, and per-case outcomes together when reporting evidence.

The full matrix uses loopback processes. The public testnet also requires an independent rehearsal from an approved candidate binary and agreed genesis across operator hosts.

## P2P partitions

The [partition rehearsal](../../scripts/testnet-partition.py) keeps four signed candidate validators running on loopback and switches the TCP relays between their P2P listeners. Each validator retains its original process, data, and signer identity through both partitions. Run it from the repository root with Python 3.9 or newer on a host that permits loopback listeners.

First [verify the candidate archive](testnet-package.md#verify-and-extract-a-candidate) and obtain its published SHA-256. The digest and archive must match a wire v2 build that can run on the local host. Prepare a private output directory outside the checkout. The evidence directory contains disposable test signing keys, so keep it private.

```sh
workspace=$(mktemp -d)
python3 scripts/testnet-partition.py \
  --archive "$verified_archive" --sha256 "$verified_sha256" --workspace "$workspace"
```

In the 3:1 case, the three connected validators confirm a new transfer, the isolated validator stays at its observed height, and restoring the links lets all four authenticate the transfer and its results. In the 2:2 case, the rehearsal drains prior votes for 10 seconds, submits a minimum-unit transfer, and observes the two groups for 60 seconds. Both sides must stay at their recorded heights and the admitted transfer must remain unconfirmed. Restoring the links must finalize that exact transfer and bring all four endpoints into agreement on the block hash, AppHash, results hash, recipient and change outputs, and burned fees.

The script prints `PARTITION_RUN_DIR`. Save `result.json` and `two-two-observations.jsonl` with the verified archive identity to reproduce the report. The harness exercises local network behavior. Independent operator acceptance remains tracked in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24).
