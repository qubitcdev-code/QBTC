# Build provenance recovery for QBTC v0.2.0-testnet.5

The [original packaging workflow](https://github.com/qubitcdev-code/QBTC/actions/runs/48324851002/attempts/3) built and exercised the Linux archive. Its hosted Apple Silicon job ended before runner assignment. The [recovery workflow](../../.github/workflows/testnet-5-provenance.yml) rebuilds both archives from frozen package source revision `e4e30fd4034f3cf9ed61ecd11097b4caa1139498` using standard GitHub-hosted Ubuntu. It accepts only archives matching the known digests and exercises the Linux archive. The matching macOS archive was separately rebuilt and exercised by the maintainer on Apple Silicon. The GitHub attestation describes the hosted rebuild and the exact artifact bytes.

## Verify the pair

### Verify and extract the archives

Sign in to GitHub and download the archives and build provenance from [run 48356625624, attempt 1](https://github.com/qubitcdev-code/QBTC/actions/runs/48356625624/attempts/1). If you already have the archives and proof files from the maintainer, run the verification commands below in that directory. Keep both archives, their checksum sidecars, `build-inputs.json`, and `candidate.attestations.jsonl` together.

```sh
set -eu
run_id=48356625624
download_dir=$(mktemp -d)
gh run download "$run_id" --repo qubitcdev-code/QBTC \
  --name testnet.5-rebuilt-archives --dir "$download_dir"
gh run download "$run_id" --repo qubitcdev-code/QBTC \
  --name testnet.5-build-provenance --dir "$download_dir"
cd "$download_dir"
```

The workflow commit below identifies the GitHub signer. The signed build inputs identify the frozen archive source commit.

```sh
set -eu
workflow_revision=4e690ae3987756e577c2dcf324a3cefc5a111a2c
shasum -a 256 -c qbtc-node-v0.2.0-testnet.5-linux-amd64.tar.sha256
shasum -a 256 -c qbtc-node-v0.2.0-testnet.5-darwin-arm64.tar.sha256
for file in qbtc-node-v0.2.0-testnet.5-linux-amd64.tar \
            qbtc-node-v0.2.0-testnet.5-darwin-arm64.tar build-inputs.json; do
  gh attestation verify "$file" --repo qubitcdev-code/QBTC \
    --bundle candidate.attestations.jsonl \
    --signer-workflow qubitcdev-code/QBTC/.github/workflows/testnet-5-provenance.yml \
    --source-ref refs/heads/main --source-digest "$workflow_revision" \
    --deny-self-hosted-runners
done
jq -e --arg workflow "$workflow_revision" '
  .version == "v0.2.0-testnet.5" and .workflow_revision == $workflow
  and .package_source_revision == "e4e30fd4034f3cf9ed61ecd11097b4caa1139498"
  and .archive_sha256 == {
    "qbtc-node-v0.2.0-testnet.5-linux-amd64.tar":
      "f6cf1de47853ebabac2f41a7929a5c4d4234994cd36a5902e9dbc0cd5c7f891d",
    "qbtc-node-v0.2.0-testnet.5-darwin-arm64.tar":
      "1aedfc602310ee054ac9ded8807fbe1a2ae1bf3ac50fbd106abfae764c599efb"
  }
' build-inputs.json
```

Choose your platform after verification. The example selects Apple Silicon. Use `linux-amd64` for Linux x86-64.

```sh
set -eu
target=darwin-arm64
name="qbtc-node-v0.2.0-testnet.5-$target"
tar -xf "$name.tar"
jq -e --arg target "$target" '
  .version == "v0.2.0-testnet.5"
  and .revision == "e4e30fd4034f3cf9ed61ecd11097b4caa1139498"
  and .target == $target
' "$name/BUILD-INFO.json"
"./$name/qbtc-node" version
```

The release gate for independent operators remains tracked in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24).
