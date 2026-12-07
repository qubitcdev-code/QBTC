# QBTC

Bitcoin-inspired. Quantum-resistant. Powered by Proof of Stake.

QBTC is an early-stage Layer 1 blockchain project exploring Bitcoin-inspired UTXO accounting, post-quantum transaction authorization, and Proof of Stake consensus.

## Project status

This repository is being initialized for public research and development. It currently contains project and contribution documentation. A working blockchain implementation, public testnet, production mainnet, and audited security guarantees are future milestones.

## Proposed architecture

- UTXO-based transfers with deterministic validation and persistent state.
- ML-DSA-65 signatures for transaction authorization and validator consensus messages.
- Stake-weighted Byzantine fault tolerant consensus, initially researched with four equal-weight local validators.
- Versioned protocol rules and a public proposal process for future changes.

These are design goals subject to specification, implementation, review, and testing. Public-network staking, issuance, allocation, and upgrade activation rules remain to be specified.

## Initial development milestone

1. Specify the transaction format, signature domains, UTXO validation rules, and genesis configuration.
2. Run four independent local validator processes with equal configured voting power.
3. Confirm a signed transfer and independently verify its commit signatures.
4. Test one-node failure, loss of quorum, recovery, and agreement on block and application-state hashes.

The first local milestone uses a fixed validator set. Dynamic staking, validator admission and exit, and slashing require additional protocol work.

## Participate

Use Issues for reproducible bugs and scoped proposals, and pull requests for changes. Read [CONTRIBUTING.md](CONTRIBUTING.md), [GOVERNANCE.md](GOVERNANCE.md), and [MAINTAINERS.md](MAINTAINERS.md) before contributing. Follow [SECURITY.md](SECURITY.md) for sensitive vulnerability reports.

Initial maintainer: **qubitc_dev**, GitHub account [@qubitcdev-code](https://github.com/qubitcdev-code).

## License

Original project contributions are licensed under the [MIT License](LICENSE). Third-party code retains its applicable license and attribution requirements.
