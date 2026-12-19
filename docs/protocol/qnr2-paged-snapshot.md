# Paged QNR2 application snapshots

[Issue 238](https://github.com/qubitcdev-code/QBTC/issues/238) |
[Existing format and trust model](qnr2-snapshot.md) |
[Capacity report](qnr2-snapshot-window.md)

## Selection

An offline operator can select `--paged` for `snapshot` and
`snapshot-window` in the isolated QNR2 lab. This selects version 3
even for a small state. Without that option the existing v1/v2
selection, limits and output bytes are unchanged. An ordinary oversized
export must still fail. Never change formats on failure.

Readers use the magic and an independently trusted SHA-256 of the
entire file. A caller who supplies an existing pin must get that exact
checkpoint or an error. Use the same manifest, successor, application,
engine, journal, decision, fork and activation checks as v1/v2. Include
the full state, spent IDs and genesis IDs. Never sign, roll back a
signer, expose public sync, or change consensus or wallet proof rules
as part of this format.

## Canonical bytes

The base starts with the 16 bytes `QNR2/SNAPSHOT/3` and a zero
terminator included in those 16 bytes. The next two little-endian
uint32 fields are the total base length (including the 24 bytes so far)
and the permanent ID count. The remainder of the base is the existing
encoding from Manifest through Record count inclusive, then every C
record and the unique H record. The record count includes all IDs.
Use canonical v1/v2 record widths, field limits and strict key order.

Immediately after the base, store every permanent ID in increasing
binary order as exactly 32 bytes, excluding its constant key prefix I
and constant value 1. A page contains 32,768 IDs (1 MiB). Only the
last page can be shorter. Derive the number of pages and their exact
lengths from the ID count. There are no separators, padding, extra
page headers, alternative encodings or trailing bytes. Recreate each
33-byte I key and its one-byte value for tree and monetary checks.
Verify strict ordering across pages and all coin and genesis references.

The base is at most 32 MiB, including at most 262,143 live coins.
There must be 1 through 2,097,152 IDs in 1 through 64 pages. Require
the exact file length to equal the base length plus 32 times the ID
count, at most 96 MiB. Bound lengths and counts before allocation and
validate counts against the available bytes. A fitting report requires
all limits, including the independent ID budget. The byte ceiling alone
does not predict remaining ID capacity.

## Storage and resource bounds

Keep the original `QNR2/snapshot/1` database bucket as a profile
marker. A paged database stores the exact base under ASCII `paged`
and the exact ID pages under the ASCII byte `P` followed by the
zero-based page number as a big-endian uint32. Reject a mixture with
`portable`, nested buckets, gaps, extras and wrong page sizes. Recheck
the independent file digest over the base followed by every page in
order on reopen. Old readers must reject these databases even at
height one. Keep original full and restored sources separate.

Allow at most 2,359,296 reconstructed records and 100 MiB of logical
tree records (32 MiB plus 64 times 32,768 times 34 bytes). The digest
array for sorting can use up to 144 MiB. These are component budgets.
Input storage, live owners, database mappings and full audits consume
additional memory. Keep the old byte and record budgets on all existing
tree entry points. Commit a candidate only after the normal independent
root and state audits. Publish durably without overwriting.

## Acceptance

Compare a signed export with a full replay, a pinned re-open, another
export, a read-only wallet and a following wallet. Compare file lengths
with the retained window. Exercise full and short pages, the page count
limit, strict ordering, wrong pins, re-pinned invalid input, damaged
stored pages, failure before publication and recovery from a stopped
home. Demonstrate an actual state beyond both the v2 byte bound and
the old reconstruction count bound. Distinguish measured behavior
from the hard maxima. Keep v1/v2 fixtures and their digests unchanged.
