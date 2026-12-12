# Funded health checks and cold recovery with testnet.11

One operator ran three disposable networks on Apple Silicon. Each used four validators and a fresh non-signing observer on loopback. Use the [signed testnet.11 archive](public-testnet-readiness-v2.md#v020-testnet11-validation) for the node and a [separate checkout at 23a7595](https://github.com/qubitcdev-code/QBTC/tree/23a7595805dda67ab65c377504f2026a71b9f2eb) for the [read-only health check](../../README.md#read-only-health-check). The checkout tool was added after the archive was built.

## Observed results

The payment columns give execution heights. The final column gives the AppHash at the comparison height, authenticated by its signed successor. Fresh networks have different identities, hashes and timing.

| Scenario | First payment | Second payment | Comparison height | AppHash |
| --- | ---: | ---: | ---: | --- |
| One validator offline during second payment | 5 | 9 | 14 | `145f318dcd1c753ccd1a412297a95abc5cd5aab98715cd99137fdc273f889f39` |
| Cold recovery before second payment | 5 | 14 | 16 | `1032c1c6df9d82b91352d691d27db237d081d1ed259bb27a19d3aea16b4ae696` |
| Cold recovery repeated on new genesis | 5 | 14 | 16 | `dc604fc926ab9d0ad899f14481da3b94a0e952246e0e8045d2ebb0919f2179ed` |

In both cold runs, the last pre-stop checkpoint was height 7. All four stopped signers had reached height 8. Each restored endpoint authenticated the first payment and reproduced the saved checkpoint. The four endpoints agreed again at height 11 before the next payment. A deliberate byte change to a copied genesis file failed the rehearsal's file comparison before any replacement started. The node never ran with that altered file.

## Repeat on a disposable network

1. Follow the [wallet and allocation instructions](testnet-transfer.md#create-the-two-wallet-identities). Fund only the sender with 100 QBTC. Start [four validators](testnet-validator.md) with distinct homes, explicit loopback P2P and RPC listeners on unused ports and `--allow-duplicate-ip`. Use a new genesis and new identities for each run. Keep the trusted manifest outside the homes.
2. Use the [transfer procedure](testnet-transfer.md#find-the-funded-output-and-submit-a-transfer) with a synchronized validator RPC for funding verification. Pay the recipient `25000000000000000000` atomic units and burn `1000000000000000000`. Save the submission and verified receipt. Run the health check and retain the JSON for its two-output checkpoint.
3. Choose one recovery path below. For the second payment, spend the first payment's change output at index 1 using its transaction ID. Send one atomic unit to the same recipient with a fee of two atomic units. Verify inclusion and the signed successor before proceeding.
4. Run the health check again with all four validators online. Start a [fresh observer from genesis](testnet-observer.md#start-and-verify) with a new home. Use unused loopback ports, for example `--p2p-listen 127.0.0.1:27656 --rpc-listen 127.0.0.1:27657 --allow-duplicate-ip`. Wait for it to sync through the successor of the final comparison height. Verify both payments using their transaction hashes and original inclusion heights. Match the transaction IDs and ordered inputs with the validator receipts.
5. Compare the final checkpoint and both owners' outputs as shown below. Stop the disposable processes and discard test keys and homes after collecting public receipts.

### Single outage

Stop the fourth validator. Require a nonzero health check exit identifying the offline endpoint. Confirm the second payment while the other three validators are still running and the fourth is stopped. Restart the fourth with its original home and wait for catch-up.

### Whole network stopped

Use this procedure only with complete, current homes from a clean stop. If the latest signing state is missing or uncertain, keep the signer offline. See the [validator recovery restrictions](testnet-validator.md#recover-lost-chain-data-with-an-intact-signer).

1. Stop all four processes and verify clean exits. Disable any automatic restart. Record the signing heights and a private inventory of relative file paths, SHA-256 digests and modes for every stopped home.
2. Copy each entire home to its own private directory. Compare the file inventories before starting anything. For a negative check, append a space to a **copy** of the genesis file, require a mismatch, restore that file from the stopped source and require exact agreement.
3. Start only the replacements with the same peer identities and ports. Never restart the old copies once replacements begin signing. Require the original node and validator identities and a verified checkpoint above the highest saved signing height.
4. Use `qbtc-node verify` on every endpoint to check the first transaction and the pre-stop checkpoint against the saved receipts. Then send the second payment. After shutdown, verify that the stopped originals stayed unchanged.

## Compare the observer with the signed snapshots

Use Bash, Python 3.9 or later and jq. Set `source_dir` to the checkout, `node` to the verified executable, `manifest` to the trusted manifest and `work` to a private directory. Set `rpc1` through `rpc4` to the validator RPC URLs. Use the wallet guide's `sender` and `recipient` public IDs and the fresh observer's `observer_rpc`. Run the first block before observer startup and the second after sync.

```sh
set -eu
python3 "$source_dir/scripts/check-local-testnet.py" --bin "$node" --manifest "$manifest" \
  "$rpc1" "$rpc2" "$rpc3" "$rpc4" > "$work/health.json"
height=$(jq -er 'select(.healthy == true) | .receipt.execution_height' "$work/health.json")
```

```sh
set -eu
for owner in "$sender" "$recipient"; do
  "$node" verify --manifest "$manifest" --rpc "$observer_rpc" --height "$height" \
    --owner-id "$owner" > "$work/$owner.json"
done
jq -es '
  def checkpoint: {chain_id, execution_height, block_hash, app_hash, results_hash, burned_fees};
  length == 3 and .[0].healthy == true and
  (.[0].receipt | checkpoint) == (.[1] | checkpoint) and
  (.[0].receipt | checkpoint) == (.[2] | checkpoint) and
  .[0].receipt.unspent_count == 3 and
  .[0].receipt.burned_fees == "1000000000000000002" and
  [.[1].unspent_outputs[].amount] == ["73999999999999999997"] and
  ([.[2].unspent_outputs[].amount] | sort) == ["1","25000000000000000000"]
' "$work/health.json" "$work/$sender.json" "$work/$recipient.json"
```

Amounts stay as decimal strings. The three outputs and burned fees sum to exactly 100 QBTC. Keep the transaction receipts as well as the checkpoint comparison. These results cover one host and leave the [independent operator and deployment gates](https://github.com/qubitcdev-code/QBTC/issues/24) pending.
