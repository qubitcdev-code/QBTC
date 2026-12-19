# QNR2 retained snapshot capacity

[Issue 236](https://github.com/qubitcdev-code/QBTC/issues/236) |
[Portable file](qnr2-snapshot.md) | [Retention](qnr2-retention.md)

## Scope

The optional offline `qnr2-node snapshot-window` command measures
space for a *particular* signed suffix of one disposable local home.
Use `--experimental`, `--home`, a separately recorded `--manifest-pin`
and `--height H`. Supply `--source-pin` when opening a recovered
compact database. Use the same source selection as export. Do
not accept an output file, an import digest or a network endpoint.
Do not start a signer, publish a snapshot or select a different base.

## Trusted inputs and range

Require the same stopped engine and audited application as offline
export. Hold the source at its stable tip T. Require H through T in
the local engine, H positive and at or above the application base,
and 1 <= T - H <= 79. Check startup alignment and the entire signed
tail, local decisions, requests and ABCI results as for export. Check
each successor against the journal height, block hash, time and
transaction root, including at the tip. For
a restored base use the pinned application and honor its original
successor block ID. A pending block, absent decision or unverifiable
link is an error. A remote file or a stale inspection report cannot
substitute for a local engine.

Only heights H through T - 1 have a checked successor in this range.
List all of them in increasing order. Measure every height because
file size need not be monotone. Never assume a gap is recoverable by
using a different height. Invalid options, cancellation, a bad source
or failed checks produce no successful report. Validate everything
and close the application before writing JSON.

## Accounting

The following formulas describe default v1/v2 exports. For
[`--paged`](qnr2-paged-snapshot.md), add eight bytes of framing
and charge 32 bytes per ID. Check the base limit separately from
the total file limit. Also require a fitting permanent ID count.
Report `max_permanent_ids`, per-row `fits_ids` and version 3
for fitting rows. The selected format applies to the whole scan.

Size the audited tip once. Work backwards using the exact committed
rows. Undoing a transfer removes one permanent ID and its outputs,
and restores its inputs. Undoing a reward claim removes one ID and
one coin. Same-block creation and consumption cancel in the net coin
count. Reverse a block only to calculate the preceding height. Keep
the real ledger, its indexes and journal unchanged.

For each height h, use the actual length of the protobuf successor
at h + 1 and the exact journal row at h. The fixed framing, including
the count, is 16 + 32 + 8 + 4 + 32 + 4 + 64 + 4 = 164 bytes.
The unique monetary header takes 421 more bytes. Each ID takes 34
bytes and each live output takes 94. Count grants and spent IDs.
Use checked integer arithmetic. The record count is IDs plus coins
plus one. The same version threshold and inclusive limits apply as
in [snapshot export](qnr2-snapshot.md).

## Output and acceptance

Report the chain, manifest digest, tip, byte and live coin limits,
the measurements and `latest_fitting_height`. Each row has its
height, signed application and results hashes, the certificate and
journal lengths, IDs, live coins, record count, required bytes and
separate byte and coin fit flags. A fitting row also reports the
portable version. An over-limit row has no portable version.
A valid report with no fitting height succeeds with a null latest
height. Never report a size estimate as an exported file or a pin.

Compare rows with exact exports and independent inspections, including
a restored source, signed empty blocks, spends and claims. Test the
first and last permitted gaps, both sides of each size limit, a
version transition, a nonmonotone window and no fitting height.
Show that failure to export an oversized state leaves the source
usable, and replay from an earlier pinned checkpoint still verifies
the same suffix. A fitting row cannot guarantee free disk space,
future availability or successful publication. Continue to require
all ordinary export, pin, recovery and startup checks.
