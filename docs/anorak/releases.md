# Anorak releases

What an Anorak release is and holds, for the install script that downloads one
 and for whoever cuts one.

## Versions

A release is an annotated tag on `develop`: `vMAJOR.MINOR.PATCH`, or a pre-release with `-alpha.N`, `-beta.N` or
`-rc.N` after it, like `v0.1.0-rc.1`. Nothing else is a release tag: no build metadata, no other suffix, no leading
zeros. The version is the tag without its `v`, and the binary's `--version` reports exactly it. A pre-release is
never the latest release, so an install takes one only when asked for it by name. There is no rolling release of
`develop`; builds of branches and pull requests stay in CI.

A run's jobs hand their build to each other through TJ's NAS, not GitHub's artifact storage, which is metered and
once blocked every upload for the rest of a billing month: `tools/nas.sh` keeps them in the NAS's S3 bucket
`anorak-ci`, reached through the repository secrets `NAS_S3_URL`, `NAS_S3_KEY` and `NAS_S3_SECRET`. A job passes the
next one the object's key and SHA-256, which the next job checks before unpacking. `actions-cleanup` removes them
after two days, and CI's tested markers after seven.

A published release never changes: a fix is a new version. That is how Anorak releases, not something GitHub
enforces: an admin could still edit a release's assets by hand.

## Assets

Each release holds:

| Asset | What it is |
|---|---|
| `anorak-<version>-linux-amd64` | The binary for 64-bit x86, built for the baseline CPU level (`GOAMD64=v1`), so it also runs on virtual CPUs without AVX |
| `anorak-<version>-linux-arm64` | The binary for 64-bit ARM, baseline level (`GOARM64=v8.0`) |
| `anorak-<version>-darwin-arm64` | The binary for Macs with Apple silicon, baseline level (`GOARM64=v8.0`), signed ad hoc by Go's linker, as macOS requires of every program on Apple silicon. Intel Macs have none |
| `anorak-agent-host-<version>-linux-amd64.oci.tar` | The agent host image a multi-user install runs each person's agents in (`docker/agent-host`, docs/anorak/agents.md, A person's container), for 64-bit x86 only for now: an OCI image layout archive, which `podman load` reads, holding one image whose layers are zstd-compressed (about 260 MB; about 1.4 GB loaded) |
| `release.json` | How the release was built: tag, version, commit, CI run, Go and Node versions, build tags, each binary's platform, CPU level, size and SHA-256, and in `images` each agent host image's platform, size, SHA-256, `id` (its config's digest, the image ID Podman gives it), `unpacked_size` (its layers' bytes once loaded) and `contract` (its start contract's version, the `sh.anorak.agent-host.contract` label). Its `schema` 1 only ever gains fields |
| `install.sh` | The install script (docs/anorak/install.md) with the release's tag written in: it installs this release, and refuses any other |
| `SHA256SUMS` | The SHA-256 of every other asset |

Each binary is the whole of Anorak, the server and `agent-runner` alike, built without C (`CGO_ENABLED=0`, SQLite
through modernc), so the Linux ones are statically linked and the macOS one links only macOS's own system library,
with the frontend, templates, options and migrations embedded (`bindata`). It needs git on the machine, and nothing
else of the build. Nothing may change a binary after the build: on macOS that breaks its signature, and macOS won't
run it.

The agent host image holds no `anorak` binary (a person's container gets the server's own, read-only) and no engines.
It is built for each release from Debian's packages of that day, without a build cache, on the image's base pinned by
digest, so two builds of one release differ: the one a release publishes is the one its checksums name.

`SHA256SUMS` is in `sha256sum`'s format: one line per asset, sorted by name, with the lowercase hex digest, two spaces
and the asset's name, so `sha256sum -c --ignore-missing SHA256SUMS` checks a download. An install accepts a binary only
when `SHA256SUMS` lists it exactly once with a matching digest.

A checksum from the same place as the download catches a broken download, not a compromised server. Signed releases
come later.

## Building

CI builds the assets on every pull request and on each push to `develop` that one didn't already cover, with the
stand-in tag `v0.0.0-alpha.0`, and tries them out with `tools/release-smoke.sh`: each binary's version and
`agent-runner`, then the server started twice on SQLite from an empty directory, healthy with its database, reporting the version and serving its embedded script.
`install.sh` must parse, carry the tag once, and refuse another release's version. The
amd64 binary runs on a self-hosted runner without AVX, the arm64 one under a pinned static QEMU emulating an ARMv8.0
core (Cortex-A53), so neither may need more than its baseline CPU level. No runner runs macOS, so CI checks the
darwin-arm64 binary without running it: a Mach-O arm64 executable with a code signature, and the size and digest
`release.json` gives. The by-hand macOS check runs it
([release-checks.md](release-checks.md#macos)). The agent host image is checked whole (below), then loaded into the
runner's Docker and run: `agent` is uid 1000, tmux, git, tea and tini run, and its start, given nothing, refuses with
its one line about the server's binary. Building it adds about two minutes to the job, mostly Debian's packages and the
zstd compression. A pull request's deploy to the test node is single-user, so the image isn't sent there.

`make release-anorak ANORAK_RELEASE_TAG=v0.1.0` builds the frontend, generates the embedded files, builds the agent
host image with `tools/release-agent-host.sh` (Docker through a throwaway BuildKit builder, or Podman, as
`CONTAINER_RUNTIME` says; one of them is needed) and builds every other asset into `dist/anorak`, which it empties first, writing the tag into a copy of `tools/install.sh` in place of its one
`release_tag=''` line; `go run build/anorak-release.go -verify dist/anorak` checks a
directory against its `SHA256SUMS`, and that `release.json` names one binary for each platform, there with its size and
digest and built for that platform (ELF for Linux, signed Mach-O for macOS), and one agent host image for each of its
platforms, there with its size and digest: an OCI layout of exactly one image for that platform, every blob matching
its digest and size with none left over, zstd layers that unpack to the config's `diff_ids`, the release's version
and a contract in its labels, and the `id`, `unpacked_size` and `contract` `release.json` gives. The tool refuses a tag that isn't a
release tag and a directory that isn't empty, and `SHA256SUMS` lists exactly the assets it built.

## Cutting a release

An admin tags a commit that CI ran on, and passed, once it was on `develop` (a merge commit of `develop`), and pushes
the tag:

```bash
git tag -a v0.1.0-rc.1 -m "Anorak 0.1.0-rc.1" <commit>
git push origin v0.1.0-rc.1
```

The docs site's install page (`docs/site/src/content/docs/install-and-upgrade.md`) names the release to install: point
it at the new one in the same pull request that readies the release, or right after. That pull request also adds the
release at the top of the changelog's **Released**
([docs/site/README.md](../site/README.md#the-changelog-page)), dated the day it's tagged. The page goes out with the
release's promotion: `promote-docs` refuses it before then, since the install page already names the new release. A
release that is never promoted leaves the page: the next release's pull request moves its lines under its own
heading.

A tag rule lets only admins create, move or delete `v*` tags, and the `release` workflow checks again that whoever
pushed or asked for the release is an admin, so a release needs an admin either way. The workflow
(`.github/workflows/release.yml`):

1. **checks** (`tools/release-check.sh`) that the tag is a release tag, its commit is on `develop` and the CI run of
   its push to `develop` passed, and an admin pushed it. A push that merges exactly the files a pull request's green
   run tested and deployed skips the code jobs, which passed there, and its run counts as passed too; one whose
   `develop` moved since, or merged more than 7 days after that run, runs them all;
2. **builds** the assets from the tagged commit on a self-hosted runner and tries them out as CI does;
3. **publishes** (`tools/release-publish.sh`): it makes the tag's release a draft, uploads exactly the built assets,
   downloads them again and checks them against `SHA256SUMS`, and only then publishes it, as a pre-release for an
   `-alpha`, `-beta` or `-rc` tag. The highest stable version is the latest, so an older line's release never takes
   it, and releases publish one at a time.

Only the publish job may write to the repo, and it checks again that whoever started it is an admin, also when it
alone runs again; its build's assets are kept for two days, so later re-run all jobs. A failed run is started again
from the workflow's page, or with `workflow_dispatch` and the tag: a draft left by an earlier try gets the new try's assets, and a published release is
never changed, only checked to be complete.

## Checks on Windows and macOS

Windows and macOS have no CI runner, so a person installs each release on a test machine before it's promoted to
production, and a failure holds the promotion: [release-checks.md](release-checks.md) has the checklists for both.

## Promoting to production

Anorak is developed in a private repository; production is [greywolflabs/Anorak](https://github.com/greywolflabs/Anorak),
which holds the code people read and the releases they install. The `promote` workflow
(`.github/workflows/promote.yml`, `tools/promote.sh`) copies a published release there. An admin starts it from the
workflow's page with the release's tag; **Dry run** is on by default and changes nothing in production.

1. **Checks** the tag as the `release` workflow does, and that its release here is published.
2. **Copies** the tag's files without this repository's workflows, so production runs none and a fork's pull request
   there never reaches the lab's runners. Links to this repository become production's, except links to its issues
   and pull requests, which go (a sentence that needs one keeps "issue N" as plain text); the run fails if any other
   reference to it, or anything matching the private patterns, is left.
3. **Commits** the copy on production's `main`, one commit per release, or the first commit of an empty repository,
   in the name of the admin who started the run, as are the commits of the two sites in step 6.
4. **Builds** the release's assets again from the copy, since the binary and `install.sh` name the repository they come
   from, tries them out as CI does, builds the docs site from the copy, checking its links as CI does, checks that each
   page of the homepage in `website/` has every file it links to, and scans all three the same way, the agent host
   image's layers unpacked one by one, as they are compressed (a match there names the layer). Production's agent host
   image is this build, with its own checksums, not a copy of the one this repository's release holds. It then works out what step 6
   would do to both sites, which also checks the token reaches both sites' repositories, and the run's summary says it.
   A dry run stops here.
5. **Publishes**, unless it's a dry run: it pushes the commit to `main`, never forcing it, tags it and publishes the
   release with `tools/release-publish.sh`, which checks that whoever started it is an admin of production.
6. **Publishes the docs** at https://docs.anorak.sh when the tag is production's latest release: its highest stable
   release or, before there is one, its highest pre-release, the one `install.sh` installs. The site goes on the
   `gh-pages` branch of [greywolflabs/anorak-docs](https://github.com/greywolflabs/anorak-docs) as a new commit, never forced, with a `CNAME` file holding `docs.anorak.sh` and a
   `.nojekyll` file; promoting an older or maintenance release leaves the docs as they are. The homepage in `website/`
   (plain files, no build) goes to https://anorak.sh the same way, on the `gh-pages` branch of
   [greywolflabs/anorak-website](https://github.com/greywolflabs/anorak-website), with a `CNAME` holding `anorak.sh` and the release's `install.sh` as `install`, so
   `wget -qO- https://anorak.sh/install | sudo bash` installs the latest release, and
   [`version.json`](#versionjson), which Anorak's daily update check reads.

A failed run is started again with the same tag (re-running only its publish job works for two days, while the build's
copy is kept): what an earlier try already put in production is checked and kept, a
tag already in production must hold the same files, and production's `main` moving during a run fails it rather than
overwriting anything. Promoting production's latest release again puts that release's own docs and homepage back over any
[published between releases](#publishing-docs-between-releases).

Both jobs run in the `production` environment, which holds the workflow's two secrets, so a run from any other branch
than the environment allows never gets them: allow only `develop`. `PROD_REPO_TOKEN` is a fine-grained token for
greywolflabs/Anorak, greywolflabs/anorak-docs and greywolflabs/anorak-website only, with Contents read and write (Metadata read comes with it),
and `PROMOTE_PRIVATE_PATTERNS` lists extended regular expressions of what may never reach production, such as the
lab's addresses, one per line; a line that isn't a valid regular expression fails the run. The environment has no required reviewer, which GitHub
offers on a private repository only with Enterprise; instead, only people with write access can start the workflow,
**Dry run** is on unless they turn it off, the build's check refuses anyone who isn't an admin of this repository, and
`tools/release-publish.sh` refuses anyone who isn't an admin of production.

The docs are served by greywolflabs/anorak-docs's GitHub Pages, so production's own repository holds only its code:
once the first push has made `gh-pages`, set its **Settings → Pages** to deploy from the `gh-pages` branch, folder
`/`, with the custom domain `docs.anorak.sh` and **Enforce HTTPS**. The homepage is served the same way by
greywolflabs/anorak-website's Pages, with the custom domain `anorak.sh`. The docs were served by production's own Pages
before v0.2.0-beta.15, so moving them goes in this order: a real `promote-docs` run fills greywolflabs/anorak-docs's
`gh-pages`; remove `docs.anorak.sh` from production's **Settings → Pages**; add it to greywolflabs/anorak-docs's,
which leaves the docs down for a few minutes. Until that move, docs.anorak.sh keeps serving production's old
`gh-pages`. A promotion runs the tag's own `tools/promote.sh`, so promoting a tag from before v0.2.0-beta.15 that is
production's latest release pushes its docs to that old `gh-pages`, not to greywolflabs/anorak-docs: publish newer
docs with `promote-docs`, which runs `develop`'s. Like
production, both repositories must exist before a promotion, empty at first and using the SHA-1 hash
algorithm, GitHub's default: promote's pushes fail on a SHA-256 repository. This repository's CI builds the docs, checks
their links, and serves the build on the local Docker host (`tools/docs-local.sh`, the repository secret
`CLOUD_DOCKER_HOST`, port `DOCS_LOCAL_PORT` or 4322), which isn't the public site and takes no GitHub storage. The
run's summary links it at the host's address and port, or at the repository variable `DOCS_LOCAL_URL` when set.

## Publishing docs between releases

A docs or homepage fix for what production's latest release already does goes out without a release through the
`promote-docs` workflow (`.github/workflows/promote-docs.yml`, `tools/promote.sh docs-check` and `export-docs`). An admin starts it
from the workflow's page on `develop`; **Dry run** is on by default and changes nothing in production. It:

1. **checks** (`docs-check`) that each change merged to `develop` since production's latest release that touched
   `docs/site` or the homepage (`website/`) touched only docs (anything under `docs/` and Markdown files at the root)
   and the homepage, and refuses otherwise, since
   a pull request that changes code and its docs together describes code that release doesn't have: those docs go out
   with the next release. The install page's `version=` line must name that release. Each change is one commit on
   `develop`'s first-parent history, a whole pull request for a merge commit, and a renamed file counts under both
   names;
2. **builds** the docs from that release's files with `develop`'s `docs/site` and `website/` in place of its own, as
   promote builds them, with the same link and search-engine checks, in a job without `PROD_REPO_TOKEN`, and puts that
   release's `install.sh`, downloaded from production and checked against its `SHA256SUMS`, in the homepage as
   `install`, and its [`version.json`](#versionjson) from `develop`'s changelog page;
3. **publishes** both, from a fresh checkout in a job of its own that scans them for anything private first, on
   greywolflabs/anorak-docs's and greywolflabs/anorak-website's `gh-pages` as promote's step 6 does, never forcing the
   push. A dry run stops before the push. The run's summary lists every pull request whose docs or homepage go out,
   with its title and the pages it changed.

The check can't tell what a page describes: a docs-only pull request about code that merged without its docs and isn't
released yet passes it, so read the dry run's list before the real run. The workflow runs in the `production`
environment and the `promote` concurrency group, so it never runs beside a promotion.

## version.json

`https://anorak.sh/version.json` names production's latest release for the update check every Anorak server runs once
a day (`modules/updatechecker`, the `update_checker` cron task), which keeps the answer so site admins can be offered
a newer release. Both
workflows write it next to `install` whenever they publish the homepage, with `build/anorak-version.go`
(`build/versionfile`) from the release's `### <version>` section of the changelog page, and print it in the run's
summary, dry runs too:

```json
{"version":"0.3.0-beta.4","date":"2026-12-26","notes":"https://docs.anorak.sh/changelog/#030-beta4","highlights":["Preview behind any reverse proxy"]}
```

- `version`: the tag without its `v`.
- `date`: the section's date line, or the tag's date when it has none.
- `notes`: the section's address on docs.anorak.sh, or the changelog page's when the release has no section.
- `highlights`: up to 5 bold titles that start the section's bullets, as plain text of at most 80 characters, a
  title's wrapped lines joined and a closing full stop dropped; bullets without a bold title are left out, and a
  release without a section gets none.

promote runs the writer of its own revision, not the tag's, so promoting a tag from before it still writes the file.
A server refuses an answer over 16 KB, slower than 10 seconds, whose `version` isn't a release version or whose
`notes` isn't on docs.anorak.sh, and keeps the last good one; it offers a release only when it runs a release itself,
never on a dev build. Its request carries nothing but itself.

## The homepage's recording

The hero video on the homepage (`website/hero.mp4`, with `website/hero.jpg` as its still for people who ask for less
motion) and its close-ups (`review-loop.png`, `canvas.png`, `agent-card.png`, `ask-permission.png`, `phone.png`) are
captured from the product itself, so re-record them when the screens they show change, in the pull request that
readies a release:

```bash
tools/homepage/record.sh
```

It runs on Linux with tmux and an NVIDIA GPU, from the repository's root. It builds what `make test-e2e` builds, starts
a throwaway server and the end-to-end agent host, whose engine plays a fixed script (`homepage_test.go` in
`tests/e2e/terminalhost`), so every take shows the same task: a sentence typed on Home, the change, a reviewer's
Changes needed, the fix, Signed off, and the pipeline the pull request starts: an agent node checks it, the take
clicks Approve on its approval node, and a tool node merges it. Playwright drives it (`tools/homepage/capture.ts`)
and takes the frames; ffmpeg decodes and encodes them on the GPU with NVENC, and the
script stops rather than encode on the CPU, or when the video is over 4 MiB. It writes the files into `website/` and
the chapter start times into the step buttons of `website/index.html`; commit them.
