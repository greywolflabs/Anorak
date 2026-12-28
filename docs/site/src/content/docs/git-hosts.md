---
title: Git hosts and publishing
head:
  - tag: title
    content: "Sign in to GitHub once: Git hosts and publishing | Anorak"
description: Sign in to GitHub, GitLab or Bitbucket once on your account. Anorak sends your tasks' work to GitHub with it, and publishes repositories to GitHub, GitLab or Bitbucket.
---

Anorak works with the places your code also lives: GitHub, GitLab (gitlab.com or your own) and Bitbucket. You sign in
to a host once, on your account, and every repository you work in can use that sign-in.

## Sign in to a Git host

Open **Settings → AI → Git hosts**. It lists GitHub, GitLab, each self-hosted GitLab you are signed in to, and
Bitbucket.

To sign in to GitHub:

1. Click **Sign in**, then **Classic token** or **Fine-grained token**. Each opens GitHub's page for a new personal
   access token with the boxes Anorak needs already ticked:
   - a **classic token** with the `repo` and `workflow` scopes. It reaches the repositories your GitHub account can,
     your organizations' too, as far as their rules (single sign-on, who may make repositories) allow.
   - a **fine-grained token** with Contents, Administration and Workflows read and write, and Metadata read. It reaches
     the one account or organization you pick on GitHub's page.
2. Make the token on GitHub, copy it, paste it into the box and click **Check and save**.

Anorak asks GitHub whether it takes the token before saving it. It keeps the token encrypted and never shows it again:
the page shows the GitHub login it signs in as, the kind of token, its last four characters and when it was last
checked. Agents and terminals never get it.

Anorak tells you what a token can't do rather than refusing it:

- A classic token without `repo` can't reach private repositories; without `public_repo` either, it can't push at
  all; without `workflow`, it can't push changes to `.github/workflows`.
- GitHub doesn't tell Anorak which account a fine-grained token reaches or what it may do there, such as make
  repositories. Anorak finds out when it uses it: a push the token can't make fails with GitHub's reason.
- A token that expires within two weeks shows the date.

**Check** asks GitHub again. When GitHub refuses the token (it expired or was deleted), the page says so: make a new
one and paste it under **Use another token**. When GitHub doesn't answer or limits how often you ask, nothing changes.
**Remove** makes Anorak forget the token; it keeps working on GitHub until you delete it there.

Deleting your Anorak account removes your sign-ins.

### Sign in to GitLab

To sign in to gitlab.com:

1. Under **GitLab**, click **Open GitLab**. It opens GitLab's page for a new personal access token with Anorak's name
   and the `api` and `write_repository` scopes already ticked.
2. Make the token on GitLab, copy it (it starts with `glpat-`), paste it into the box and click **Check and save**.

Anorak asks GitLab whether it takes the token before saving it, and keeps it the same way as a GitHub token: encrypted,
never shown again, never given to agents or terminals. A group or project access token works too.

Anorak needs to read GitLab's API with the token, so it takes a token with `api`, or with `read_api` and
`write_repository`; a token with only `write_repository` is refused, saying so. It tells you what a token can't do
rather than refusing it:

- Without `api`, it can't make projects or list your groups; it can still publish to a project that already exists
  and is empty, when it may push there.
- Without `api` or `write_repository`, it can't push at all.
- A GitLab older than 15.5 doesn't tell Anorak a token's scopes: a push the token can't make fails then, saying why.

### Your own GitLab

Below the list, type your GitLab's address in **Add a self-hosted GitLab**, such as `https://git.example.com` (or
`https://example.com/gitlab` when GitLab is served under a path), and click **Add**. Its sign-in shows, with the same
two steps; its **Open GitLab** button opens that GitLab's new-token page. Nothing is kept until a token is saved, and
each self-hosted GitLab you sign in to is its own entry, with its own **Check** and **Remove**. Removing it forgets the
address too.

The address starts with `https://`. A plain `http://` address works only when the server's admin sets
`GIT_HOSTS_ALLOW_HTTP = true` under `[anorak.agents]` in app.ini, since the token then crosses the network unencrypted.
The address also has to pass this server's rules for where Anorak may connect, the same rules as for imports and
mirrors: by default, a GitLab on the server's own network (a private or local address) is refused. The server's admin
allows it in the `[migrations]` settings (`ALLOWED_HOST_LIST`). Anorak checks the address again before every call to
that GitLab, and where each connection goes, so narrowing those rules later takes effect at once. A GitLab with a
certificate the server doesn't trust works only with `[migrations] SKIP_TLS_VERIFY = true`, which applies to imports
and mirrors too.

Anorak doesn't show what a self-hosted GitLab writes in its error answers: it says in its own words what went wrong,
such as a path that is already taken.

### Sign in to Bitbucket

Anorak signs in to Bitbucket Cloud (bitbucket.org) with an Atlassian **API token with scopes**. Bitbucket retired app
passwords in 2026, and a workspace, project or repository access token belongs to a workspace, not to you, so neither
is taken.

1. Under **Bitbucket**, click **Open Atlassian**. It opens your Atlassian account's API tokens page. Click **Create API
   token with scopes**, give it a name and an expiry date, pick the **Bitbucket** app, and tick these scopes:
   `read:user:bitbucket`, `read:workspace:bitbucket`, `read:project:bitbucket`, `read:repository:bitbucket`,
   `write:repository:bitbucket` and `admin:repository:bitbucket`. Atlassian's page can't tick them for Anorak.
2. Copy the token (it starts with `ATATT`), paste it into the box and click **Check and save**.

Anorak asks Bitbucket whether it takes the token before saving it, and keeps it the same way as a GitHub token:
encrypted, never shown again, never given to agents or terminals. The page shows the Bitbucket user it signs in as.

Bitbucket doesn't tell Anorak a token's scopes, so the page always says so: a push or a new repository the token can't
make fails then, saying why. When Bitbucket doesn't let it list your workspaces (without `read:workspace:bitbucket`, or
when your account's rights there don't allow it), the page says that too, and you type the workspace when you publish. Bitbucket Data Center (self-hosted) isn't supported.

Anorak doesn't show what Bitbucket writes in its error answers: it says in its own words what went wrong.

### Which sign-in Anorak uses

When you press **Send upstream**, **Send again** or **Fetch now**, Anorak signs in to GitHub with, in this order:

1. the repository's own sign-in, when a repository admin set one under its **Settings → Agents → Host → Upstream** (a token
   or a GitHub App, which can only be set there);
2. else your own sign-in from Git hosts.

It never uses another person's sign-in. What Anorak does by itself, such as fetching upstream's branches before a task
starts, uses only the repository's own sign-in, or none for a public repository. See
[Send work upstream](/ai-workspace/changes/#send-work-upstream).

### From a script

The same is at `/api/v1/user/git-hosts`:

- `GET` lists the hosts and your sign-ins, never a token. A self-hosted GitLab has its address in `base_url`, empty
  for github.com and gitlab.com.
- `POST` with `{"host": "github", "token": "ghp_…"}` checks and saves a token, replacing the one before. For GitLab,
  `{"host": "gitlab", "token": "glpat-…"}`, with `"base_url": "https://git.example.com"` for your own. For
  Bitbucket, `{"host": "bitbucket", "token": "ATATT…"}`.
- `POST /api/v1/user/git-hosts/github/check` checks it again; `DELETE /api/v1/user/git-hosts/github` removes it. For a
  self-hosted GitLab add `?base_url=` with its address, as listed.

```sh
curl -X POST -H "Authorization: token $TOKEN" -H "Content-Type: application/json" \
  -d '{"host": "github", "token": "'"$GITHUB_TOKEN"'"}' https://anorak.example.com/api/v1/user/git-hosts
```

An agent's own token can read them but never sign in, check or remove.

## Publish a repository

A repository admin can publish a repository made in Anorak to GitHub, GitLab (gitlab.com or your own) or Bitbucket. Anorak makes
the repository there (or uses an empty one, or one whose default branch your repository already has), pushes to it,
and keeps it up to date.

1. Open the repository and press **Publish** in its header. Without a sign-in to GitHub, a GitLab or Bitbucket, the dialog asks
   for one first: sign in on your account (above), or give the repository its own GitHub sign-in, then press **Check
   again**.
2. Under **Where**, pick the host (GitHub, then each GitLab you are signed in to, then Bitbucket), the owner (you, one
   of your GitHub organizations, a GitLab group you can make projects in or a Bitbucket workspace, or type another) and
   the name. The line under it says
   whether it is a new repository, an empty one, one that already has this repository's history, or why it can't be
   used.
3. Pick **Private** or **Public**. A new repository is made that way; an existing one keeps its own setting. Pushes to a
   public repository go through the [public check](#the-public-check) first.
4. Pick how it keeps up to date: every push to the default branch, and tags (task branches stay in Anorak); every
   push, all branches; or only when you press **Push now**.
5. Pick what runs [before each push](#before-each-push): nothing, or one agent.
6. Press **Publish**. Anorak opens **Settings → Publish**, where the push shows as it goes.

![The Publish dialog: the Git host, the owner and name with "New repository" under them, Private or Public, the three ways to keep it up to date and what runs before each push](../../assets/publish-dialog.png)

Once published, the header reads **On GitHub**, **On GitLab** or **On Bitbucket** with a dot: green when the last push went through,
amber when pushing is paused, grey while it works. For admins it opens **Settings → Publish**; everyone who can read
the repository gets a link to the repository there when that one is public.

**Settings → Publish** shows the address, how it keeps up to date, the last push and whose sign-in pushes, with
**Push now**, **Change** (how it keeps up to date, and what runs before each push) and **Stop publishing**. It updates by itself. When pushing pauses,
it says why in plain words and what to do: [bring the other side's commits in](#when-the-host-has-commits-anorak-doesnt), the
public check's findings, or [take pushing over with your own sign-in](#when-the-sign-in-that-pushes-stops-working).

![Settings → Publish for a published repository: the address, every push to main and tags, the last push, pushes as the admin's GitHub login, and the Push now, Change and Stop publishing buttons, with the task list on the left](../../assets/publish-card.png)

- **Who pushes:** the repository's own sign-in, else the account sign-in of the admin who published it. Before every
  push Anorak checks again that this person can still sign in to Anorak, is still an admin of the repository, and is
  still signed in to the host. It never switches to someone else's sign-in.
- **What goes:** the default branch and tags, or every branch and tag, never pull request refs, Anorak's own refs or
  notes. Git LFS files go too, with the token only on the request to the host.
- **When:** after each change to what it sends, or only when an admin asks (**Manual**; the first push still goes).
- **Never overwrites:** Anorak never forces a push and never deletes anything there. When the host has commits
  on a branch that Anorak doesn't, publishing pauses before anything is pushed (see below). A tag that it has at
  another commit is left there and named, never moved.
- **One writer:** a repository there takes pushes from one Anorak repository at a time. Anorak refuses to publish
  where a push mirror pushes, since a push mirror overwrites what it finds, and to add a push mirror where a repository
  is published.
- **When it stops:** archived repositories and pull mirrors can't be published. When the host can't find the
  repository any more, publishing pauses until an admin publishes it again. A repository renamed or moved there is
  followed to its new name. When it doesn't answer, Anorak tries again after 1, 2, 4 … minutes, at most an hour apart.

**Stop publishing** makes Anorak forget it; the repository there stays as it is. When a push is running, it is
stopped first, and until it has ended the state reads **stopping** and nothing else can publish or add a push mirror
there.

### On GitLab

GitLab calls a repository a project, and an organization a group; Anorak uses its words in the dialog. Publishing to
a GitLab uses your own sign-in to it (a repository's own sign-in under **Settings → Agents → Host → Upstream** is for GitHub
only), and works the same on gitlab.com and on your own GitLab, at the address it has under
[Settings → AI → Git hosts](#your-own-gitlab).

- **Owner:** you, or a group or subgroup (`acme/web`) where your role lets you make projects. The dialog lists the
  ones GitLab says you can; you can type another, and GitLab decides when the project is made.
- **Private or Public:** a new project is made private or public. An existing internal project counts as public: the
  [public check](#the-public-check) runs on what goes there.
- **Protected branches:** when a GitLab branch protection doesn't let your sign-in push, publishing pauses and says so;
  allow it on GitLab, then press **Push now**.
- **One address:** a GitLab is known by the address you signed in with. A project that GitLab says lives at another
  address (the same GitLab under a second name) is refused: sign in with the address GitLab uses.

### On Bitbucket

Publishing to Bitbucket Cloud (bitbucket.org) uses your own [Bitbucket sign-in](#sign-in-to-bitbucket). Bitbucket
Data Center, run on your own server, isn't supported.

- **Owner:** a workspace. The dialog lists the workspaces you belong to, those you administer first, when the token has
  `read:workspace:bitbucket`; you can type another, and Bitbucket decides when the repository is made.
- **Project:** every Bitbucket repository lives in a project of its workspace. For a new repository the dialog lists
  the workspace's projects (with `read:project:bitbucket`), or you type a project's key; left empty, Bitbucket puts it
  in the workspace's oldest project. An existing repository stays in its own project.
- **Names:** Bitbucket keeps workspace and repository names in lowercase in its addresses; `App` and `app` are the same
  repository there.
- **Who may push:** Anorak asks Bitbucket whether your sign-in may write to the repository. When Bitbucket doesn't let
  the token tell (without `read:workspace:bitbucket`), the dialog says so and the first push tells.
- **Branch restrictions:** when a Bitbucket branch restriction doesn't let your sign-in push, publishing pauses and
  says so; allow it in the repository's **Repository settings → Branch restrictions**, then press **Push now**.
- **Renames and moves:** Anorak follows a repository by Bitbucket's own id, so a rename there is followed. A
  repository moved to another workspace pauses as not found; **Publish again** to its new place finds it.
- **Git LFS:** Bitbucket keeps LFS files on its own storage hosts, which the server's rules for reaching other hosts
  (the migration allow and block lists) must let Anorak reach.

### When the host has commits Anorak doesn't

Someone merged a pull or merge request there, or pushed there: its branch now has commits Anorak's doesn't. Anorak
pauses publishing for the whole repository so they aren't lost, and **Settings → Publish** lists, for each branch that
differs, the commits there that Anorak doesn't have (the newest 30, and how many there are), with two buttons:

![Settings → Publish, paused: GitHub has 2 commits on main that Anorak doesn't, listed with their authors, and the Bring them in and See the commits buttons](../../assets/publish-paused.png)

- **See the commits** opens them on the host.
- **Bring them in** merges them into Anorak's branch as you, the same as if you had pushed the merge yourself: hooks,
  webhooks, Actions and branch protection all see it. When Anorak's branch has nothing new, it simply moves forward to
  theirs. Once no branch differs, pushing carries on by itself; a branch that still differs stays listed.

Their commits stay out of Anorak until you bring them in: Anorak reads them aside, so people who can read the
repository in Anorak don't get them before that. Bring them in leaves Anorak's branch as it was when the two sides
change the same lines (the card names the files), when they have no history in common, or when Anorak doesn't let you
push to the branch (branch protection, protected files, signed commits). The card then shows the commands to do it by
hand:

```sh
git switch main
git pull https://github.com/OWNER/NAME.git main   # or its address on GitLab or Bitbucket
git push origin main
```

It merges exactly the commits the card listed. If more came meanwhile, the next push pauses again and lists them. When
Anorak couldn't read the commits there, the card says so and Bring them in reads them with the repository's own
sign-in, or yours.

### When the sign-in that pushes stops working

Before every push, Anorak checks that the person whose sign-in pushes can still sign in to Anorak, is still an admin of
the repository, and is still signed in to the host, and the host checks the token. When one of those fails (they left, they
are no longer an admin, the token was removed, expired or revoked), publishing pauses with the reason.

Any other admin of the repository can then press **Use my sign-in**: Anorak checks your own sign-in there right then (it must be able to push to the repository there), makes you the admin who publishes it, and pushing
carries on with your sign-in. It never switches to someone else's sign-in by itself. A repository that has its own
GitHub sign-in under **Settings → Agents → Host → Upstream** keeps pushing with that one; when GitHub refuses it, fix it
there.
**Publish again** stays there for moving the repository somewhere else.

### Before each push

An agent or a pipeline can look at what is about to go to the host first. Pick it in the Publish dialog, or later with
**Change**:

- **Nothing:** push straight away.
- **One agent:** pick its model (the engines of the repository's agent host that you are signed in to) and write its
  prompt, for example "Say no if anything looks unfinished". For each branch and tag about to go out, it reads the new
  commits (their messages, the files they change and a read-only copy of the repository at that commit) and answers
  yes or no with its reason. Yes pushes that commit. No holds that branch or tag, and nothing of it is sent; other
  branches still go.
- **A pipeline:** pick one of this repository's pipelines whose file starts on
  [Before publishing](/pipelines/starts/#before-publishing) (from a pipeline repository you can read), or press **Make one**, which opens a new pipeline with
  that start already picked; once it is in production, open the dialog again to pick it. For each branch and tag about
  to go out it runs once on that commit. Agents, prompts and approvals in it all run, and the push waits for it: when
  the run passes, that commit goes; when it fails or is cancelled, that branch or tag is held. See
  [below](#a-pipeline-before-each-push).

An agent runs as you, the admin who saved it, with your own sign-in to that engine on the agent host, the same as an agent in
a pipeline. Before each check Anorak looks again that you are still an admin and still signed in there; when you
aren't, the push is held with that reason and another admin can press **Run it as me** to have it run as them from
then on. Saving it again unchanged, or changing only how the repository keeps up to date, keeps who it runs as; a new
model or prompt runs as whoever saves it. Anorak never runs it with someone else's sign-in by itself.

The agent runs as an Actions run named **Before publishing**, so the repository needs Actions turned on (saving says
so). It has 20 minutes.

While it works, **Settings → Publish** reads **getting ready**, with **Watch it** (its run) and **Skip this time**. When
it says no, or can't finish, it reads **held** with the reason, **See what it said**, **Push anyway** and **Check
again**:

![Settings → Publish, held: the agent said no to main with its reason, and the See what it said, Push anyway and Check again buttons](../../assets/publish-held.png)

- **Skip this time** and **Push anyway** let that one commit go without the agent's yes, and the card says who did it
  and when. The next commit is checked again.
- **Check again** has the agent look at the held commit once more, for example after fixing the agent host.
- A new commit on a held branch is checked by itself; it doesn't wait for the held one.
- A push that lands while the agent works is checked next, once that check ends: never skipped, never sent unchecked.
- With **Only when I press Push now**, the agent checks when you press it, and what it approves goes in that push.

Code and its comments can steer an agent, so treat it as a helper, not a security gate: give it a prompt about what to
look for, and keep secrets out of the repository. The [public check](#the-public-check) still runs on what the agent
lets through.

#### Check and add commits

Under **One agent**, **It may** picks **Only check** (above) or **Check and add commits**. With **Check and add
commits** the agent can also write what the push should carry, such as release notes or a version bump:

- For a branch it works as an ordinary [task](/ai-workspace/changes/#before-each-push-tasks) of the admin it runs as,
  on a branch of its own made at the commit about to go out, and answers yes or no when it is done. It has 60 minutes.
- On yes its commits land on the branch here first, through the normal push as that admin, then go to the host
  together. Its own commits don't start another check.
- If the branch moved while it worked, its commits are dropped and the new commit is checked.
- If [branch protection](https://docs.gitea.com/28/usage/access-control/protected-branches/) or another push rule
  refuses them, the push is held with the reason, and its branch stays with its commits. **See its task** opens it; **Push anyway** sends the checked commit without them.
- Tags are only checked, as an Actions run, so the repository still needs Actions turned on.

The dialog, and the card under **before each push**, say when branch protection doesn't let the admin push to a branch
that is published. The agent uses that admin's own agent settings and sign-in, so anything that admin's tasks may do,
this one may too: pick an admin whose agents you trust with the repository.

#### A pipeline before each push

Nobody presses Run on it, so it runs as a schedule does: it never waits for anyone's approval to start, and each agent,
prompt and tool node in it runs as the person its node names in `when-no-starter`, with that person's own sign-in
(see [who a node runs as](/pipelines/nodes/#who-an-agent-node-runs-as)), never with yours or the presser's. Its run posts no
commit status, so nobody can make it a required check by accident, and its page in **Runs** is what **Watch it** and
**See the run** open. **Skip this time**, **Push anyway** and **Check again** work as for an agent; there is no **Run
it as me**.

- It has 24 hours, so an approval node in it can wait for a person. Past that the push is held.
- Only the run Publish started for that commit decides it: a re-run, or another run of the same pipeline, never does.
- When the pipeline is gone, switched off, or its file has problems, the push is held with that reason; fix it (or
  pick another in **Change**), then **Check again**. Renaming the file keeps it picked.
- A pipeline can push to the branch it checks, for example to add release notes; that new commit is checked by
  itself next. When its runs moved the branch in three checks in a row, the next push is held, so a pipeline can't
  loop on its own commits; **Check again** or **Push anyway** starts the count over, and so does any push by a
  person.

### The public check

Before anything goes to a public repository, Anorak reads the new commits (their changes and messages) for what looks
like a secret. A finding stops the push, and nothing is sent. Each finding names the rule, the file, the line and the
commit; an admin can mark it **Not a secret** in **Settings → Publish**, which holds for that one place only, and
push again.

It looks for:

- private keys (`-----BEGIN … PRIVATE KEY-----`);
- AWS access and secret keys, GitHub, GitLab, Slack, Stripe, Google, OpenAI, Anthropic, npm, PyPI, Hugging Face,
  DigitalOcean, Shopify, SendGrid, Twilio and Azure Storage keys and tokens, Slack and Discord webhooks;
- a password, secret or API key written out in a file, outside tests and fixtures, unless it looks like a
  placeholder or a reference such as `${DB_PASSWORD}`.

It catches common mistakes, not every secret. It misses:

- keys and tokens of services not listed above, and secrets with no known shape (a random string under a plain name);
- passwords under eight characters, using fewer than three of lower case, upper case, digits and symbols, or split
  or encoded;
- binary files;
- what a commit adds to one file past its first 1 MiB: the rest is skipped and counted in the publish state;
- anything already on the host.

A private repository isn't checked.

When the check can't finish (it reads for at most ten minutes), publishing pauses; an admin can let that one push go
without it with **Push once without the check**, and **Settings → Publish** says who did and when.

### Publish from a script

Repository admins can use `/api/v1/repos/{owner}/{repo}/publish`:

- `GET` is where the repository is published, its state, why it paused and what the public check found.
- `GET …/publish/owners` lists the `hosts` you can publish it to and who you can publish it under on one of them
  (`?host=gitlab&base_url=…` picks one; the first by default); `GET …/publish/target?host_owner=…&host_name=…` checks
  a place there, with the same `host` and `base_url` (GitHub by default). On Bitbucket its answer lists a new
  repository's `projects` (`projects_unread` when Bitbucket didn't let the sign-in list them), and `push_unknown` when
  it couldn't say whether the sign-in may push.
- `POST` with `{"owner": "you", "name": "app", "private": true, "sync": "default"}` publishes it to GitHub; add
  `"host": "gitlab"`, and `"base_url"` for your own GitLab, to publish to a GitLab, or `"host": "bitbucket"` with a
  workspace as `owner` (and `"project"` with a project's key, for a new repository) for Bitbucket. `sync` is `default`, `all` or
  `manual`. The state names the `host`, `base_url`, `host_name` and `address`.
- `PATCH` with `{"sync": "all"}` changes how it keeps up to date.
- `POST …/publish/push` pushes now; `{"skip_check": true}` lets one push go without a public check that couldn't run.
- `POST …/publish/not-secret` with a finding's `rule`, `path`, `line` and `commit` marks it not a secret.
- `POST …/publish/bring-in` with `{"branch": "main", "theirs": "<commit>"}` brings the commits there on that branch in
  (`theirs` is optional: the commit the state shows). The state's `branches` list their `commits` (the newest 30,
  merges left out, as Send upstream lists them), their `commit_count` and `compare_url`; a branch that couldn't be
  merged has `not_merged` (`conflict`, `protected`, `refused` or `unrelated`), its message and the `conflicts`. A
  `409` answers `stale` when their branch moved since, `busy` while a push runs, `moved` when Anorak's branch moved.
- `POST …/publish/take-over` pushes with your own sign-in from now on, when the state's `take_over_allowed` says it can.
- `PUT …/publish/before-push` with `{"kind": "agent", "engine": "claude", "model": "…", "prompt": "…"}` sets what runs
  before each push (`{"kind": "nothing"}` for nothing); `POST` and `PATCH` take the same object as `before_push`. The
  state's `before_push` is the choice and who it runs as, and `attempts` are the agent's checks, one per branch or tag:
  its `state` (`starting`, `running`, `passed`, `held`), why it is held (`reason`: `said_no`, `run_failed`,
  `cant_start`, `runs_as` or `actions_off`, and `message`), its `run_url`, and `waiting_to_send` when what it approved
  hasn't gone yet.
- `POST …/publish/attempts/skip`, `…/attempts/push-anyway` and `…/attempts/check-again` with an attempt's `ref` and
  `attempt` act on that attempt only; a `409` answers `stale` when it changed meanwhile.
- `POST …/publish/before-push/take-over` has the agent run as you from now on.
- `DELETE` stops publishing.

An agent's own token can read the publish state but never publish, push, change or stop it.
