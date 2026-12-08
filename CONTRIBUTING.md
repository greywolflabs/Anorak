# Contribution Guidelines

This document explains how to contribute to Anorak. [AGENTS.md](AGENTS.md) is the source of the project's coding
rules, for people and AI agents alike; this file explains how contributions reach Anorak and points to the topic
guides.

| Topic                  | Document                                                         |
|:-----------------------|:-----------------------------------------------------------------|
| Project rules          | [AGENTS.md](AGENTS.md)                                           |
| Contributor agreement  | [CLA.md](CLA.md)                                                 |
| Setup and requirements | [docs/build-setup.md](docs/build-setup.md)                       |
| Development workflow   | [docs/development.md](docs/development.md)                       |
| Build from source      | [docs/build-source.md](docs/build-source.md)                     |
| Running the tests      | [docs/testing.md](docs/testing.md)                               |
| Frontend guidelines    | [docs/guidelines-frontend.md](docs/guidelines-frontend.md)       |
| Backend guidelines     | [docs/guidelines-backend.md](docs/guidelines-backend.md)         |
| Refactoring            | [docs/guidelines-refactoring.md](docs/guidelines-refactoring.md) |
| Upstream Gitea merges  | [UPSTREAM.md](UPSTREAM.md)                                       |

## How the public repository works

Anorak is developed in a private development repository. Each release is published to the public repository,
[greywolflabs/Anorak](https://github.com/greywolflabs/Anorak), as one commit on `main`. So the public repository has
no history between releases, runs no workflows, and its pull requests are never merged there: the next release would
replace them.

Instead, a maintainer carries each accepted pull request over to the development repository, keeping you as the
author of your commits, and then closes your pull request with a note that the next release brings it. Your change
appears in the public repository with that release.

## Issues and pull requests

Open issues and pull requests in [greywolflabs/Anorak](https://github.com/greywolflabs/Anorak), with pull requests
against `main`. Search the existing issues first, and discuss a larger change in an issue before you build it.

Report security issues privately as [SECURITY.md](SECURITY.md) describes, never in a public issue.

The public repository holds no `.github/workflows` files, so a change to the project's CI can't come as a pull
request: describe it in an issue instead.

## Contributor License Agreement

Before a contribution is carried over, its author accepts the [Contributor License Agreement](CLA.md). It lets
GreyWolf Labs, which owns Anorak, use, relicense and sell your contribution together with the rest of Anorak, while you
keep your copyright and Anorak stays under the MIT License.

To accept it, tick the agreement box in the pull request form and fill in your full name and GitHub login, and the
company if you contribute for one (you must then be authorized to accept for it). Everyone else whose commits are in
the pull request accepts it with a comment on the pull request:

```
I agree to the Anorak Contributor License Agreement, version 1.0. Full name: <name>. Company: <company or none>.
```

One acceptance covers your later contributions too. A pull request whose authors haven't all accepted the agreement
is not carried over.

## Project rules

[AGENTS.md](AGENTS.md) holds the rules every change follows, among them:

- Conventional Commits for commit messages and PR titles, plus Gitea's `enhance` type for user-facing enhancements;
- an `Assisted-by: AGENT_NAME:MODEL_VERSION` trailer on commits an AI agent helped with;
- minimal PR descriptions, with screenshots for UI changes;
- new commits and a normal push to update a PR, never a rewritten history;
- few, short comments that explain why;
- the fewest, fastest tests that cover the behavior;
- `make fmt` after Go edits, and the lint targets (`make lint-go`, `lint-js`, `lint-css`, `lint-templates`) for what
  changed.

Read it before your first change, since it is what reviews check.

## Where code goes

Anorak's own code lives in `services/anorak`, `models/anorak` and `modules/anorak`. Changes to files that come from
Gitea stay wiring only, and each one is listed in [UPSTREAM.md](UPSTREAM.md), so newer Gitea releases keep merging
cleanly.

## Copyright

New code files use the standard copyright header:

```
// Copyright <current year> GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT
```

Files that came from Gitea keep their Gitea copyright line, also when you change them.

## Testing

The public repository runs no checks on pull requests, so run the linters and the tests for what you changed before
you open one. See [docs/testing.md](docs/testing.md) for the unit, integration, end-to-end and migration tests. The
project's CI runs on your change once a maintainer carries it over.

## Translation

Only [the English locale](options/locale/locale_en-US.json) is edited in this repository; the other locales are
synced automatically.

## License

By contributing, you agree that your contribution is licensed under the [MIT License](LICENSE) and under the
[Contributor License Agreement](CLA.md).

## Carrying a pull request over

For maintainers, in a checkout of the development repository:

1. Check that every commit author in the pull request has accepted the agreement: the form's box with full name and
   GitHub login for its author, a comment for anyone else. Review the change like any other; it is outside code.
2. Apply its commits on a branch from `develop`, keeping each commit's author, and add the agreement to every commit:

   ```bash
   git switch -c carry/pr-N origin/develop
   curl -fsSL https://github.com/greywolflabs/Anorak/pull/N.patch | git am
   git rebase origin/develop --exec \
     'git commit --amend --no-edit --trailer "CLA: 1.0 https://github.com/greywolflabs/Anorak/pull/N"'
   git log --format='%an <%ae> | %(trailers:key=CLA,valueonly) | %s' origin/develop..
   ```

   The last command lists every carried commit with its author and agreement; each one needs both.

   When the patch doesn't apply (merge commits, conflicts), make one commit with `--author` set to the pull request's
   author and a `Co-authored-by:` trailer for each other author, plus the `CLA:` trailer.
3. Open a pull request to `develop` as usual, and copy each acceptance (name, GitHub login, company, version) into its
   description, so the record stays with the development repository.
4. Once it is merged, close the public pull request with a note that the next release brings it.
