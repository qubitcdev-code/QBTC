# Concurrent QNR2 workload

[Issue 198](https://github.com/qubitcdev-code/QBTC/issues/198). Fresh local
networks only. No new validity rule, fee floor or issuance. Schedule one
presigned transfer per independent grant, evenly spaced at 10, 50 or 100
per second for 30 seconds. Five seconds is a smoke profile. Use a maximum
of 32 concurrent RPC calls. Never replace a transaction after a timeout.
Each transfer pays 8, 16 or 32 atoms, rotating by zero-based grant index.
Send the remaining value to slot 1, 2 or 3. Payout slots follow the manifest.

Start the monotonic clock only after signing and synchronization. Record
per-transaction SHA-256 and microsecond offsets for send, acknowledgement,
observed signed inclusion and verified execution via the signed successor.
Record explicit rejection separately from transport uncertainty. Count
confirmations within the offer window and after draining separately. A
verified observer may lag consensus. These measurements include client,
RPC and verification work. They are not a production capacity guarantee.

End after every expected spend has a signed successor or the drain limit
is reached. Reject duplicates, unknown transfers or a mismatched receipt.
Require complete delivery for a successful run. Retain the five signed
successors, recovered roots, fee-class measurements, issued and burned
amounts, CPU, memory, log and storage samples. Independently reproduce
the transaction bodies, totals, per-slot credits and balances from genesis.
No claims are required for a transfer-only benchmark. Preserve the mixed
workload's claim requirement on its single-grant profile.

The elapsed time includes the final RPC worker join. A late acknowledgement
can increase drain time even after the last signed successor arrives.
