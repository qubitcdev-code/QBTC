# QBTC testnet node package

The testnet package contains a build of `qbtc-node`, `BUILD-INFO.json`, licenses and notices, and operator guides for validator setup, observer sync, and test transfers. Wire v2 packages also include the sample v2 genesis manifest and the transfer evidence collector. Packages built from revisions that include shared-genesis assembly also include the assembler, the [shared-genesis guide](testnet-shared-genesis.md), and the [deployment measurements guide](testnet-deployment-measurements.md). Packages target Linux amd64 and Apple Silicon macOS. A separate SHA-256 checksum accompanies each archive. Network activation requires a separate manifest and operator decision.

## Verify and extract a candidate

For `v0.2.0-testnet.5`, use the [testnet.5 verification and extraction procedure](https://github.com/qubitcdev-code/QBTC/blob/main/docs/testing/testnet-5-provenance.md#verify-and-extract-the-archives). It pins the recovery workflow and identifies the archive source and signing workflow commits separately.

### Candidates built by the standard package workflow

Use the version, full source revision, and GitHub Actions run ID from the [wire v2 readiness record](https://github.com/qubitcdev-code/QBTC/blob/main/docs/testing/public-testnet-readiness-v2.md) or the [wire v1 record](https://github.com/qubitcdev-code/QBTC/blob/main/docs/testing/public-testnet-readiness.md). Sign in to GitHub to download the workflow artifact. Read access to the repository is sufficient. The example selects macOS on Apple Silicon. Use `linux-amd64` for Linux on x86-64.

```sh
version=RECORDED_CANDIDATE_VERSION
revision=FULL_REVIEWED_SOURCE_COMMIT
run_id=RECORDED_ACTIONS_RUN_ID
target=darwin-arm64
artifact="qbtc-node-$version-$target"
archive="$artifact.tar"
download_dir=$(mktemp -d)
gh run download "$run_id" --repo qubitcdev-code/QBTC \
  --name "$artifact" --dir "$download_dir" &&
  cd "$download_dir" &&
  shasum -a 256 -c "$archive.sha256" &&
  shasum -a 256 "$archive"
```

Continue only if the checksum check passes and the reported SHA-256 matches the readiness record. Verify the attestation before extracting the archive.

```sh
gh attestation verify "$archive" --repo qubitcdev-code/QBTC \
  --signer-workflow qubitcdev-code/QBTC/.github/workflows/testnet-package.yml \
  --source-ref refs/heads/main --source-digest "$revision" --deny-self-hosted-runners &&
  tar -xf "$archive" &&
  cd "${archive%.tar}" &&
  ./qbtc-node version
```

Compare the executable version and revision to that record after extraction. Package checksums detect changes to bytes. The [GitHub attestation](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations) ties those bytes to the repository, workflow, and source revision. A pull request build supports contributor testing. A successful packaging workflow dispatched from `main` produces signed attestations for operator candidates.

Workflow artifacts expire. If the artifact has expired, request the archived candidate from the maintainers and verify its checksum and attestation against the same readiness record.

Use the validator, observer, and transfer guides from the verified archive. Their commands and amount units match the bundled node. Use a dedicated data directory and a separately verified network manifest.

In a wire v2 archive the [validator guide](testnet-validator.md), [observer guide](testnet-observer.md), and [transfer guide](testnet-transfer.md) are under `docs/testing/`. Run the operator commands from the archive root. To inspect the example engine genesis, run `./qbtc-node genesis --manifest genesis/testdata/devnet-v2.json`. Use the example only to check the manifest format. Use the manifest agreed by the operators when joining a shared network.

### Verify retained archives offline

For wire v2 candidates from the standard workflow with a paired attestation, retain both original archives, both checksum sidecars, and the paired attestation as `candidate.attestations.jsonl`. While online, run `gh attestation download "$archive" --repo qubitcdev-code/QBTC` against one original archive. Save its output bundle under that name. The same signed statement must cover both archives.

Obtain the candidate version, source SHA, exact Actions run attempt URL, and SHA-256 values from the [candidate record](https://github.com/qubitcdev-code/QBTC/blob/main/docs/testing/public-testnet-readiness-v2.md) through a trusted channel. From a trusted online environment, fetch the Sigstore trust roots with `gh attestation trusted-root > trusted-root.jsonl` and transfer that file separately from the archives. Obtain the [verifier script](https://github.com/qubitcdev-code/QBTC/blob/main/scripts/verify-testnet-candidate.sh) from a trusted checkout or through the same trusted channel. [GitHub offline attestation documentation](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/verify-attestations-offline)

From the repository root, or with the path to a trusted copy of the script, verify the retained pair using Bash, GitHub CLI, jq, shasum, and tar. The verification uses an empty GitHub CLI configuration and runs without network access.

```sh
bash scripts/verify-testnet-candidate.sh "$archive_dir" "$trusted_root" \
  "$version" "$revision" "$run_attempt_url" "$linux_sha256" "$darwin_sha256"
```

The verifier checks both expected digests and checksum sidecars, the repository ID, the GitHub-hosted signing workflow and its revision, the source ref and revision, the run attempt, and the two subjects of the same signed statement. It then checks the packaged build metadata. Continue to extraction only after the command succeeds. Run `./qbtc-node version` from the extracted directory and check its version and revision against the candidate record.

## Rebuild the archive

Use Git and Python 3 with the Go toolchain configured in the package script. The script selects Go 1.27.4 and uses the committed module checksums. Use the exact version and revision in the candidate record. The `v0.1.0-testnet.*` series is reserved for wire v1 source revisions. Run from the repository root.

```sh
version=RECORDED_CANDIDATE_VERSION
revision=FULL_REVIEWED_SOURCE_COMMIT
git switch --detach "$revision"
python3 scripts/package-testnet.py --version "$version" --source "$revision" \
  --target darwin-arm64 --output /tmp/qbtc-package
```

The build exports the specified commit into a temporary directory, sets the version and revision in the executable, and writes a deterministic tar archive. The job builds the same revision twice and compares both archives. It then verifies the checksum, extracts the package, checks shared-genesis assembly with the bundled tools, and runs that exact executable in a local four-validator network with a separate observer.

### Sign a locally rehearsed Apple Silicon archive

When a hosted Apple Silicon runner is unavailable, rebuild the reviewed main revision on Apple Silicon with the candidate version. Extract the archive and run the four packaged integration tests documented in the [wire v2 readiness record](https://github.com/qubitcdev-code/QBTC/blob/main/docs/testing/public-testnet-readiness-v2.md#v020-testnet8-validation) against that exact executable and collector. Save the test log and the SHA-256 of the rehearsed archive.

Dispatch the standard package workflow on the same main revision and version. Set `darwin_build` to `cross-build-with-local-rehearsal` and enter the tested archive digest as `local_darwin_sha256`. The hosted Linux job builds the Apple Silicon archive twice, compares the clean builds, checks the extracted guide links, and confirms the archive matches that digest. The Linux package still runs its native integration tests. The paired attestation covers the resulting archives. Retain the Apple Silicon runtime evidence alongside that build record.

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
