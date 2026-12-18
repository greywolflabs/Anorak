<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="branding/logos/svg/wordmark-purple-gloss.svg">
    <source media="(prefers-color-scheme: light)" srcset="branding/logos/svg/wordmark-purple-flat.svg">
    <img alt="Anorak" src="branding/logos/svg/wordmark-purple-flat.svg" width="344">
  </picture>
</p>

<p align="center">
  <strong>The one place that knows everything about your development.</strong>
</p>

Anorak is a self-hosted forge that oversees the whole of your development: your code and its history, every review,
issue and project, every pipeline run, and AI agents that plan, write and review code. One server, one database,
one place to look.

The user docs, at [docs.anorak.sh](https://docs.anorak.sh/), cover what Anorak adds
to Gitea.

## What Anorak oversees

- **Code and review.** Git hosting over HTTP and SSH, branches, tags and releases, pull requests with line comments,
  reviews and protected branches.
- **Issues and projects.** Issues with labels, milestones and assignees, and project boards to plan the work.
- **Pipelines.** Kept apart from the code, in a pipeline repository the code repository links. Build one on a canvas,
  with agent, approval and tool steps, try it first, and save it live; every save is a version you can restore. Each
  pipeline says what starts it and reports one commit status `anorak/<name>`, and one pipeline repository can hold
  pipelines several repositories share. Pipelines run on Gitea Actions, which stays available as well.
  See [docs/anorak/design.md](docs/anorak/design.md).
- **AI agents.** Start a task from a repository and guide it as a conversation. In Plan mode an agent reads the code,
  answers and proposes a plan, in Work mode it does the work on a branch, and reviewer agents can check it before you
  do. The whole conversation is saved in the repository's git under `refs/anorak/tasks`. Agents run on agent hosts
  you choose, with Claude Code or Codex signed in with your own account, and Anorak never stores those tokens. Each
  person who runs agents also gets a terminal on their host in the browser.
  See [docs/anorak/agents.md](docs/anorak/agents.md).
- **On your phone.** Install Anorak from the browser as an app on Android or iPhone, with no separate app.
  See [the phone app docs](https://docs.anorak.sh/phone-app/).
- **Packages and wiki.** A package registry for the common formats and a wiki for every repository.
- **Self-hosted.** One binary on your own Linux machine, on a Mac with Apple silicon, or on Windows through WSL2,
  running as the account that installs it.

## Install

Each release carries an `install.sh`, which installs that release and upgrades to it in place on Debian 13 or Ubuntu
24.04 or 26.04, `amd64` or `arm64`, with systemd, in Ubuntu 24.04 under WSL2 on Windows 11 (see [Install on
Windows](https://docs.anorak.sh/install-and-upgrade/#install-on-windows-wsl2)), or on macOS 13 or later on Apple silicon
(see [Install on macOS](https://docs.anorak.sh/install-and-upgrade/#install-on-macos)). It downloads the release's
binary, checks it against the release's checksums, and runs the server, the built-in agent host and the agents as the
installing account, without making any system account. The latest release's is at https://anorak.sh/install:

```bash
wget -qO- https://anorak.sh/install | sudo bash
```

On a Mac, which has no `wget`:

```bash
curl -fsSL https://anorak.sh/install | sudo bash
```

Out of the box only the owner runs agents. With `--mode multi` (Linux and WSL2, amd64), everyone who can write to a
repository runs agents, each in a container of their own on the server; on an installed single-user Anorak it switches
it. See [Using Anorak with a team](https://docs.anorak.sh/install-and-upgrade/#using-anorak-with-a-team).

See [docs/anorak/install.md](docs/anorak/install.md) for the options, upgrades, backups and restores, and
[docs/anorak/releases.md](docs/anorak/releases.md) for what a release holds.

## Building and development

See [docs/build-setup.md](docs/build-setup.md) for prerequisites, [docs/development.md](docs/development.md) for a
local development environment, linting and testing, and [docs/build-source.md](docs/build-source.md) for building from
source. `make help` lists the targets.

`TAGS="bindata" make build` builds the binary as `./anorak`; run `./anorak web` to start the server, or
`./anorak help` for every command. `make release-anorak` builds the release assets, see
[docs/anorak/releases.md](docs/anorak/releases.md), and [docs/anorak/release-checks.md](docs/anorak/release-checks.md)
for how each release is checked on Linux, Windows and macOS.

## Contributing

Issues and pull requests go to [greywolflabs/Anorak](https://github.com/greywolflabs/Anorak). Each release is
published there from a private development repository, so a maintainer carries an accepted pull request over by hand,
once its authors have accepted the [Contributor License Agreement](CLA.md). [CONTRIBUTING.md](CONTRIBUTING.md)
explains how to contribute, and [AGENTS.md](AGENTS.md) holds the project's rules, including Conventional Commits.

Anorak code lives in `services/anorak`, `models/anorak` and `modules/anorak`. Changes to files that come from Gitea
are kept to wiring and listed in [UPSTREAM.md](UPSTREAM.md), so newer Gitea releases keep merging cleanly.

## Security

Please don't report a vulnerability in a public issue: send it privately to
[security@greywolflabs.dev](mailto:security@greywolflabs.dev). [SECURITY.md](SECURITY.md) says what to include.

## Built on Gitea

Anorak is a fork of [Gitea](https://github.com/go-gitea/gitea), based on Gitea v28.1.0, and merges newer Gitea
releases as [UPSTREAM.md](UPSTREAM.md) describes. Everything Gitea offers is part of Anorak. Thank you to the Gitea
authors and contributors, and to the Gogs authors before them, for the foundation Anorak builds on.

## License

Anorak is licensed under the MIT License. See [LICENSE](LICENSE) for the full text. Anorak's own code is copyright
GreyWolf Labs; the parts that come from Gitea and Gogs keep their authors' copyright.
