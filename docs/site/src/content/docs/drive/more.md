---
title: More ways in
head:
  - tag: title
    content: "Drive API and replacing the wiki | Anorak"
description: The Drive API for scripts, your own Drive, and how the Drive replaces the wiki.
---

Other ways to reach the Drive: its API, a Drive of your own outside any repository, and moving a wiki into it.

## Use the Drive from a script

The Drive has an API for scripts and agents, with the same rules as the page: anyone who can read the code reads, and
people who can write the code write. A repository's Drive is under `/api/v1/repos/{owner}/{repo}/drive` and your own
under `/api/v1/user/drive`. Paths go in the address with each part escaped, as `notes/a%20b.md`.

| Request | What it does |
|---|---|
| `GET folders` or `GET folders/{folder}` | Lists a folder: the folders in it, then its files |
| `GET files/{path}` | A file with its kept revisions |
| `GET raw/{path}` | Downloads the file, or a kept revision with `?rev=` |
| `PUT files/{path}` | Uploads the request's body as the file's new revision, or a new file; `?new=true` refuses to replace one, `?base_revision=` refuses if someone changed it since |
| `PATCH files/{path}` or `PATCH folders/{folder}` | Moves or renames it: `{"to": "new/path"}` |
| `POST restore/{path}` | Restores a kept revision: `{"revision": 12}` |
| `DELETE files/{path}` or `DELETE folders/{folder}` | Moves it to Deleted files |
| `GET bin` | Lists Deleted files, newest delete first, each with its `id`, its `group` (one delete) and when it `expires` |
| `GET bin/{id}/raw` | Downloads a file in Deleted files |
| `POST bin/{id}/restore` | Puts it back where it was, or at `{"to": "new/path"}`; `{"group": true}` puts back every file of the same delete |
| `DELETE bin/{id}` or `DELETE bin` | Deletes one file in Deleted files for good, or empties it |
| `GET artifacts`, `GET artifacts/{task}` | Tasks with artifacts, newest change first, or one task's |
| `GET artifacts/{task}/files/{path}`, `GET artifacts/{task}/raw/{path}` | An artifact with its revisions, or its file |
| `POST artifacts/{task}/copy/{path}` | Copies an artifact into the Drive: `{"to": "reports/report.md"}` |
| `DELETE artifacts/{task}/files/{path}` | Deletes an artifact |

```sh
curl -X PUT -H "Authorization: token $TOKEN" --data-binary @plan.pdf \
  https://anorak.example.com/api/v1/repos/acme/handbook/drive/files/specs/plan.pdf
```

A token needs **repository** access (read, or read and write to change files); your own Drive also needs **user**
access, and a public-only token can't reach it.

## Your own Drive

Besides each repository's Drive, everyone has a Drive of their own, for notes, manuals and specs that belong to you
rather than to one repository. Open it from **Settings → AI → Drive** (`/user/settings/drive`).

![Your own Drive in Settings, with a folder of notes and a PDF manual](../../../assets/docs-personal.png)

It works like a repository's Drive: upload, folders, Markdown editing and preview, history and restore, and search.
It has no **Artifacts** view, and links in its Markdown open other files in your own Drive. Your agents can read it
in your own tasks (see [Agents read and change the Drive](/drive/agents/#agents-read-and-change-the-drive)).

Only you can see it. There's no address for anyone else's Drive, and nobody else reaches your files through a link or
a file's number, not even a site administrator using Anorak. It holds 10 GiB by default (a site administrator can change that), counting the revisions kept;
the line under the list shows how much is used. It has its own [Deleted files](/drive/#deleted-files). Deleting your account
deletes it.

## The Drive and the wiki

New repositories have no wiki. Existing wikis stay on and keep their pages. A repository that needs a wiki turns it on
under **Settings → Repository → Wiki**; **Wiki** then shows as a tab in the repository header for everyone who can read it.

What the Drive doesn't do that the wiki did:

- There's no `git clone` of the Drive and no public API for it; only agent tasks read it, through their own
  connection to Anorak. The wiki's REST endpoints and its `.wiki.git` repository stay the wiki's.
- Access follows the repository's **Code** permissions, not the wiki's own.
- Forks, templates and per-repository exports (`anorak dump-repo`) don't copy the Drive.

### Move a wiki into the Drive

A site administrator copies wikis into their repositories' Drives with `anorak admin docs convert-wikis` on the server
(see [The anorak command](/install-and-upgrade/#the-anorak-command)):

1. Run it without options first. It's a dry run: it writes nothing and lists, per repository, what it would do.
2. Stop the Anorak service, run it again with `--write --repo owner/name` (repeat `--repo` for more, or use `--all`)
   and `--server-stopped`, then start the service again. A site whose servers share a Redis `[global_lock]` can skip
   the stop and `--server-stopped`. `--as username` picks who the files are written as; it defaults to the agents
   instance's owner.
3. `--check` later compares the Drives with their wikis again, writing nothing.

Each page of the wiki's default branch becomes a Markdown file named by its title (`Home-Page.md` becomes
`Home Page.md`) with its latest content, and its links to other pages and files are changed to open them in the Drive.
Every other file keeps its path. It skips, with the reason and the file's wiki link: files the Drive doesn't take
(type, size, or no room left), pages over 100 MiB, symlinks, and pages whose name clashes with a folder. Two pages whose names differ only
in case both come over, the second with ` (2)` added. A file already in the Drive is never changed, except a page an
earlier run wrote that nobody has edited since: the same content counts as already there, anything else is a conflict,
and links to it keep opening the wiki. Pages are first written with their links opening the wiki, and switched to the
Drive once what they link to is there, so a page never links to a Drive file that's missing. Mirrors and archived
repositories are left out. A page whose links it can't prove open the same thing in the Drive is still copied and
listed as needing review.

The command exits 0 when everything is in the Drive, 2 when something was skipped, is in conflict or needs review, and
1 when a write failed or the check found a file missing or different from the wiki's, a conflict included. Running it again adds nothing that's already
there. The wiki itself is never changed: it stays as a backup until you turn it off in the repository's settings.
