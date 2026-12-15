# QNR2 signed fixture schedule

[Local rehearsal](qnr2-docker.md) | [Execution](../protocol/qnr2-execution.md)

This fixed local fixture uses synthetic times and publicly reproducible
payout keys. Never fund these keys or use them for validator signing.
Slots and generator indices are both zero-based. Compute the 32-byte nonce
as SHA-256 of the four packed validator public keys in generation order.
Sort validator records by ascending raw address, use unit powers and
assign each sorted slot its own payout owner. For slot i use the ML-DSA-65
seed SHA-256 of ASCII QBTC/QNR2/fixture-owner, a zero byte and i as u8.
Reject duplicate validator addresses or reuse of a fixture payout key as
a validator key. Mint exactly one mining grant of 1,000 atoms to slot zero
at genesis, first spendable at height 1.

Use UTC genesis G = 2000-02-29 00:00:00 and deadline D = 2100-02-28
00:00:00. Each transfer has a single output and pays the indicated fee in
atoms. Each claim pays one atom. All payout indices below refer to sorted
slots. Height 1 has no votes. For every subsequent height use Commit in
canonical slot order except for generator index 3, absent at heights 4,
5 and 6 because it did not sign heights 3, 4 and 5. Retain the absent
address and power in the ordered vote list.

| Height | UTC offset in seconds | Operation | Live atoms | Cumulative burn |
| --- | --- | --- | ---: | ---: |
| 1 | G | Spend grant to slot 1, fee 8 | 992 | 8 |
| 2 | G + 1 | Empty | 992 | 8 |
| 3 | G + 2 | Slot 0 claims from 0 to 100 | 1,091 | 9 |
| 4 | G + 3 | Spend height 3 output to slot 2, fee 15 | 1,076 | 21 |
| 5 | D - 1 | Empty | 1,076 | 21 |
| 6 | D | Empty | 1,076 | 21 |
| 7 | D + 1 | Spend height 1 output to slot 3, fee 16 | 1,060 | 29 |
| 8 | D + 2 | Slot 0 claims from 100 to E | 959 + E | 30 |

E is slot zero's full cumulative subsidy plus fee credits at height 7.
At height 4 the three eligible slots each earn one atom in fees. At height
7 all four earn two more each. Heights 6 through 8 cannot increase gross.
Check the table, rolling balances, independent subsidy floors, restart and
fixed-key roots in tests. Freshly generated keys yield distinct roots.

The synthetic block identifier is SHA-256 of this unpadded sequence, with
all multibyte integers little endian. It is separate from a CometBFT hash.

1. ASCII QBTC/QNR2/fixture-block, one zero byte, network ID and parent
   application root (32 bytes each).
2. Height u64, Unix seconds i64, nanoseconds u32, vote count u32.
3. Each vote's address (20 bytes), power u64 and CometBFT flag u8.
4. Transaction count u32, then each wire length u32 and full signed wire.
