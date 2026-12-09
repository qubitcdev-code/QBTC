# Assemble a shared QBTC testnet genesis

Start with a verified [signed wire v2 candidate](https://github.com/qubitcdev-code/QBTC/blob/main/docs/testing/public-testnet-readiness-v2.md). If the archive includes `scripts/assemble-testnet-genesis.py`, run these commands from the archive root. With an older archive, run them from a reviewed source checkout containing the assembler and set `candidate` to the verified archive's extraction directory.

This procedure prepares public configuration offline. Each validator operator should [generate its own identity](testnet-validator.md#provision-identities) and retain its local private files and signing state.

## Collect the public inputs

Obtain one `validator-public.json` from each of the four operators and confirm their peer endpoints separately. Use a DNS name, IPv4 address, or bracketed IPv6 address with an explicit TCP port. Confirm that each endpoint is reachable from the other operators before the shared launch. The assembly command validates the format and checks for duplicates without connecting to the endpoints. IPv4-mapped IPv6 addresses are normalized to their IPv4 form.

Agree on the UTC genesis time, in whole seconds, and the test wallet allocations. Save allocations as a JSON array with `owner_id`, `condition_type`, and `amount` fields. Use condition type `1` and atomic-unit amounts as decimal strings. Obtain each owner ID from its independently provisioned wallet. Allocation order is part of genesis and must remain the same.

Combine the public inputs. Set `genesis_time` to the agreed timestamp and replace the example endpoint names with the operators' addresses.

```sh
jq -n --arg time "$genesis_time" \
  --slurpfile allocations allocations.json \
  --slurpfile a validator-a.json --slurpfile b validator-b.json \
  --slurpfile c validator-c.json --slurpfile d validator-d.json \
  '{genesis_time:$time, allocations:$allocations[0], operators:[
    {identity:$a[0],endpoint:"node-a.example.org:26656"},
    {identity:$b[0],endpoint:"node-b.example.org:26656"},
    {identity:$c[0],endpoint:"node-c.example.org:26656"},
    {identity:$d[0],endpoint:"node-d.example.org:26656"}
  ]}' > roster.json
```

The parameter source is a reviewed wire v2 manifest. From the verified archive root, set `candidate="$PWD"`. The script takes the protocol version, initial height, and consensus parameters from the parameter source. The roster supplies the launch time, allocations, and validator identities.

```sh
python3 scripts/assemble-testnet-genesis.py \
  --bin "$candidate/qbtc-node" \
  --roster roster.json \
  --params-from "$candidate/genesis/testdata/devnet-v2.json" \
  --output handoff
```

The output is a new directory containing `testnet-manifest.json`, the validated engine file `genesis.json`, `peer-plan.json`, and `handoff.json`. The handoff records the node version and revision, engine chain ID, and SHA-256 digests of the manifest, engine genesis, and peer plan. Operator ordering can change in the input roster. The tool sorts consensus keys for genesis and node IDs for the peer plan. Replacing an endpoint changes the peer plan independently of the manifest.

## Verify and rehearse

Review the public inputs and agree on the same manifest and peer-plan digests through a trusted channel. Each operator can compare its own public identity and endpoint to its entry and rerun the command in a new output directory. Add the following arguments using the agreed digest values:

```sh
python3 scripts/assemble-testnet-genesis.py \
  --bin "$candidate/qbtc-node" \
  --roster roster.json \
  --params-from "$candidate/genesis/testdata/devnet-v2.json" \
  --output verified-handoff \
  --expected-manifest-sha256 "$manifest_sha256" \
  --expected-peer-plan-sha256 "$peer_plan_sha256"
```

Compare the resulting chain ID and engine-genesis digest with the agreed handoff. Install the verified engine genesis in the new validator home's `config/genesis.json`. Use that validator's `peers` string from `peer-plan.json` with `qbtc-node start --validator`. Use `observer_peers` for a fresh [non-signing observer](testnet-observer.md). Keep the validator's generated key, P2P identity, and signing state in its own home throughout startup and recovery.

Record the [authenticated transfer](testnet-transfer.md) and [deployment measurements](testnet-deployment-measurements.md) against the agreed manifest and a separate observer. A disposable private rehearsal validates the procedure and leaves independent-host evidence and the public activation decision open under [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24).
