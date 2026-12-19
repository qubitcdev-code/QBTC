# Read-only QNR2 checkpoint checks

[Issue 229](https://github.com/qubitcdev-code/QBTC/issues/229) |
[Offline inspection](qnr2-inspection.md) |
[Owner discovery](../protocol/qnr2-owner-index.md)

## Scope

Offline inspection and historical owner discovery each read the file
once and check the records in memory. Compute the complete canonical
tree without writing a second database. Keep the signed
successor, exact manifest and snapshot digests, canonical file parser,
record budgets, monetary rules and output formats unchanged.

This applies only to the read-only part of the operation. Wallet startup
still requires writable, protected checkpoint storage. A live follower
needs a writable temporary tree for later blocks. Restore and reopen
must continue rebuilding, reading back and auditing the stored tree and
decision index.

## Verification

1. Read and authenticate the bounded input with the normal parser.
   Verify every record width, the exact count and strictly increasing
   raw keys before using the record layout. Require the signed successor
   at H + 1, including the previous block and results commitments.
2. For H = 1, independently reconstruct the pinned genesis tree and
   journal row zero. Check the parent chain digest before accepting H.
3. Reconstruct the entire compressed tree from the original keys and
   values. Sort the derived paths only after checking raw key order.
   Require the exact signed root. Keep two 32-byte digests per record
   for the sort. Bound the count before allocating. Do not cache a
   trusted result or reuse a root from the file as a computed subtree.
4. The strictly ordered I records form a fixed-width suffix. Require
   every genesis ID, including spent grants, and every referenced ID in
   that suffix. Check the value of each ID, the exact monetary header,
   the independent sum over all coins and the usual supply audit. A
   matching root alone is insufficient.
5. Publish a result only after every check succeeds. Invalid input
   yields no report and no wallet index. No request can skip these
   checks or supply a replacement digest for an open wallet.

## Acceptance

- Match independent incremental roots and disk audits, including empty
  and singleton trees. Reject noncanonical keys, malformed counts and
  callbacks that fail or yield extra records.
- Compare successful and failing cases with disk reconstruction, even
  where the root matches a semantically invalid record set. Include a
  changed parent digest at height one with consistent local metadata.
- Verify both read-only paths when the temporary directory is absent.
  Check that stateful followers still need scratch storage. Repeat the
  [snapshot scale tests](qnr2-snapshot.md#capacity-and-compatibility),
  signed restart tests and wallet checks with the same output sets.
- Measure both readers on identical, separately pinned inputs. Check
  the full inspection result and all owner pages for exact agreement.
  Record time, peak memory and temporary database usage independently
  from network performance.

## Reproduce the isolated check

Build the Linux binaries as in the [wallet rehearsal](qnr2-wallet.md#rehearse-discovery-across-checkpoints).
Add `--inspect` to the checkpoint rehearsal to inspect the independent
observer's export in a read-only container without a network, scratch
directory or home. Mount just the two public inputs. Compare the report
with the signed replay at H, including all pool and validator counters.
The exporter's tip can be newer than H. Store the verified inspection
under `inspection` in the local summary. Without `--inspect` the original
rehearsal runs unchanged.

```sh
python3 -B scripts/testnet-docker/qnr2_checkpoint.py \
  --node "$work/node" --load "$work/load" --wallet "$work/wallet" \
  --inspect --evidence "$work/inspected-checkpoint"
```

## Measured read-only operations

Two builds on the same Apple Silicon Mac opened the same two files.
The old build used the temporary database. The new build used the
in-memory check. Both ran with GOMAXPROCS set to 3.
The [inspection fixtures](qnr2-inspection.md#measured-offline-checks)
covered 245,753 outputs at height 132 and 793,024 permanent IDs at
height 15,656. The full JSON reports, paginated wallet responses and
two rejection responses per wallet matched byte for byte. The checks
included 15,362 and 67 pages respectively, each with an empty address.
One inspection and one wallet run per input used a missing temporary
directory with the new build.

Elapsed time is the median of three runs per operation and build.
Each timed wallet run initialized a new checkpoint in a separate
directory. Timing ended at the first accepted loopback connection.
Peak RSS is the maximum over the processes, including page enumeration.
Builds shared the filesystem cache and varied in order. Other workloads
were active. These local observations do not establish a network rate.

| Case | Operation | Old (s) | New (s) | Old RSS (MiB) | New RSS (MiB) |
| --- | --- | ---: | ---: | ---: | ---: |
| Outputs | Inspect | 11.369 | 0.320 | 581.1 | 103.0 |
| Outputs | Wallet | 9.324 | 0.469 | 652.9 | 218.2 |
| IDs | Inspect | 31.719 | 0.659 | 1177.8 | 107.7 |
| IDs | Wallet | 32.069 | 0.583 | 1098.0 | 107.3 |

A separate instrumented build counted completed bbolt WriteAt calls
and their returned byte counts on the temporary tree database only.
Both builds reproduced the same output digests as the timed runs.
The new reader made zero such calls. The first two numeric columns
below show the peak sampled file allocation during the timed runs.
Repeated logical writes can exceed that allocation. These counts
exclude the persistent wallet checkpoint and do not measure SSD wear.

| Case | Operation | Old MiB | New MiB | Old calls | Old bytes written | New bytes written |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| Outputs | Inspect | 197.7 | 0.0 | 146,736 | 2,404,761,600 | 0 |
| Outputs | Wallet | 197.7 | 0.0 | 146,736 | 2,404,761,600 | 0 |
| IDs | Inspect | 445.5 | 0.0 | 1,018,652 | 16,696,066,048 | 0 |
| IDs | Wallet | 445.5 | 0.0 | 1,018,652 | 16,696,066,048 | 0 |

### Recovery and wallet checks

In a new isolated Docker rehearsal, one validator recovered from
height 3. After 50 transfers the read-only inspection at height
14 matched all 24 expected fields. All five durable ledgers matched.
The live wallet agreed with the observer at height 15.
The Linux and macOS inspection reports also matched byte for byte
on the earlier 792,000-transfer checkpoint.

A separate offline wallet replay started at height 15,528 and verified
128 archived blocks containing 6,292 transfers. With block 15,593
unavailable, the verified prefix advanced privately by 64 blocks.
The visible index stayed at its original checkpoint. Supplying the
missing block allowed the same process to finish in 129 block reads
overall. The detached result matched the independently exported
snapshot at height 15,656 across all 1,024 outputs and 67 pages.
The historical index stayed unchanged. Live queries rejected the
expired archive both before and after replay.
