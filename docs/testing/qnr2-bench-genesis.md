# QNR2 concurrent benchmark genesis

[Issue 198](https://github.com/qubitcdev-code/QBTC/issues/198) needs independent
inputs to measure concurrent submissions without waiting for change outputs.
Use the [local QNR2 node](qnr2-node.md) on a fresh isolated network only.
Only the init command accepts the optional grant count.

```sh
./qnr2-node init --experimental --root "$ROOT" --bench-grants 3000
```

## Rules

Accept an integer N from 1 through 4096. Default to one, preserving the
single-grant layout for existing commands. Keep the total mining allocation
at 100 QBTC, or 100000000000000000000 atoms. For every zero-based grant
index i encode floor(total / N) atoms, adding total mod N only to the last
grant. Each grant uses the owner of sorted payout slot zero and first
spendable height one. The ID includes the network ID and little-endian
uint32 grant index under the existing QNR2 grant domain. Spend output
index zero of each grant at most once. Keep consensus keys, voting power,
issuance rules, wire encoding and startup unchanged. Never migrate or
reuse an earlier home for a different count.

## Acceptance

Reject zero, negative, malformed and above-limit counts before creating
any files. Confirm the omitted option and explicit one give the original
profile. Exercise counts above and below the 64-bit amount boundary, a
non-divisor and the maximum. Verify every encoded amount, pool, owner and
height, the exact gross and mining totals, and independent lookups of grant
IDs including the first and last across the four validators and observer.
