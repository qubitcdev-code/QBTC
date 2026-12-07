# QBTC governance

## Current stage

QBTC is initially maintained by **qubitc_dev**, using the GitHub account **@qubitcdev-code**. This is a sole-maintainer bootstrap stage. The maintainer currently controls repository administration, merging, and releases.

## Repository access

Anyone may read, fork, submit issues, and propose pull requests. Direct write access is limited to explicitly appointed maintainers. Account access must not be shared.

The main branch should require pull requests, resolution of review conversations, and protection against force pushes and deletion. These protections should apply to administrators too. Independent approval and required automated checks will be enabled when reviewers and implementation-specific checks exist.

The owner technically retains the ability to change repository settings. Material changes to access or governance should be recorded publicly with their rationale.

## Decisions and review

Routine changes are discussed and reviewed through pull requests. During the bootstrap stage the sole maintainer may merge their own PR, with validation and unresolved concerns recorded in the PR.

After independent maintainers are appointed, ordinary changes should have at least one independent approval. Consensus, cryptography, and funds-validation changes should have two independent approvals, including a reviewer with relevant expertise. These requirements must be supported by actual available reviewers and repository settings.

## Protocol proposals

Changes to transaction formats, signature algorithms, consensus, issuance, staking, or upgrade activation require a public QBTC Improvement Proposal (QIP). Initially, proposals may be submitted as issues and reviewed documents in this repository.

A proposal should explain motivation, specification, security assumptions, compatibility, test vectors where applicable, and activation or migration behavior. Record objections and their resolution. No voting or activation threshold has yet been adopted for protocol upgrades.

Merging code, publishing a release, and activating protocol rules are separate decisions. Future network upgrades need a documented activation process and adoption by network operators. Block commit thresholds apply to blocks under the active rules.

## Appointing and removing maintainers

Candidates should demonstrate sustained, technically sound contributions and review work. Propose appointments publicly, state the scope of access, and allow at least 14 days for feedback. During bootstrap the initial maintainer records the appointment decision and rationale. Update MAINTAINERS.md and grant only the access required.

Record departures and removal decisions, revoke unused access promptly, and arrange handover. Credible account compromise may require immediate access restriction before a public explanation that avoids disclosing exploitable details.

## Releases and security

Release notes should identify the source commit, validation performed, compatibility implications, and known limitations. Publish checksums and release attestations as executable releases become available. Reproducible builds are a future goal.

Sensitive vulnerabilities use the private channel in SECURITY.md. Security fixes may be coordinated privately, followed by public disclosure when appropriate.

## Policy changes

Change this policy through a pull request with a clear rationale. Repository roles, token ownership, contribution rewards, and validator voting power have separate purposes; none automatically grants another.
