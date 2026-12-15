# Concurrent QNR2 Docker measurements

[Issue 198](https://github.com/qubitcdev-code/QBTC/issues/198) extends the
[local live profile](qnr2-live.md) with independent signed transfer inputs.
Run each offered rate on a fresh network in an isolated Linux Docker guest.
Use four validators and a non-signing observer. Do not publish ports,
attach existing homes or put signing keys in evidence.

## Experiment

Provision rate times seconds [genesis grants](qnr2-bench-genesis.md). Wait
until all five replicas are within two heights and have committed at least
two blocks. Use a separate driver container to submit through the observer,
then allow the driver to drain and verify signed execution commitments.
Record the selected local policy, issued binary digests, public validator
key order, wall timestamps and monotonic observation offsets. Preserve the
original evidence if a run fails. Only a completed run with five durable
checks counts toward acceptance.

Measure all five node containers before load, approximately every three
seconds during the offer and drain, and after the driver exits. Capture
Docker CPU percentage and working-set memory, process RSS, Docker log bytes,
allocated data-directory bytes and node heights. A zero status height during
load indicates an unavailable or catching-up node. Require all five healthy
again after drain. Storage sampling uses allocated filesystem blocks
including the CometBFT stores and ABCI ledger. It excludes logs, temporary
replay data and coordinator files. Resource samples do not measure continuous
peaks. The first-to-last delta includes drain time and extra empty blocks.

After shutdown, replay signed evidence without network connectivity, compare
the exact accounted report, and independently reopen each ledger against
the manifest to check the common historical root. Preserve the public
manifest digest outside the archive. Host measurements and receipts are
local observations. Verify the signed decisions and independent accounting
before interpreting submitted, included and confirmed rates.

## Reproduction

Use Python 3.11+, Docker with a local Unix socket and root or passwordless
sudo access in the disposable guest. Keep 172.29.198.0/24 free and leave at
least 4 GiB available under the working directory. Keep qnr2_live.py, check_qnr2_concurrent.py
and check_qnr2_live.py next to qnr2_concurrent.py when copying to the guest.
Build static Linux binaries for the guest architecture. Set GOOS=linux and
GOARCH=arm64 when cross-building on Apple Silicon.

```sh
work=$(mktemp -d /var/tmp/qnr2.XXXXXXXX)
CGO_ENABLED=0 go build -trimpath -o "$work/node" ./cmd/qnr2-node
CGO_ENABLED=0 go build -trimpath -o "$work/load" ./cmd/qnr2-load
for rate in 10 50 100
do
    python3 -B scripts/testnet-docker/qnr2_concurrent.py \
        --node "$work/node" --load "$work/load" --rate "$rate" \
        --seconds 30 --policy fifo --evidence "$work/fifo-$rate"
    "$work/load" verify "$work/fifo-$rate"
    python3 -B scripts/testnet-docker/check_qnr2_concurrent.py "$work/fifo-$rate"
done
```

The five-second profile is a smoke test. Use 30 seconds per rate for
comparisons. FIFO is the default. The experimental fair option requires a
node binary supporting the corresponding start flag. The policy remains
local to proposal construction. Compare only runs using the same rate and
duration, and report the measured drain separately from the offered window.
