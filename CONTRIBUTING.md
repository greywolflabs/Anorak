# Contribution Guidelines

This document explains how to contribute to Anorak. [AGENTS.md](AGENTS.md) is the source of the project's rules,
for people and AI agents alike; this file points to it and to the topic guides.

| Topic                  | Document                                                         |
|:-----------------------|:-----------------------------------------------------------------|
| Project rules          | [AGENTS.md](AGENTS.md)                                           |
| Setup and requirements | [docs/build-setup.md](docs/build-setup.md)                       |
| Development workflow   | [docs/development.md](docs/development.md)                       |
| Build from source      | [docs/build-source.md](docs/build-source.md)                     |
| Running the tests      | [docs/testing.md](docs/testing.md)                               |
| Frontend guidelines    | [docs/guidelines-frontend.md](docs/guidelines-frontend.md)       |
| Backend guidelines     | [docs/guidelines-backend.md](docs/guidelines-backend.md)         |
| Refactoring            | [docs/guidelines-refactoring.md](docs/guidelines-refactoring.md) |
| Upstream Gitea merges  | [UPSTREAM.md](UPSTREAM.md)                                       |

## Issues and pull requests

Open issues and pull requests in [greywolflabs/Anorak](https://github.com/greywolflabs/Anorak), with pull
requests against `develop`. Search the existing issues first, and discuss a larger change in an issue before you
build it.

Report security issues privately as [SECURITY.md](SECURITY.md) describes, never in a public issue.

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

New code files that you contribute should use the standard copyright header:

```
// Copyright <current year> The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT
```

Files that came from Gitea keep their Gitea copyright line, also when you change them. Afterwards, copyright should only be modified when the copyright author changes.

## Testing

Before submitting a pull request, run the linters and the tests for what you changed. See
[docs/testing.md](docs/testing.md) for the unit, integration, end-to-end and migration tests.

## CI

CI runs only on the project's self-hosted runners: every job is `runs-on: pmox-runner`, never a GitHub-hosted runner.
`tools/check-runners.sh` fails CI otherwise.

## Translation

Only [the English locale](options/locale/locale_en-US.json) is edited in this repository; the other locales are
synced automatically.

## License

By contributing, you agree that your contribution is licensed under the [MIT License](LICENSE).
