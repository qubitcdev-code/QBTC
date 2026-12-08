# QBTC testnet node package

The testnet package contains a build of `qbtc-node`, `BUILD-INFO.json`, the project license, third-party license and notice files, and the three operator guides for validator setup, observer sync, and test transfers. Packages target Linux amd64 and Apple Silicon macOS. A separate SHA-256 checksum accompanies each archive. The version identifies a testnet candidate. Network activation requires a separate manifest and operator decision.

## Verify and extract a candidate

Obtain the version, reviewed full source revision, and GitHub Actions run URL from the candidate record. Download the archive for the host and its corresponding `.sha256` file. The following verifies a macOS archive. Substitute the Linux filename as appropriate.

```sh
archive=qbtc-node-v0.1.0-testnet.1-darwin-arm64.tar
revision=FULL_REVIEWED_SOURCE_COMMIT
shasum -a 256 -c "$archive.sha256"
gh attestation verify "$archive" --repo qubitcdev-code/QBTC \
  --signer-workflow qubitcdev-code/QBTC/.github/workflows/testnet-package.yml \
  --source-ref refs/heads/main --source-digest "$revision" --deny-self-hosted-runners
tar -xf "$archive"
cd "${archive%.tar}"
./qbtc-node version
```

Compare the reported version and revision to the verified candidate record. Package checksums detect changes to bytes. The [GitHub attestation](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations) ties those bytes to the repository, workflow, and source revision. A pull request build supports contributor testing. A successful packaging workflow dispatched from `main` produces signed attestations for operator candidates.

Use the [validator guide](testnet-validator.md) or [observer guide](testnet-observer.md) to configure the unpacked binary. Continue with the [test transfer guide](testnet-transfer.md) to send test funds and verify the finality evidence. Use a dedicated data directory and a separately verified network manifest.

## Rebuild the archive

Use Git and Python 3 with the Go toolchain configured in the package script. The script selects Go 1.27.4 and uses the committed module checksums. Run from the repository root.

```sh
revision=FULL_REVIEWED_SOURCE_COMMIT
git switch --detach "$revision"
python3 scripts/package-testnet.py --version v0.1.0-testnet.1 --source "$revision" \
  --target darwin-arm64 --output /tmp/qbtc-package
```

The build exports the specified commit into a temporary directory, sets the version and revision in the executable, and writes a deterministic tar archive. The job builds the same revision twice and compares both archives. It then verifies the checksum, extracts the package, and runs that exact executable in a local four-validator network with a separate observer.

## Record evidence before activation

Associate these records with the candidate and network manifest.

| Gate | Evidence |
| --- | --- |
| Package and provenance | Full Git revision and Actions run URL, SHA-256 values for both archives, and successful provenance verification |
| Packaged binary rehearsal | CI logs for both platforms with the transfer hash, height, AppHash, results hash, output and fee assertions |
| Recovery and availability | Results for the required [devnet acceptance cases](https://github.com/qubitcdev-code/QBTC/blob/main/docs/testing/devnet-acceptance-v0.1.md), including outstanding fault scenarios |
| External setup | Four public ML-DSA-65 validator keys, P2P node IDs and reachable addresses, an agreed manifest with its network ID, and funding for a disposable test wallet |
| Independent operation | An external operator starts from the candidate, syncs from genesis, submits a test transfer, and verifies the exact hash, AppHash, and result hash from a separate observer |

Retain a candidate until these records have been reviewed. Public-network activation and any release tag are separate actions.
