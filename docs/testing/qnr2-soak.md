# QNR2 guarded local soak

[Issue 199](https://github.com/qubitcdev-code/QBTC/issues/199) follows
[the live workload](qnr2-live.md). Use fresh homes, one private Docker
bridge and no host ports. Four equal validators and an observer run with
a five-second commit timeout. This is a low-rate endurance experiment
on one machine. The shorter 90-second profile is a smoke test only.

## Requirements and acceptance

1. Use a local Linux Docker daemon and a new evidence directory on a
   disk-backed filesystem. Require 12 GiB available on both the work and
   Docker filesystems for the full run (4 GiB for smoke). During execution
   check free space, stop on a 3 GiB reserve violation, bound Docker logs
   and monitor transaction and block archive growth. Log current progress
   to heartbeat.json using atomic replacement. A stopped or stalled run
   cannot report success.
2. Start from the single 100 QBTC mining grant. Follow the four rotating
   destinations and every fifth claim from the live workload. Space daily
   profile submissions at least 30 seconds apart. In smoke, submit again
   after each signed successor to exercise a claim. Record the
   exact signing height for each transaction, independently reconcile the
   claimed target with the balance available then, and confirm every
   transaction via a signed successor.
3. Require 86,400 monotonic seconds in the driver plus continuous host
   supervision. Record the driver duration in soak-duration-ms and
   monotonic submission offsets in SentMS. Sample
   CPU, RSS, Docker memory, log sizes, storage usage and heights at least
   every few minutes during normal operation. Retry unavailable node heights
   up to twice and reject incomplete samples during the run. Report retained
   bytes across each active Docker log and its single rotated sibling. Growth
   is the net change in retained bytes and can be negative after rotation.
   Keep wall-clock timestamps
   for correlation only. Check the two archives for stalls longer than
   240 seconds. Reject gaps over 15 minutes between resource samples,
   including restart and recovery windows.
4. Restart one validator after each of 1, 7, 13 and 19 hours. Observe
   at least 90 seconds stopped after graceful shutdown, signed absences
   and continued block and transaction inclusion. Sample observer heights
   after shutdown and immediately before restart. Count only transactions
   included above the first height with an absent vote for that validator
   and a signed successor by the second height. Require at least one per
   outage for the day profile. Wait for catch-up before
   the next restart and require subsequent commit votes. For smoke use
   one restart after 25 seconds and at least 12 seconds stopped.
5. Use the Go verifier to validate signatures and every execution
   commitment. Independently replay the integer supply arithmetic and
   match all five historical roots from the reopened ledgers. Require
   agreement with the pinned manifest, no missing or duplicate receipts
   and complete observation coverage. A failed verification is not a pass.
6. Keep the manifest, signed decisions, five successors, timing and event
   records, final report and summary outside Git. Never export homes,
   seeds or signing state. Shut down only this run's containers and remove
   its ephemeral bridge, tagged image and private temporary directory.

## Reproduce

Build Linux binaries as in [the live instructions](qnr2-live.md).
Copy qnr2_soak.py, qnr2_live.py and check_qnr2_live.py into the same
guest directory. Use Python 3.11+ and passwordless sudo for Docker on
a dedicated local Linux guest. Reserve subnet 172.29.199.0/24. Keep
the Mac and the guest powered on. Run from a persistent guest session
and monitor heartbeat.json, free space and the exit status separately.

```sh
python3 -B qnr2_soak.py --node ./node --load ./load --evidence ./day
./load verify ./day
python3 -B qnr2_soak.py --verify ./day
```

For smoke use --seconds 90 and a different evidence directory. Offline
verification also needs --seconds 90 to accept that profile. The Python
checks do not authenticate signatures on their own. Pin the manifest
digest externally and run the Go verifier before interpreting a summary.
Timing observations are local evidence. They do not prove independent
operation, public performance or uptime outside the measured interval.
