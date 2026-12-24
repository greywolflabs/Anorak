# Development

This document describes how to build Gitea from source and the day-to-day
development workflow. For prerequisites and how to obtain the code, see
[build-setup.md](build-setup.md). For running tests, see [testing.md](testing.md). For the
contribution workflow and review process, see [CONTRIBUTING.md](../CONTRIBUTING.md).

Area-specific guidelines:

- [Backend development guidelines](guidelines-backend.md)
- [Frontend development guidelines](guidelines-frontend.md)
- [Refactoring guidelines](guidelines-refactoring.md)

## Building

To build Gitea for development, run:

```bash
make build
```

No build tags are required: SQLite support is compiled in by default, which is
enough for local development. The `build` target runs two sub-targets, `frontend`
and `backend`. The `bindata` tag embeds the frontend assets into the binary and is
only needed when packaging a self-contained build, so leave it out during
development.

See `make help` for all available targets. Continuous integration runs in Anorak's
development repository; the public repository holds no workflows.

## Building continuously

To rebuild automatically when source files change:

```bash
# watch both frontend and backend
make watch

# or watch only the frontend (starts the Vite dev server)
make watch-frontend

# or watch only the backend (Go)
make watch-backend
```

Watching all backend source files may hit the default open-files limit on macOS or
Linux; raise it with `ulimit -n 12288` for the current shell, or in your shell
startup file to make it permanent.

## Formatting, linting and checks

The project's CI rejects changes that fail formatting, linting, or consistency
checks, and the public repository runs none on pull requests, so run them yourself.
Format your code first:

```bash
make fmt
```

Then lint:

```bash
# lint everything
make lint
# or only one side
make lint-backend
make lint-frontend
```

Many linters can fix issues automatically with `make lint-fix` (or the scoped
`make lint-backend-fix` / `make lint-frontend-fix`). The combined consistency
checks that CI runs are available as `make checks`.

### Security checks

CI also fails a change on three security checks, which you can run yourself:

- `make security-check` runs govulncheck, which fails when Anorak's code calls a
  function with a known vulnerability, in a dependency or in Go itself. Update the
  dependency (or the `toolchain` line in `go.mod`) to the fixed version.
- `make lint-go` also runs gosec, but only on the lines changed since `origin/develop`,
  because the Gitea code underneath was never written to pass it. A finding that is
  safe gets `//nolint:gosec // <why it is safe>` on its line.
- `make lint-secrets` runs gitleaks over the commits on your branch
  (`origin/develop..HEAD`, or set `GITLEAKS_LOG_OPTS`). A made-up token that trips it
  goes in `.gitleaks.toml`'s allow-list with its reason, or gets a `gitleaks:allow`
  comment on its line. A real secret has to come out of the branch's history, not just
  its last commit, and the secret itself must be changed.

### SonarQube scan

`develop` is scanned on TJ's SonarQube server once a night, at 06:00 UTC,
in the project `anorak`, by `.github/workflows/sonarqube.yml`, unless it already scanned
`develop`'s latest commit. To scan it sooner, run
that workflow by hand on `develop` from the Actions tab. The scan is a report only and
never fails a run.

Pull requests from this repository (not forks, which get no secrets) aren't scanned
unless they carry the `sonar-scan` label, for trying a change to the scan before it
reaches `develop`. Adding the label runs the scan alone, and once the pull request is
ready, each CI run scans it too. Those scans go into a
separate project, `anorak-pr`, so `develop`'s history stays its own.

- **New code** counts from the project's first scan, so the Gitea code underneath
  shows in the overall numbers but not in the new-code ones. That needs the project's
  **New Code** setting (Project Settings, New Code) on **Previous version**, and the
  fixed `sonar.projectVersion` in `sonar-project.properties`: changing it would restart
  that count. A number of days would count old code as new whenever it changes.
- **Coverage** comes from the CI run that tested `develop`'s latest code: the `test` job's
  Go unit tests (`services/anorak`, `models/anorak`, `modules/anorak`,
  `build/release`) and the `frontend` job's Vitest run with `--coverage.enabled`.
  When a merge's push run skips those jobs because the pull request's run already
  tested the same tree, the scan reads that run's coverage, kept on the NAS for
  seven days. Keeping it never fails the tests: a scan without it warns that the
  coverage is missing. Run `make test-frontend VITEST_FLAGS=--coverage.enabled` with
  `PLAYWRIGHT_BROWSERS=chromium` to get the same `coverage/lcov.info` locally.
- **What is scanned** is set in `sonar-project.properties`: built and vendored
  files, locales, docs and generated code are left out, and test files count as
  tests.

## Building and adding SVGs

SVG icons are built with `make svg`, which compiles the icon sources into
`public/assets/img/svg`. Custom icons can be added under `web_src/svg`.

## Updating the API

When you create or change API routes, you **must** update the
[Swagger](https://swagger.io/docs/specification/2-0/what-is-swagger/) documentation
using [go-swagger](https://goswagger.io/) comments. See the
[backend development guidelines](guidelines-backend.md) for how API routes,
request/response structs, and swagger definitions fit together.

Regenerate and validate the spec after changing an endpoint, then commit the
updated JSON:

```bash
make generate-swagger
make swagger-validate
```

CI verifies the committed spec is up to date with:

```bash
make swagger-check
```

## Creating new configuration options

When adding configuration options it is not enough to add them to the
`modules/setting` files. Also update
[`custom/conf/app.example.ini`](../custom/conf/app.example.ini), and document them in
the [configuration cheat sheet](https://docs.gitea.com/administration/config-cheat-sheet),
which lives in the [documentation repository](https://gitea.com/gitea/docs).

## Database migrations

If you make breaking changes to a database-persisted struct under `models/`, add a
new migration in `modelmigration/`. See [testing.md](testing.md#migration-tests)
for running the migration tests.

## Testing

For unit, integration, end-to-end, and migration tests, see [testing.md](testing.md).

## IDE configuration

### Visual Studio Code

A `launch.json` and `tasks.json` are provided in
[`contrib/development/vscode`](../contrib/development/vscode). See
[`contrib/development/README.md`](../contrib/development/README.md) for details.

### GoLand

Clicking the `Run Application` arrow on `func main()` in `/main.go` starts a
debuggable Gitea instance.

The `Output Directory` in `Run/Debug Configuration` **must** be set to the Gitea
project directory (the one containing `main.go` and `go.mod`). Otherwise the working
directory is a GoLand temporary directory, which prevents Gitea from loading dynamic
resources (such as templates) in development.

## Submitting your changes

Push your branch and open a pull request. See [CONTRIBUTING.md](../CONTRIBUTING.md)
for how pull requests are carried over, the Contributor License Agreement and the PR
requirements. For help, open an issue.
