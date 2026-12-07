# Contributing to QBTC

Contributions to design, implementation, review, testing, and documentation are welcome.

## Before making changes

Read the README and governance policy. Search existing issues and pull requests. Discuss substantial protocol changes in an issue before implementing them. Report sensitive vulnerabilities using SECURITY.md.

## Workflow

1. Fork the repository and create a focused topic branch.
2. Make a small, understandable change. Preserve applicable copyright and license notices.
3. Review the diff and perform checks relevant to the change.
4. Open a pull request explaining the problem, resulting behavior, validation, and any limitations.
5. Respond to review feedback. Additional changes may require renewed review.

Do not commit secrets, credentials, private keys, wallet backups, personal data, or generated local chain state.

## Validation

There is currently no node implementation or automated build/test command in this repository. For documentation changes, check links, consistency, and factual claims. Implementation changes must include reproducible build and test instructions as the implementation is introduced.

Changes to transaction validation, cryptography, consensus, or persistence should include tests for the affected behavior and failure cases. Contributors must understand and explain code they submit, including code generated with assistance.

## Review and merge

All changes should use pull requests. During the sole-maintainer stage, the initial maintainer may merge their own PR after documenting validation; independent approval is not yet required. This limitation is public and temporary. External review is welcome.

Once qualified independent maintainers are appointed, review requirements will be strengthened as described in GOVERNANCE.md. A contribution or reward does not automatically confer repository access.

## Licensing and conduct

Submit original contributions under the repository's MIT License. Identify third-party material and its license explicitly. Keep discussion respectful, technical, and focused on verifiable behavior.
