# Releasing

## How a release happens

A push to `main` starts the `release-please` workflow. The tool reads the new commits and keeps one
open pull request, the Release PR. That PR carries the next version number and the new `CHANGELOG.md`
section. The maintainer merges it. The merge is the release: the tool then creates the tag on the
merge commit and a GitHub Release with the same text. No workflow tags any other merge.

## What the number means

The number covers the tool and the wire protocol together. `docs/PROTOCOL.md` §8 gives the wire
meaning of a major and a minor move.

The repository is private today. `release-please-config.json` sets `versioning: always-bump-patch`,
so every release is `0.0.x`, whatever the change type.

`0.1.0` is the first stable release and the go-public release. The maintainer forces it once. He puts
`Release-As: 0.1.0` in the body of the same pull request that sets `versioning` to `default`. After
that release a feature moves the middle digit and a fix moves the last digit.

## PR titles

A pull request title is the release note for that change. Write it as `type(component): description`.

`feat`, `fix` and `perf` release something. `chore`, `ci`, `docs`, `refactor`, `style` and `test`
release nothing. Add `!` after the type to mark a breaking change, for example
`feat(cli)!: rename the flag`.

After `0.1.0`, `feat` moves the middle digit, and `fix` and `perf` move the last digit. `!` also moves the middle digit, until a release reaches `1.0.0`.

A title with no type releases nothing, and the tool says nothing about it. On 2026-09-16 three pull
requests merged with plain-sentence titles (#104, #105, #107). The workflow ran after each merge and
opened no Release PR. The recovery was one more pull request with a typed title. Check the title
before the merge, not after.

## Merges

Squash merge every pull request. The squash commit takes the PR title, so the title reaches the tool.
A merge commit hides the title and gives the tool the branch commits instead.

The repository sets the squash commit title to the PR title and its message to the PR body. This
holds for a pull request with one commit too. Before 2026-10-10 the setting took a one-commit
pull request's commit title. So #221 took its commit's `chore` title and released nothing. A
`BEGIN_COMMIT_OVERRIDE` block in the merged PR body, and a rerun of the workflow, recovered it.

## Review

A Release PR needs no code review. The tool writes every line of it. Read the version number and
the changelog section, then merge.

Branch protection requires no approving review. The project has one maintainer account, and GitHub
does not let the author of a pull request approve it, so a required approval would block every
merge. Each pull request is reviewed before the maintainer merges it, but that review is not a
GitHub approval.

`.github/CODEOWNERS` names the maintainer as the owner of the workflows, the release configuration
and `install.sh`. It does not block a merge on its own. It marks the files where a change alters
how the project is built or released.

## Third-party notices

A release is source only: no compiled `loc` is attached to it. Anything that ships a compiled `loc`
(a release asset, a Homebrew bottle, an installer) must carry `LICENSE` and `THIRD-PARTY-NOTICES.md`
beside it. The CI artifact already does.

`make notices` writes the file from the modules linked into `loc`. The Go tests fail when it is out of
date, so a pull request that adds a module, or changes a licence, commits the new file too.

## Workflow actions

Every action in `.github/workflows/` is pinned to a full commit SHA, with its version in a comment
after it. A tag such as `v4` can be moved to other code; a commit SHA cannot. To update an action,
change the SHA and the comment together. Take the SHA of the commit the tag points to, from the
action's own repository: `git ls-remote <repository> 'refs/tags/<tag>^{}'` gives it for an annotated
tag, and `refs/tags/<tag>` for a lightweight one. An annotated tag's own object is not a commit.

## The token

The workflow reads the secret `RELEASE_PLEASE_TOKEN` of the environment `release`. Only `main` may use
that environment, so a branch that changes the workflow cannot read the secret. It is a fine-grained
personal access token. It is scoped to this repository, with write access to contents, pull requests and issues. It
expires on 2027-09-15.

The default `GITHUB_TOKEN` is not used. A pull request that it opens starts no workflow, so the
Release PR would carry no CI run.

An absent secret fails the workflow with `Input required and not supplied: token`. An expired token
fails it on the first API call. In both cases no Release PR opens until the maintainer puts a new
token in the secret.

## Installing

`./install.sh` builds the newest release tag in a temporary worktree. Your checkout does not change.
`./install.sh --main` builds the checkout's `HEAD`. With no release tag and no `--main`, the script
exits 2 and names `--main`.
