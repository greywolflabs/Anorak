---
title: Template files
head:
  - tag: title
    content: "Runner template files: images, caches, Docker | Anorak"
description: The files of a runner fleet, the fields of a runner template, and the image builds, caches, Docker, job rules, secrets and labels its runners follow.
---

What goes in the [fleet repository](/runner-templates/#where-the-fleet-is-kept)'s `runners/` folder, and the rules the runners made from it follow. Adding, applying
and trying the fleet is on [Runner templates](/runner-templates/).

## Files

```
runners/
  fleet.yaml               how many runners of each template
  templates/
    go.yaml                a template, named after its file
    deploy.yaml
    custom.yaml
    custom/                optional build context folder of custom.yaml
      Containerfile
```

The `runners/` folder of a pipeline repository is kept for runner templates: its files are never pipeline files, and no
Gitea workflow folder may be `runners/` or inside it.

```yaml
# runners/templates/go.yaml
labels: [go]
image:
  from: golang:1.27
resources: { cpu: 2, memory: 3G }
lifetime: per-job
```

A deploy template that takes only `tj/homelab`'s pushes and dispatches on `main`, and hands its jobs one secret. Its
image adds two packages to Alpine:

```yaml
# runners/templates/deploy.yaml
labels: [deploy]
image: { from: alpine:3.22, packages: [openssh-client, rsync] }
lifetime: long-lived
repos: [tj/homelab]                       # only these repos' jobs
takes-jobs-from:
  refs: [refs/heads/main]                 # full refs, exact match
  events: [push, workflow_dispatch]
secrets: [DEPLOY_SSH_KEY]                 # no other secrets reach its jobs
```

```yaml
# runners/fleet.yaml
go: 5
deploy: 1
```

A template that `fleet.yaml` leaves out runs no runners, and so does every template when there is no `fleet.yaml`.

## Template fields

| Field | Meaning | Default and limits |
|---|---|---|
| file name | The template's name: `runners/templates/<name>.yaml` | A lowercase letter, then lowercase letters, digits or dashes, up to 31 characters |
| `labels` | The `runs-on` labels its runners take | Required, 1 to 8, each a lowercase letter, then lowercase letters, digits, dots or dashes, up to 31 characters, like `ubuntu-24.04`. Lowercased. Never `anorak` |
| `image.from` | The job image steps run in, like `golang:1.27` | Required, unless `containerfile` is set |
| `image.packages` | Packages to add to the image, like `git` or `git=1:2.47.0`, with the base image's apt, apk or dnf. See [Image builds](#image-builds) | Up to 64 |
| `image.run` | Commands that build the image, one `RUN` line each | Up to 32, each one line of up to 4096 characters, not starting with `-`, not ending with `\`, no heredocs |
| `image.containerfile` | A Containerfile in the template's folder `runners/templates/<name>/`, instead of `from`, `packages` and `run`. See [Image builds](#image-builds) | A file name, up to 64 KiB |
| `resources.cpu` | CPUs per runner | 2. From 0.1 to 256 |
| `resources.memory` | Memory per runner, like `512M` or `3G` | 3G. From 64M to 1024G |
| `lifetime` | `per-job`: a fresh runner for each job, whose jobs can use Docker. `long-lived`: a runner that stays up, whose jobs get no Docker. See [Docker in jobs](#docker-in-jobs) | `per-job` |
| `repos` | Take only these repositories' jobs, as `owner/name`. See [Job rules](#job-rules) | Any repository. Up to 64 |
| `takes-jobs-from.refs` | Take only runs of these full refs, like `refs/heads/main`, matched exactly | Any ref. Up to 32 |
| `takes-jobs-from.events` | Take only runs of these events: `push`, `release`, `workflow_dispatch`, `schedule`, `create` or `delete`, the names in a workflow's `on:` | Any event, though jobs from fork pull requests never run here. A list holds up to 16 of the events named; pull request events can't be listed |
| `secrets` | The only secrets its jobs get, by their name in the secret store. See [Secrets](#secrets) | No secrets. Up to 64 names |
| `cache` | Absolute paths in the job container kept between the template's jobs. See [Caches](#caches) | None. Up to 8, none inside another or on a path act_runner mounts itself |

`takes-jobs-from`, `secrets` and `cache` need `repos`. Unknown keys, YAML anchors and aliases, and more than one YAML
document in a file are refused. A file holds at most 64 KiB, the fleet at most 64 templates, and `fleet.yaml` asks for
0 to 32 runners of each template and at most 64 in all.

## Image builds

A template with `packages`, `run` or a `containerfile` gets an image Anorak builds, only for a commit a site
administrator approved by merging it or by Apply. Each build runs in a fresh rootless Podman container under the
install's account, which is removed afterwards. It has network, for packages, but no environment, secrets or registry
logins, and it never runs on a runner. It writes the image as an archive, which Anorak checks and keeps itself.

- **`from`, `packages` and `run`.** The image is `from`, then the packages, then each `run` line as a `RUN` line. The
  packages are installed with the base image's own package manager, read from its `/etc/os-release`: apt (Debian,
  Ubuntu), apk (Alpine) or dnf (Fedora, RHEL and its relatives). A version is written `git=1:2.47.0`. Any other base
  fails the build with "use containerfile: instead". These images have no build context.
- **`containerfile`.** The template's folder `runners/templates/<name>/` is the build context, its files and folders at
  the approved commit: at most 1,000 files and 256 MiB, 8 folders deep, and no links or submodules anywhere in it. The
  Containerfile may not download anything its build isn't pinned to:
  - `ADD` takes no URL or git source, and no source named by a variable: put the file in the folder, or fetch it in a
    `RUN` line
  - a `FROM` names an image, `scratch` or an earlier stage, never a variable
  - `COPY --from=` and a `RUN --mount` with `from=` name an earlier stage only; secret and ssh mounts are refused, as
    builds get no secrets
  - heredocs and the `escape` parser directive are refused

  The Fleet page shows these problems with their line before Apply.

Each base image's tag is looked up when the image is built, as an anonymous client, and the build uses exactly that
digest. An image is named by the hash of what it's built from: the build context, the Containerfile with its base
digests, and the builder's version. The same hash is built once, by any template and any commit, so a change to
`fleet.yaml` alone builds nothing. An apply that changes the fleet looks the base tags up again and rebuilds an image
whose base moved; a commit that changes nothing in `runners/` doesn't. To pick up a newer base, change its tag or the
template.

Built images are the fleet repository owner's `anorak-fleet` container package, tagged with their hash, as if the
approving administrator had pushed them. Only site administrators can see or pull them, whatever the owner's profile
visibility: for everyone else, the owner included when they're no longer an administrator, `anorak-fleet` is left out
of package lists, search, package pages, the API and the container registry, and its webhooks and pipeline triggers
don't fire. Runners don't pull it: the server sends each one its image.

The name `anorak-fleet` is kept for the fleet in every account, so no one pushes a container package by that name, and
only site administrators see one that was there before. Each runner loads its image by digest, and a build never
replaces another image under its tag. An image stays while a runner uses it, or while one of the last three applied
fleets or an approval still waiting names it; then the fleet removes it. A failed build's log stays 30 days. Package
cleanup rules skip `anorak-fleet`. Deleting a version the fleet still uses is refused, and so is deleting any version
while the fleet builds images: try again once the Fleet page shows the build done. If an image goes missing
anyway, its runners stop taking jobs once they're replaced, and the Fleet page offers Apply, which builds it again.

## Caches

A template with `repos` can keep folders of its job containers between jobs, such as Go's build and module caches:

```yaml
# runners/templates/go-ci.yaml
labels: [go-ci]
image: { from: golang:1.27 }
repos: [tj/homelab, tj/tools]
cache: [/root/.cache/go-build, /root/go/pkg/mod]
```

- **Who shares it.** Every job of the listed repositories on the template's runners, and no one else: a template
  without `repos` can't have a cache, jobs from fork pull requests never run on a template with `repos`, and another
  template never mounts it.
- **Where it's kept.** Each path is a Podman volume of the install's account, named `anorak-cache-<template>-…`,
  outside the runners. It stays when a per-job runner is replaced by the next one.
- **When it starts over.** Changing the template's `repos` or `takes-jobs-from` starts another cache, so nothing a
  repository wrote reaches a set of repositories it wasn't part of. Going back to an earlier `repos` and
  `takes-jobs-from` uses that earlier cache again if it hasn't been removed yet, with what was written to it then.
  Renaming a repository keeps the cache.
- **When it goes.** Once no runner uses it any more: after the template, the path, its `repos` or its
  `takes-jobs-from` change, or the template leaves the fleet. A count of 0 keeps it. There's no size limit: to empty
  one, change one of those, or remove the volume with `podman volume rm` once the template's runners are gone (Podman
  refuses while one uses it).
- **At the same time.** The template's runners use one cache at once, and a runner on its way out can still run a job
  beside its replacement. Use tools whose cache is safe for that: Go's build and module caches are. For others, check
  the tool's docs, or give their jobs a lock.
- **Inside a runner.** A job on a per-job runner can reach its runner's Docker, and through it every cache of its
  template, whatever path the job mounts it at. A long-lived runner's jobs get no Docker. A workflow's own
  `container.volumes` can only name those caches.

A cache path can't be on, inside or around a path act_runner mounts in every job container: `/workspace`,
`/run/act`, `/opt/hostedtoolcache`, `/var/run/docker.sock`, `/run/docker.sock`, `/etc/hosts`, `/etc/hostname`, `/etc/resolv.conf`,
`/proc`, `/sys` and `/dev`. Two caches of a template can't be one inside the other.

## Docker in jobs

A runner's jobs reach its Docker through its socket, and through Docker everything in the runner's container,
including the token the runner uses to fetch its jobs. With that token, a job could take the runner's next jobs, with
their secrets, from anywhere. So Docker in jobs depends on the lifetime:

- **per-job:** jobs can use the runner's Docker and any container options. Anorak gives a per-job runner one job only,
  so its token is worth nothing beyond that job, and the runner's container, Docker and anything a job started there
  are removed when the job ends: once Anorak sees the job end, within about 30 seconds.
- **long-lived:** jobs get no Docker: `docker build` and `docker run` in a step fail. Service containers and
  `uses: docker://` steps still work, as the runner starts them. A job's `container.options` and each service's
  `options` may only use these flags, as any other `docker run` flag, such as `--cap-add` or `--pid`, could reach the
  runner's own process:

  `--env`/`-e`, `--user`/`-u`, `--workdir`/`-w`, `--hostname`/`-h`, `--entrypoint`, `--label`/`-l`, `--memory`/`-m`,
  `--memory-swap`, `--memory-reservation`, `--cpus`, `--shm-size`, `--pids-limit`, `--tmpfs`, `--add-host`,
  `--stop-signal`, `--stop-timeout`, `--health-cmd`, `--health-interval`, `--health-retries`, `--health-timeout`,
  `--health-start-period`, `--init`, `--tty`/`-t`, `--interactive`/`-i`, `--read-only`, `--no-healthcheck`

  Options with an expression (`${{ }}`) count as other flags, since only the runner knows what they turn into. A job
  whose options use another flag waits, and its page says so: give its labels to a per-job template.

[Runner containers outside the fleet](/install-and-upgrade/#containers-for-actions-runners) are long-lived
and follow the same rules. A [trial](/runner-templates/#try-a-template)'s runner is per-job.

A long-lived runner an older Anorak made, whose jobs still got Docker, takes no new job after an upgrade and is replaced
once its job ends. A runner container outside the fleet restarts when Anorak starts, ending a job it was running.

A long-lived runner's jobs still share some things, from one job to the next: the tool cache that setup actions use
(`/opt/hostedtoolcache`), act_runner's cache for `actions/cache`, the images in the runner's Docker and the template's
caches. Use a per-job template, the default, for repositories that shouldn't share those.

## Job rules

A template with `repos` is **restricted**: its runners take only those repositories' jobs. Anorak checks each job when a
runner is about to take it, every time, so a re-run is checked again:

- the job's repository is in `repos`
- its run's ref is in `takes-jobs-from.refs`, when the template lists refs. A dispatch counts with the branch or tag it
  was dispatched on
- its run's event is in `takes-jobs-from.events`, when the template lists events. A scheduled run is `schedule`, and an
  Anorak manual run is a `push`
- it doesn't come from a fork's pull request, whatever the template lists

A job of a reusable workflow or a `./pipelines/` file is judged by the run of the job that calls it: the caller's
repository, ref and event. A job whose run doesn't say where it comes from isn't taken.

`repos` is read when the fleet is applied: each repository is kept by its ID, so a rename or transfer changes nothing,
and a repository deleted and created again under the same name needs a new apply. A name that doesn't exist refuses the
apply.

A job no runner may take waits, and its page says why, such as:

- Runner template deploy doesn't take jobs from this repository.
- Runner template deploy takes this repository's jobs only from refs/heads/main for push or workflow_dispatch.
- Long-lived runners don't take this job: its container or service options have --cap-add, which could reach the
  runner's own credentials. A per-job runner template with its labels may take it.

The message never names another repository: anyone who can read the job's repository sees it.

## Secrets

A restricted template's jobs get only the secrets its `secrets` lists, and none when it lists none. The list names
secrets as the secret store holds them, the organization's, user's or repository's. A reusable workflow's caller can map
secrets to other names, as in `secrets: { TOKEN: OTHER_SECRET }`, but only listed secrets can be mapped: a name the
template doesn't list never reaches a job, under any name. `GITHUB_TOKEN` and `GITEA_TOKEN` are the job's own token and
always there.

A job keeps the rules and secrets of the template as it was when the job started. A template change applies to jobs
that start after the apply; its runners are replaced as for any other change.

Jobs on a template without `repos` get the secrets they would get on any runner.

A [trial](/runner-templates/#try-a-template)'s job gets no secrets, and its token reads only the job's own repository.

## Labels

A label belongs to one template only. Once a fleet is applied, other runners can't take its labels: a runner that
registers or declares one is refused. A fleet runner may declare its own
template's labels and no others. So a generic runner never takes a
job meant for a fleet template. A template can take common labels like `ubuntu-latest`, so existing workflows run on
it unchanged, once no other runner carries them: an apply names the runners in the way, and a deploy can remove the
runner containers among them.

A runner that is refused learns only that its label is reserved for the fleet. Label names aren't secret: holding a
registration token is enough to try one.
