# QBTC testnet transfer

This workflow uses two disposable ML-DSA-65 wallets, a running four-validator testnet, and a synced observer. Obtain the common manifest from the testnet organizers and verify its identity before use. The wallet command stores a test seed in a private file. Keep the file in a private directory on a local filesystem and use it only for test funds.

## Create the two wallet identities

Run these commands from the verified wire v2 archive root with its bundled executable. From a source checkout, run `go build -trimpath -o qbtc-node ./cmd/qbtc-node` at the repository root before following the same commands. Use a fresh directory for the wallets. These examples use `jq` to extract values from JSON.

```sh
work=$(mktemp -d)
./qbtc-node wallet-init --wallet "$work/sender.key" > "$work/sender.json"
./qbtc-node wallet-init --wallet "$work/recipient.key" > "$work/recipient.json"
sender=$(jq -er .owner_id "$work/sender.json")
recipient=$(jq -er .owner_id "$work/recipient.json")
```

The JSON responses contain public owner IDs. Preserve the original wallet files. A second initialization at the same path fails.

For a new local rehearsal, provision the fixed validator set using the [validator guide](testnet-validator.md) and include the sender in the manifest allocations. The following command generates the allocation entry for 100 QBTC. Include this entry in the shared manifest before deriving the engine genesis and starting the validators.

```sh
jq -n --arg owner "$sender" '{amount:"100000000000000000000", condition_type:1, owner_id:$owner}'
```

For an existing network, request test funds for the sender's public owner ID and obtain the funding height. Use the network's existing manifest for all commands.

## Find the funded output and submit a transfer

Start an [observer](testnet-observer.md) with its own home and RPC listener. The examples use separate loopback endpoints for the reference node and the observer. For a local rehearsal, start the observer with `--rpc-listen 127.0.0.1:27657`. For a cross-host rehearsal, use separate authenticated tunnels or trusted listeners. The observer must have synced through the signed successor of the funding height. For a fresh local genesis allocation, use height 1 once height 2 is available.

```sh
reference_rpc=http://127.0.0.1:26657
observer_rpc=http://127.0.0.1:27657
manifest=testnet-manifest.json
funding_height=1
./qbtc-node verify --manifest "$manifest" --rpc "$observer_rpc" \
  --height "$funding_height" --owner-id "$sender" > "$work/funding.json"
jq .unspent_outputs "$work/funding.json"
```

Identify the desired outpoint using its `tx_id` and zero-based `index`. The following example expects exactly one sender output. Select outpoints explicitly when the wallet has multiple outputs. Wire v2 uses 18 decimal places. Run `qbtc-node amount --qbtc 0.000000000000000001` to convert the minimum QBTC amount to one atomic unit. Use the wire v1 guide and binary from the corresponding release source for v1 history. This example pays 10 QBTC and burns 1 QBTC in fees.

```sh
input=$(jq -er '.unspent_outputs | select(length == 1) | .[0] | "\(.tx_id):\(.index)"' "$work/funding.json")
./qbtc-node send --manifest "$manifest" --rpc "$reference_rpc" \
  --wallet "$work/sender.key" --input "$input" --to "$recipient" \
  --amount 10000000000000000000 --fee 1000000000000000000 > "$work/submission.json"
hash=$(jq -er .transaction_hash "$work/submission.json")
```

By default, the sender independently replays the chain through the newest height with a signed successor before signing. The command signs each specified outpoint with the supplied wallet and returns the remaining amount to the sender. A zero fee must be supplied explicitly with `--fee 0`.

The response records the QBTC transaction body ID, the CometBFT transport hash, and the height of the verified input state. Successful submission means the RPC accepted the transaction into its mempool. The input may still be spent by a competing transaction before inclusion. If the submission outcome is uncertain, retain the hash in the diagnostic and check inclusion before retrying.

## Spend multiple outputs from one wallet

When a single output cannot cover the payment and fee, pass up to 16 distinct outpoints by repeating `--input TXID:INDEX`. Every input must be controlled by the supplied wallet and unspent at the same verified height. Select the outpoints from the verified output list and use the amount and fee appropriate to their sum. This example pays 25 QBTC and burns one atomic unit.

```sh
./qbtc-node send --manifest "$manifest" --rpc "$reference_rpc" \
  --wallet "$work/sender.key" --input "$first_input" --input "$second_input" \
  --to "$recipient" --amount 25000000000000000000 --fee 1 > "$work/submission.json"
```

The specified order determines the transaction ID and which position each signature authorizes. Preserve that order when reproducing the transaction or collecting evidence. After confirmation, the `transaction_inputs` field of `verify --tx-hash` lists the authenticated outpoints in transaction order.

## Use an authenticated snapshot on a long testnet history

To avoid client-side replay before signing, [capture a recent complete state snapshot](testnet-observer.md#verify-a-complete-state-snapshot). Wait until its signed successor is available and add `--snapshot snapshot.json` to the same `send` command. Select all outpoints from the same snapshot. The command authenticates the file before signing the selected outputs. Snapshots must be at most 8 MiB.

The snapshot path checks the block, signed successor, results hash, and complete UTXO commitment using the validator set fixed in the trusted manifest. This path relies on that set to attest the executed history. Use the default replay path to independently execute the blocks from genesis before signing. An authentic snapshot represents its recorded height, which the submission receipt reports. If the input was spent later, the current ledger can reject it even when snapshot verification succeeds.

## Verify finality, outputs, and fee

Use the same trusted manifest and an observer with full block history. The transaction index provides a candidate inclusion height. The verifier authenticates the transaction bytes and replayed state against the signed chain through the successor. Retry once the transaction is indexed and the signed successor is available. If the RPC has indexing disabled, supply the reported inclusion height using `--height`.

```sh
./qbtc-node verify --manifest "$manifest" --rpc "$observer_rpc" --tx-hash "$hash" --owner-id "$recipient"
./qbtc-node verify --manifest "$manifest" --rpc "$observer_rpc" --tx-hash "$hash" --owner-id "$sender"
```

For the local 100-QBTC allocation, verify that both receipts report the same execution height, transaction hash, AppHash, and results hash. Output index 0 should have 10 QBTC under the recipient owner ID. Output index 1 should have 89 QBTC under the sender owner ID. The sender's original outpoint should be absent and cumulative burned fees should equal 1 QBTC in a fresh rehearsal chain. On an active shared testnet, cumulative fees also include other confirmed transactions.

## Reproduce the binary rehearsal

Run this integration test from the repository root of a source checkout.

```sh
go test -race -tags=devnet_integration -run '^TestTransferBinaryNetwork$' -count=1 -timeout=4m -v ./devnet
```

The test builds the node binary, creates temporary wallet and validator keys, starts four validators and a separate observer, and verifies the exact submitted transfer. It checks the recipient and change amounts, input consumption, fee accounting, and rejection of invalid or repeated spends. It also submits a minimum-unit transfer using a signed snapshot, then combines two outputs into one payment. The observer independently verifies both results from genesis.

## Record the independent rehearsal evidence

After a transfer is confirmed, run the bundled collector from the wire v2 archive root with the verified candidate binary and its original public submission receipt. Choose a rehearsal block at height 2 or later containing only this transfer. The collector compares the reference node and independently synced observer at that exact height. It also checks the sender's funding outputs at the preceding height.

```sh
python3 scripts/collect-testnet-transfer.py --node ./qbtc-node \
  --manifest testnet-manifest.json \
  --reference-rpc "$reference_rpc" --observer-rpc "$observer_rpc" \
  --receipt "$work/submission.json" --height "$height" --input "$input" \
  --sender "$sender" --recipient "$recipient" --amount 10000000000000000000 --fee 1000000000000000000 \
  > transfer-evidence.json
```

Set `height` to the authenticated execution height reported by `verify --tx-hash`. The RPC endpoints above represent tunnels or listeners for separately operated nodes in a cross-host rehearsal. The collector uses only public receipts and blocks. A successful report includes the candidate source revision, manifest file digest, authenticated state and result hashes, spent inputs, outputs, and fee delta. For a multi-input transfer, repeat `--input` in the submitted order. The report includes the ordered `spent_inputs` array. Single-input reports retain the `spent_input` object. A failed check produces a nonzero exit and no JSON report.

The elapsed times in the report measure the complete verification invocation, including RPC and replay. For the deployment report, record node startup and catch-up time in a fresh home, time from submission to authenticated confirmation, serialized commit size, signature verification time, and resource observations alongside this evidence. Run those measurements on the actual deployment and state the workload and platform.
