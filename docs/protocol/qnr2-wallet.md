# QNR2 wallet queries and fixed-set light verification

[Issue 204](https://github.com/qubitcdev-code/QBTC/issues/204) |
[Tree](qnr2-tree.md) | [Finality](qnr2-finality.md) |
[Transfers](qnr2-transfer.md) | [Live owner queries](qnr2-follow.md)

## Scope and trust

Use a fresh, isolated QNR2 lab network. Obtain the exact manifest and a
trusted digest separately from the RPC endpoint. Derive chain identity, app
version, consensus parameters and four equal ML-DSA-65 validators from the
pinned manifest. A client can authenticate one checkpoint without storing
block history. This assumes the original fixed validator set continues to
satisfy the quorum trust assumption. It provides no validator rotation,
independent execution, fork discovery or guarantee of the latest tip.
The optional [live owner index](qnr2-follow.md) adds independent
execution from a pinned snapshot for local discovery.

Use the existing local CometBFT RPC. Keep signing material on the client.
Only signed transactions are eligible for broadcast. Admission alone cannot
prove confirmation. Queries are visible to the RPC operator, including any
links between requested outpoints. There is no public endpoint or change to
consensus, issuance, execution, database formats or tree commitments.

## Outpoint query

Call `abci_query` with path `/qnr2/v1/utxo`, prove set to true, and height
zero for the latest committed snapshot or its exact height H. Data is one to
16 distinct outpoints in request order. Each is a 32-byte QNR2 transaction
ID followed by a little-endian uint32 output index. No count or separators
are present. Reject empty, nonintegral, duplicate and oversized requests.
Use one pinned bbolt read transaction. A pending FinalizeBlock cannot
change the query result. Require H >= 1. Unavailable heights, including
pruned ones, return an error. Never substitute the current tip.

On success the ABCI response has code zero, height H, the exact request
data in Key, and two ordered sequences with one entry per request.

* Value concatenates one-byte tags. Zero means absent. One is immediately
  followed by the 57-byte coin record, containing 16 little-endian amount
  bytes, the ML-DSA-65 condition tag, 32 owner bytes and a little-endian
  uint64 first spend height. Require a positive amount and a positive
  signed-int64 first height. A present output can still be locked.
* Each ProofOps entry uses type `qnr2:utxo:v1`, key ASCII C followed by
  the requested outpoint, and Data containing the tree proof below.

Reject any extra bytes, wrong order, unknown tags or inconsistent fields.
An absence proof does not distinguish a spent output from an output that
never existed. A sum over known, verified outpoints belonging to an owner
covers only those outpoints. The tree does not commit an owner index or
support proof of a complete address balance.

## Tree proof

Use the exact SHA-256 domains and path rules of the QNR2 tree. Concatenate
the following records from root to terminal, without padding.

* A branch is ASCII B, one depth byte, 32 prefix bytes and the two
  32-byte child hashes in left-to-right order.
* A leaf is ASCII L, 32 path bytes and 32 bytes of value hash.

The maximum size is 256 branches and one leaf (25,153 bytes). For each
record check the node digest against the expected digest, starting with
the authenticated root. Reject noncanonical prefixes, empty or identical
branch children, nonincreasing depths, and nodes outside the selected
parent prefix and side. At a matching branch follow the child selected
by the requested path bit. A divergent branch prefix or a leaf at a
different path proves absence. A matching leaf requires the exact value
hash. A present empty value differs from absence. An empty tree proves
absence only with an empty proof. Reject trailing or truncated records.

## Transfer preview

Before submitting, decode only a bounded, canonical QNR2 transfer for the
pinned network. Reject duplicate inputs, invalid amounts, claims and other
wire formats. Obtain one batch proof for the exact ordered inputs at H.
Authenticate it against the signed successor, then use the shared transfer
checks at candidate height H + 1 to evaluate the signed bytes with those
coins. Check ownership, lock heights, witness positions, output values and
positive fee. Report the QNR2 body ID and integer fee only on success.
The client never requires a private key to preview a signed transfer.

A preview cannot reserve the inputs, check the entire historical ID set,
or guarantee admission or inclusion. The tip may already have advanced.
Use a fresh proof after a conflict.

## Signed checkpoints and receipts

After obtaining the proof, wait for the signed header at H + 1. Its
AppHash authenticates execution at H. Verify the requested height, chain,
block and app versions, consensus and validator hashes, proposer, complete
block ID and header digest. Check each of the four slots, including the
address and signature of any signed nil vote and the absence encoding.
Require at least three block votes. Header-only verification relies on
quorum signatures for the block body and time. A client must apply its own
minimum height, freshness and rollback policy. In particular an old valid
proof remains valid at its original height. Keep a previously accepted
checkpoint when a query fails or a successor has yet to arrive.

For receipts use `tx` with prove set to true and the CometBFT hash
SHA-256 of the exact signed bytes. The transaction body ID used to derive
outpoints has a different domain and excludes witnesses. Require the same
bytes in the transaction and proof, the requested hash, the exact index,
and a valid CometBFT inclusion path to the signed DataHash at H. Bound the
transaction count to 1 through 128. Verify both signed headers, increasing
time and the full block-ID link from H + 1 back to H. A valid RPC commit
can contain a different vote subset from the embedded commit. QNR2 always
returns an empty successful ABCI result for each accepted transaction.
Check the supplied result and derive the ordered result commitment for the
proven count, matching LastResultsHash at H + 1. A node without the
necessary retained block or index cannot provide this receipt. Report
unavailability without inferring rejection or resubmitting a transaction.

## Acceptance

Verify membership, absence and changed roots, compressed branch divergence,
malformed paths, duplicate requests and the batch limit. Check a spent
input and a new output at one committed height across preview, commit and
reopen. Reject substituted values, outpoints, manifests and heights, bad
votes and quorum, inconsistent headers, changed transaction or result
proofs, and missing successors. Exercise the client against a non-signing
observer on the isolated lab network.

## Replay a sustained transfer archive

Use the full five-minute [sustained test](../testing/qnr2-sustained.md)
and its externally recorded manifest SHA-256. First run the signed
archive verifier and the independent fee and timing checks. Set ARCHIVE
to the absolute path of the evidence directory and PIN to the separately
recorded digest. Supply both inputs to avoid skipping this optional test.

```sh
QBTC_LIGHT_ARCHIVE="$ARCHIVE" QBTC_LIGHT_PIN="$PIN" \
  go test -tags devnet_integration -count=1 -timeout=15m -v \
    -run '^TestLightSustainedArchive$' ./internal/qledger
```

The full node side must reexecute the archive and match each subsequent
AppHash and results hash. The light verifier receives only signed header
pairs and individual proofs. Check the complete ordered result list, including fields omitted by the
engine hash. Verify the actual execution result, transaction and position
of every one of the 33,000 transfers. Reopen the replayed application, request
all created outpoints in batches of up to sixteen and compare them with
the independently tracked one-input, one-output history. Require exactly
1,024 present outputs with the expected values, owners and first heights,
and 31,976 proven absences. This checks proofs at a populated checkpoint.
It does not measure proof throughput during consensus.
