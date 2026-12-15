# QNR2 ordinary transfers

[QIP 190](https://github.com/qubitcdev-code/QBTC/issues/190) · [QNR1 baseline](native-ledger.md#outputs-and-spending)

Local candidate only, on a fresh isolated QNR2 genesis. Preserve ordinary
UTXO spending rules while separating these transactions from QNR1, wire v2
and claim messages. No migration, release or activation.

## Encoding and execution

D(label, data) is SHA-256 of ASCII QBTC/QNR2/, the ASCII label, one zero
byte and data. All integers are unsigned little-endian. N is D(network,
exact manifest). Coin is a positive checked amount in atoms (16 bytes),
condition byte 1, owner (32 bytes, unchanged QBTC/OWNER/v1 derivation) and
first spendable height (8 bytes, 1 through 2^63-1).

The body is ASCII QNR2 followed by a canonical [wire v2 body](../../transaction.go)
including N. Use D(tx, body) as ID. Append one packed ML-DSA-65 public key
and signature per input in input order. Use pure ML-DSA-65 with context
QBTC/QNR2 and message D(spend, body || input position as u32 || previous
coin). Positions and output indices start at zero.

Require the exact network, 1 through 16 inputs and 1 through 16 outputs,
distinct existing outpoints, unlocked positive coins, matching owners,
valid signatures and positive outputs. Use checked arithmetic and require
a positive difference between input and output totals. Return that fee once
to block accounting. No transfer creates subsidy. Reject reused IDs even
if spent. The execution layer retains all IDs and applies spends and
creations atomically. New transfer outputs become available to subsequent
transactions in the same block. Reject the entire candidate on any error.

Count all bytes, including the magic, against 131072 per transaction and
1048576 per block. Charge one verification for each input against the shared
128-input block limit. The caller enforces aggregate bytes and rolls back
the entire private state on failure, including any output collision.

## Acceptance

Check deterministic signed bytes, ID, exact output and fee, checked amount
and height boundaries, duplicate inputs, budget exhaustion, locks, missing
inputs, repeated IDs, wrong position with identical previous coins, alternate
signature context, changed coin, wrong network and foreign formats. Verify
claim outputs cannot be spent until their first spendable height.

Run `go test ./internal/qledger -run 'TestCoinBytes|TestQNR2Transfer'`.
Use 32-byte values with only the first byte set to 1 for N, 2 for the
recipient, 3 for the previous transaction ID and 5 for the public fixture
seed. Spend previous output 4 (100 atoms, first height 8) at height 8
with an eight-atom fee. Deterministic signing produces the following ID
and SHA-256 of the complete broadcast bytes, respectively.

```text
5c1df3f69e8b6a382f526c0f449d5c5feb1d96cdab958d8494242db4cd708cad
08767713505b50d8d2b3ba09c195282815275948767012ae292d73b02087482b
```
