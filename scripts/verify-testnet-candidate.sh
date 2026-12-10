#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 7 ]]; then
  printf 'Usage: %s ARCHIVE_DIR TRUSTED_ROOT VERSION SOURCE_SHA RUN_ATTEMPT_URL LINUX_SHA256 DARWIN_SHA256\n' "$0" >&2
  exit 2
fi

archives="$1"
trusted_root="$2"
version="$3"
revision="$4"
run="$5"
linux_sha="$6"
darwin_sha="$7"
repo=qubitcdev-code/QBTC
linux="qbtc-node-$version-linux-amd64"
darwin="qbtc-node-$version-darwin-arm64"

if ! [[ "$version" =~ ^v0\.2\.0-testnet\.[0-9]+$ && "$revision" =~ ^[0-9a-f]{40}$ &&
        "$run" =~ ^https://github\.com/qubitcdev-code/QBTC/actions/runs/[0-9]+/attempts/[0-9]+$ &&
        "$linux_sha" =~ ^[0-9a-f]{64}$ && "$darwin_sha" =~ ^[0-9a-f]{64}$ ]]; then
  printf 'Use the version, source commit, run attempt URL, and digests from the candidate record.\n' >&2
  exit 2
fi

archives="$(cd -- "$archives" && pwd -P)"
if [[ ! -f "$trusted_root" || ! -s "$trusted_root" ||
      ! -f "$archives/candidate.attestations.jsonl" || ! -s "$archives/candidate.attestations.jsonl" ]]; then
  printf 'The independently obtained trust root and paired attestation bundle are required.\n' >&2
  exit 1
fi

check_archive() {
  local name="$1" digest="$2" actual
  actual="$(shasum -a 256 < "$archives/$name.tar")"
  if [[ "${actual%% *}" != "$digest" ||
        "$(cat "$archives/$name.tar.sha256")" != "$(printf '%s  %s.tar' "$digest" "$name")" ]]; then
    printf 'Archive or checksum sidecar differs from the recorded digest for %s.tar.\n' "$name" >&2
    return 1
  fi
}

check_archive "$linux" "$linux_sha"
check_archive "$darwin" "$darwin_sha"

config_dir="$(mktemp -d)"
trap 'rm -rf -- "$config_dir"' EXIT
for target in linux-amd64 darwin-arm64; do
  name="qbtc-node-$version-$target"
  env -i PATH="$PATH" HOME="$config_dir" GH_CONFIG_DIR="$config_dir" GH_PROMPT_DISABLED=1 \
    gh attestation verify "$archives/$name.tar" --repo "$repo" \
    --bundle "$archives/candidate.attestations.jsonl" --custom-trusted-root "$trusted_root" \
    --signer-workflow "$repo/.github/workflows/testnet-package.yml" \
    --source-ref refs/heads/main --source-digest "$revision" --signer-digest "$revision" \
    --deny-self-hosted-runners --format json |
    jq -e --arg run "$run" --arg linux "$linux.tar" --arg darwin "$darwin.tar" \
      --arg linux_sha "$linux_sha" --arg darwin_sha "$darwin_sha" '
      any(.[].verificationResult;
        (.signature.certificate.sourceRepositoryIdentifier | tostring) == "1487215087"
        and .signature.certificate.buildTrigger == "workflow_dispatch"
        and .signature.certificate.runInvocationURI == $run
        and .statement.predicate.runDetails.metadata.invocationId == $run
        and ([.statement.subject[] | {name, digest: .digest.sha256}] | sort_by(.name))
          == [{name: $darwin, digest: $darwin_sha}, {name: $linux, digest: $linux_sha}])
    ' >/dev/null || {
      printf 'Build provenance failed for %s.tar.\n' "$name" >&2
      exit 1
    }

  tar -xOf "$archives/$name.tar" "$name/BUILD-INFO.json" |
    jq -e --arg version "$version" --arg revision "$revision" --arg target "$target" '
      .version == $version and .revision == $revision and .target == $target
    ' >/dev/null || {
      printf 'Build metadata failed for %s.tar.\n' "$name" >&2
      exit 1
    }
done

printf 'Verified both archives from %s (%s).\n%s  %s.tar\n%s  %s.tar\n' \
  "$run" "$revision" "$linux_sha" "$linux" "$darwin_sha" "$darwin"
