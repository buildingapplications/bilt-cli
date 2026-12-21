# Release Process

Versions are auto-bumped from conventional commit messages since the last tag.

| Commit prefix | Bump |
|---|---|
| `feat:` / `feat(scope):` | minor |
| `fix:` / anything else | patch |
| `feat!:` / `BREAKING CHANGE` | major |

## Quick release

```sh
task release
```

This runs all checks, computes the next version, and pushes the tag. The Release workflow then publishes
it with goreleaser: the GitHub release, and the formula in homebrew-tap, pushed by the bilt-cli-release app.

## Other commands

```sh
task version       # preview what the next version would be
task release:dry   # test goreleaser build locally, no publish
```

## Versioning

We use [semver](https://semver.org). Pre-1.0: minor = breaking, patch = fixes/features.
