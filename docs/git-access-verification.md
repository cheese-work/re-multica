# Git access verification

This draft records a bounded GitHub App access check.

- Clone and fetch use the installation token through a Git credential helper.
- Push targets a dedicated verification branch, leaving the default branch unchanged.
- Pull request creation uses the same repository-scoped App identity.

No application behavior changes. This verification document does not need to be merged.
