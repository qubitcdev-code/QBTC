# Local QNR2 signed execution frames

Issue #192. These fixtures are independent of CometBFT and have synthetic
times. Each signer generates a fresh private key inside its own home.
Only use disposable keys. Never use this command with a network key.

The coordinator passes a JSON object with keys (four packed public keys
in generation order), manifest and history. Use standard padded base64
for bytes. Each history entry contains root (lowercase hex) and signatures
(four positions in generation order, empty string for omitted votes).
The signature context is ASCII QBTC/QNR2/lab. Sign SHA-256 of that same
ASCII string, byte zero, network ID, uint64 little-endian height, fixture
block hash and resulting application root. The block binds its parent.
Require all four signatures except for generator 3 at heights 3 through 5,
when the three remaining signatures are mandatory.

Regenerate the manifest, replay all frames on an independent scratch ledger,
check each root and signature, then reconcile the local durable tip with
that history before advancing. Reject stale or conflicting histories.
Only sign the next fixture block after durable application and full audit.
The observer never loads a private key. Offline verification requires a
trusted copy of the public keys for attribution. This harness measures
correctness only. Full replay and audits are outside the ledger hot path.

At height six deliberately discard the returning signer's first response
and repeat the step. For a one-height lead only, reconstruct the next block
from the authenticated prefix, require identical durable root and exact
journal inputs and return the deterministic signature again. An older
prefix or a conflict must fail. JSON is transport only. Verify decoded
bytes and regenerated blocks, never the spelling or order of JSON fields.
