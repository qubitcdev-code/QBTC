# Local QNR2 Docker rehearsal

[QIP 190](https://github.com/qubitcdev-code/QBTC/issues/190) · [Issue 192](https://github.com/qubitcdev-code/QBTC/issues/192) · [Fixture schedule](qnr2-schedule.md)

Rehearse the candidate ledger on four isolated signing homes and a fifth
non-signing observer. All containers run with networking disabled. The host
relays JSON frames over stdin and stdout. This tests deterministic signed
execution, catch-up and durable reopen on a single machine. It does not run
live peer discovery or a CometBFT consensus network, demonstrate independent
operators, or activate any public protocol.

Use a disposable workspace on a Linux Docker host with Python 3.11+ and a
local Docker daemon. On macOS use the local Linux VM and a static Linux
binary for the guest architecture. Run the harness as root in that guest
or with passwordless sudo for Docker. Start from a trusted binary and an
unused evidence path. Do not reuse homes from any other experiment.

## Acceptance

1. Build a scratch image with only the executable. Generate four fresh
   ML-DSA-65 keys in separate private homes. Verify the manifest binds all
   four public keys. Only mount the current home on each invocation.
2. For heights 1 through 8 require identical roots and accounting reports
   from every participating validator. Omit generator index 3 at heights
   3 through 5. Resume from its own persistent home at height 6.
   Keep signatures in public key generation order. The observer independently
   verifies each signed history, including the exact absent slots.
3. Compare every observer result with the signers at that height. Check
   live plus unclaimed plus burned equals gross and that the four cumulative
   subsidy and fee balances less redemptions sum to unclaimed. Only the
   fixture verifier can establish the specific payment schedule.
4. Reopen all five stores with the same final signed frame. Require the same
   height, root and report from each. Do not publish evidence until the
   private homes and tagged image have been cleaned up.

Keep `frame.json` (manifest and signed history) and `validators.json`
(generator-order public keys) together. `heights.json` contains eight
observer replies. `reopened.json` contains the final four validator replies
in generator order followed by the observer. `result.json` records the
executable digest and final root. The summary alone cannot authenticate
a history. Every run uses new keys. Never publish private homes or keys.

## Reproduce

From the repository root in Linux, with the Go toolchain specified in go.mod,
run the following. The harness uses the local Unix Docker socket. To run
from a Mac, cross-build with GOOS=linux and the guest GOARCH, then transfer
the binary and Python script to the VM for the Docker command.

```sh
work=$(mktemp -d)
CGO_ENABLED=0 go build -trimpath -o "$work/lab" ./cmd/qnr2-lab
python3 -B scripts/testnet-docker/qnr2.py --bin "$work/lab" --evidence "$work/evidence"
"$work/lab" verify < "$work/evidence/frame.json"
```

The final command verifies the frame offline. Match its output against the
last entry of `heights.json`. The frame includes the public key order. The
harness also runs this check without mounting any home.

## Local sample

On an arm64 Linux guest on Apple Silicon the returning validator occupied
sorted slot zero. The coordinator repeated its height-six request after
catch-up and obtained the identical signature. All five reopened stores and
the offline macOS verifier agreed at height eight. The independent Python
calculation checked all eight heights. Values below are atoms.

| Height | Live | Unclaimed | Burned | Gross |
| ---: | ---: | ---: | ---: | ---: |
| 5 | 1076 | 19488707577361510 | 21 | 19488707577362607 |
| 6 | 1076 | 19488707577361510 | 21 | 19488707577362607 |
| 7 | 1060 | 19488707577361518 | 29 | 19488707577362607 |
| 8 | 950668662311283 | 18538038915051294 | 30 | 19488707577362607 |

The sample root was
`9be7016d0dc595f4437ee12a08f1b84b8f5758939638842fd2301c97838b337d`.
Fresh keys change the root and may change which slot misses rewards.
Use the deterministic Go vectors for repeatable root comparisons.
See [signed frames](qnr2-schedule-wire.md) for verification and retry rules.
