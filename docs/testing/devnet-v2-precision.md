# Local Acceptance for 18-Decimal QBTC

Run the binary integration test in a checkout implementing [wire version 2](../protocol/devnet-v2.md). The test provisions four equal-power ML-DSA-65 validators and a non-signing observer in disposable homes on dynamically allocated loopback ports.

```sh
go test -race -tags=devnet_integration -run '^TestTransferBinaryNetwork$' -count=1 -timeout=4m -v ./devnet
```

The test creates 100 QBTC in genesis. It sends 25 QBTC, which is 25,000,000,000,000,000,000 atomic units and exceeds uint64, and burns a fee of 1 QBTC. It then stops one validator and sends one atomic unit with a two-atomic-unit fee. The three available validators finalize the transfer and its successor. The stopped validator restarts from its existing home, catches up, and contributes a verifiable consensus vote.

Each validator and the observer independently supplies the signed history for replay through the second transfer's execution height. Compare the same-height AppHash and results hash, verify the complete UTXO sets, and check the latest durable outputs with no further transfers submitted. The expected final amounts are exact decimal strings:

| Quantity | Atomic units |
| --- | ---: |
| Genesis supply | `100000000000000000000` |
| Sender's remaining balance | `73999999999999999997` |
| Recipient's total balance | `25000000000000000001` |
| Cumulative burned fees | `1000000000000000002` |

The final state must have three unspent outputs, including the separate 25-QBTC and one-atomic-unit payments. Heights and hashes vary because each run derives its network ID from fresh disposable keys.

Check the consensus vectors independently with Python. OpenSSL 3.5 or newer can verify the ML-DSA-65 signature using the recorded context.

```sh
python3 scripts/check-genesis-vector.py
python3 scripts/check-transaction-vector.py
python3 scripts/check-transaction-vector.py --openssl openssl
```
