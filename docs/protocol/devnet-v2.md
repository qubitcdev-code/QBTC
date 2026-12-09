# QBTC Devnet Wire Version 2

Wire version 2 fixes QBTC's decimal precision at 18 places. It uses the [wire v1 devnet specification](devnet-v0.1.md) with the changes defined below. The [proposal and acceptance criteria](https://github.com/qubitcdev-code/QBTC/issues/36) record the design and rationale.

## Monetary amounts

- One QBTC is exactly 1,000,000,000,000,000,000 atomic units. The smallest positive amount is 0.000000000000000001 QBTC.
- Every consensus amount is an unsigned 128-bit integer encoded as exactly 16 little-endian bytes. The monetary bound is 92,233,720,368,547,758,070,000,000,000 atomic units. A network's initial supply is the sum of its genesis allocations. Mainnet issuance policy is specified independently.
- Check allocations, input and output totals, fee subtraction, and cumulative burned fees against that bound before committing any changes. Output amounts must be positive. A fee may be zero. Unspent outputs plus cumulative burned fees must equal the genesis supply.
- JSON and RPC encode atomic amounts as strings of ASCII decimal digits. Allow `"0"` where zero is valid. Reject numeric JSON values, leading zeros, signs, exponents, decimal points, and amounts above the bound. The CLI accepts exact atomic-unit flags for transfers. Its `amount` command uses integer arithmetic to parse and display QBTC amounts and rejects more than 18 fractional digits.

## Network, encoding, and authorization

Set the transaction wire version, manifest `protocol_version`, CometBFT `consensus_params.version.app`, ABCI `Info.AppVersion`, and the application database schema version to 2. A node must validate its manifest, stored consensus network, and application database before loading a consensus signer. A ledger from a different schema or network is rejected.

The transaction body changes only its version and output encoding. Each output is 49 bytes: a 16-byte amount, a one-byte condition type, and a 32-byte owner ID. The body length is `38 + 36 * input_count + 49 * output_count`. The full length is `38 + 5297 * input_count + 49 * output_count`. A transaction with 16 inputs and 16 outputs is 85,574 bytes. Inputs, witness encoding and order, transaction counts, and block limits retain their v1 definitions.

| Purpose | Domain |
| --- | --- |
| Network identity | `QBTC/NETWORK/v2\0` |
| Genesis outpoints | `QBTC/GENESIS/v2\0` |
| Transaction body ID | `QBTC/TXID/v2\0` |
| Spend message | `QBTC/SPEND/v2\0` |
| ML-DSA-65 context | `QBTC/TX/v2` |
| Owner ID | `QBTC/OWNER/v1\0` |
| Application state commitment | `QBTC/STATE/v2\0` |
| Durable replay batch hash | `QBTC/STORE/BLOCK-DATA/v2\0` |

The spend preimage contains the domain, exact v2 body, uint32 little-endian input position, and the 49-byte previous output. The transport ID remains SHA-256 over the exact submitted bytes.

## Application commitment and persistence

The v2 AppHash preimage is the state domain followed by the 32-byte network ID, uint64 little-endian execution height, uint128 little-endian cumulative burned fees, uint64 little-endian UTXO count, and the ordered 85-byte UTXO records. Each record contains a 36-byte outpoint and a 49-byte output. Sort by raw transaction ID, then by numeric output index.

The durable replay batch hash uses the v2 replay domain followed by each transaction's uint32 little-endian byte length and its exact bytes in block order. The ledger persists schema, genesis supply and burned fees, the UTXO changes, and replay metadata in the same atomic commit. Validate byte-for-byte replay before returning the durable result again. Finality and execution continue to use the signed successor's AppHash and results hash.

## Local transition and verification

Start v2 with new genesis and separate node homes. Use a v1 binary and its original manifest to verify v1 history. For a future disposable fixture carrying v1 balances, convert each authenticated unspent amount by multiplying its old atomic units by 10,000,000,000 with checked arithmetic. Allocate only those converted spendable amounts. Past burned fees remain part of v1 history.

The [local acceptance instructions](../testing/devnet-v2-precision.md) exercise the current node binary on four fresh validators and an observer.
