---
title: Outside sources
head:
  - tag: title
    content: "Search websites, git and Kiwix in Drive | Anorak"
description: Fetch websites and git repositories into Drive search, or search Kiwix libraries live, and link them to repositories.
---

An outside source is a website whose pages Anorak fetches into Drive search: a product's documentation, a team handbook,
a wiki on your lab network. It can also be a [git repository](#git-repositories), whose text files Anorak reads the
same way, or a [Kiwix library](#kiwix-libraries), which Anorak searches live instead. Its pages are searched in
[your own Drive](/drive/more/#your-own-drive) and in every repository you link it to, next to the Drive's own files, and anyone who can read that Drive can open the text Anorak fetched, even when the
site itself needs a login or a network they don't have.

Agents search them too: see [Agents read and change the Drive](/drive/agents/#agents-read-and-change-the-drive).

## Add a source

Open **Settings → AI → Sources** (`/user/settings/sources`). The page lists your sources, each with its address, kind,
pages found, how its last fetch went and how many repositories it's linked to. Under the list, **Add source** takes:

- **Kind**: **Website**, **Website with login** for a site that needs one, **Kiwix library** (see
  [Kiwix libraries](#kiwix-libraries)) or **Git repo** (see [Git repositories](#git-repositories)). A login is either a user name and
  password (HTTP Basic) or one header, such as `Authorization: Bearer …` or a header whose name starts with `X-`.
  Anorak sends it only to pages under the address, never to other paths on the host or another site a page links to or redirects to, and never shows it
  again: editing the source later leaves the login fields empty, and leaving them empty keeps the saved login.
- **Name**, unique among your sources.
- **Address**, such as `https://wiki.example.com/docs/`. Anorak fetches only pages under it: the same host and port,
  in that folder or below. It reads the site's `robots.txt` and follows what it allows for Anorak, starts from the
  site's sitemap when it has one, and otherwise follows links from page to page. It reads HTML, Markdown, text and
  PDF pages, as Drive search does files, and skips other files.
- **Page cap**: the most pages the source keeps, 500 by default. The server sets the highest cap allowed (`[anorak.docs] MAX_SOURCE_PAGES`,
  5,000 by default, up to 100,000); pages beyond the cap aren't kept.
- **Refresh**: **Daily** (the default), **Weekly**, or **Only when I press Fetch now**.

**Test** asks the address for its first page with the login in the form and shows the answer next to the button, such
as *The address answered: 200, text/html*, or what went wrong. Nothing is saved. **Add source** saves it and fetches it
right away. You can have 20 sources by default; once you have as many as the server allows, the form says so.

![Settings → AI → Sources with three sources (fetched, partial, failed with its reason) and the Add source form with a Test result](../../../assets/docs-sources.png)

Anorak reaches public addresses only. A site on your own network, such as `wiki.lab.example` or `192.168.1.20`, works
once your site administrator lists its IP address (`192.168.1.20`, or `192.168.1.20:8443` for one port), or a range
such as `private`, in `ALLOWED_HOST_LIST` under `[security]` in `app.ini`, the same list
[MCP servers](/install-and-upgrade/#mcp-servers) use; a host name isn't enough for an address on your own
network. Until then, Test and the fetch fail for that address.

## A source's page

Click a source to open its page. It shows its status (fetched and when, fetching with the pages found so far, failed
with the reason, or partial), how many pages it keeps of its cap, when it's fetched next, and the repositories it's
linked to.

![A source's page with its status, the repository it's linked to and the list of its pages](../../../assets/docs-source.png)

- **Fetch now** fetches it again at once; a fetch that's already running isn't started twice. A fetch skips pages
  that haven't changed since the last one, and removes the pages the site no longer has. A fetch that fails on the
  address itself (the site doesn't answer, or refuses the login) keeps every page the source had.
- **Edit** changes its name, address, login, page cap or refresh. A new address or login (for a git repository, also
  a new branch or folder) empties the source and fetches it again.
- **Delete** deletes the source with every page it fetched, after you confirm. It leaves every repository it was
  linked to, and its pages are out of search at once.

**Pages** lists every page the source keeps, fifty at a time, with a box that filters them by title or path. Each row
shows the page's title and path, whether text was found on it, and when it was fetched; a page whose last fetch failed
says so and keeps its last good text. Click a title to read the text Anorak fetched.

## Link a source to a repository

A repository's administrators link sources under **Settings → Agents → Host → Outside sources**. The section lists the
sources linked to the repository, with whose they are, their kind, pages and last fetch, and **Link source** links one
more. You can link only your own sources, so nobody else's login reaches a repository through you. Any administrator
of the repository can **Unlink** a source, which takes its pages out of the repository's search at once.

![Settings → Agents → Host → Outside sources with one linked source, one paused source and the Link source list](../../../assets/docs-repo-sources.png)

Everyone who can read the repository's Drive can search and read a linked source's pages, also pages fetched with your
login, so link a source with a login only where all of them may read what it holds.

A link belongs to the person who made it. While that person isn't an administrator of the repository (they were
removed, or the repository moved to an owner where they aren't one), the source is **paused** there: it isn't
searched, and the section says *Paused: name is no longer an admin here*. It comes back by itself once they're an
administrator again, and any administrator can unlink it meanwhile.

## Search outside sources

When the Drive's search has more than its files to look in, a row of filters shows under the search box: **All**,
**Files**, **Artifacts** (when you can read the tasks' artifacts) and one for each source, up to four, then **More
sources** for the rest. **All** searches everything; the others search only that.

![Drive search for a word found in two files and three pages of a source, with the All, Files and source filters](../../../assets/docs-source-search.png)

A source's page in the results shows the source's icon, the page's title, the source's name, when it was fetched, its
best passages and **Open original ↗**, which opens the page on the site. The title opens the **fetched text**: the
page's text as Anorak fetched it, with *Fetched from* the page's address and when, and **Open original ↗**. It's
reference only, the text as the site gave it, without its pictures or layout.

![A source's fetched text with the address it came from and Open original](../../../assets/docs-source-text.png)

## Git repositories

A source of kind **Git repo** reads the text files of one branch of a repository, such as a project's `docs` folder.
Its form takes, besides the name, page cap and refresh:

- **Address**: the repository's clone address, such as `https://github.com/ansible/ansible-documentation.git`.
  It starts with `https://` (or `http://`); `ssh://`, `git://` and `file://` addresses and `git@host:path` aren't
  fetched, and an address with a user name or password in it is refused.
- **Branch**, empty for the repository's default branch.
- **Folder**, such as `docs`, for the files in that folder and below; empty for the whole repository.
- **Token**, only for a private repository: a personal access token that can read it, on GitHub, GitLab, Gitea,
  Forgejo or Anorak. Anorak sends it only to the clone address, as HTTP Basic, and never shows it again: leaving the
  field empty keeps the saved token, and **Remove the saved token** removes it.

![Settings → AI → Sources with a Git repo (branch main, folder docs/, nine pages, fetched) beside a website source](../../../assets/docs-source-git-sources.png)

**Test** asks the repository for the branch and answers *The repository answered: branch main at 1a2b3c4d5e*, or what
went wrong, such as a branch it doesn't have or a private repository without a token.

![The Add source form with Git repo picked: name, address, branch, folder and token, and the Test result "The repository answered: branch main at" with the commit](../../../assets/docs-source-git-form.png)

Anorak never checks the repository out. It clones only the branch's latest commit without the files' contents, lists
the files under the folder, and reads the text ones, each up to 2 MiB, up to the page cap, in path order: Markdown
(`.md`, `.markdown`), text (`.txt`), reStructuredText (`.rst`), AsciiDoc (`.adoc`, `.asciidoc`, read as plain text)
and HTML (`.html`, `.htm`). A page is named by its path in the repository, such as `docs/install.md`, and titled by
its first heading (Markdown's `#`, AsciiDoc's `=`, reStructuredText's underlined title, HTML's title), else by its
file name. Symbolic links and submodules are skipped, so nothing outside the repository's own files is read. A file
stored in Git LFS is listed with *no text: the file is stored in Git LFS*, and a file over 2 MiB with *no text: it's
larger than 2 MiB*.

![A git source's page with its branch and folder, the commit it read and its pages, one marked "no text: the file is stored in Git LFS"](../../../assets/docs-source-git.png)

A fetch first asks for the branch's latest commit: when it's still the one the source last read in full, nothing else
is fetched. Otherwise only the files whose content changed are read again, and files gone from the folder leave the
source. The source's page shows its branch, folder and the commit it read. **Open original ↗** opens a file on the
repository's site at that commit: GitHub's and GitLab's pages, and Gitea's for any other host, which Forgejo and
Anorak share.

![Drive search for a word found in files, website pages and the pages of a git repository, each labelled with its source](../../../assets/docs-source-git-search.png)

A clone may take 200 MiB on disk and a fetch 10 minutes. A fetch that reaches either before the clone finished fails
(pick a folder, or a smaller repository); one that reaches them later is partial and keeps what it read.

Anorak clones through the same git proxy that repository migrations and mirrors use, so a git repository follows
`ALLOWED_HOST_LIST`, `BLOCKED_HOST_LIST` and `EGRESS_MODE` under `[migrations]` in `app.ini`, not `[security]`: one on
your own network needs its IP address listed there.

## Kiwix libraries

[Kiwix](https://kiwix.org/) keeps whole sites offline as books: Wikipedia, Stack Exchange sites, DevDocs and more, served
by [kiwix-serve](https://wiki.kiwix.org/wiki/Kiwix-serve). Add one as a source of kind **Kiwix library** with the
library's own address, such as `http://library.example.com:8080/`, including the path when kiwix-serve runs under one
(`--urlRootLocation`). A library takes no login, page cap or refresh. **Test** reads its catalog and answers *The
library answered: 17 books*.

Anorak doesn't copy a library. It searches it live, through the library's own search, so a search finds anything in
its books, also in one of 400,000 pages, but needs the library to be up while you search. Anorak keeps only the books
you picked and the catalog it last read, which it reads again daily and when you press **Fetch now**: the source
shows *Answered* and when, or *Didn't answer* with the reason, keeping the last catalog.

![Settings → AI → Sources with a Kiwix library (4 of 5 books, searched live, answered) beside a website source](../../../assets/docs-source-kiwix-sources.png)

The library's page lists its books to search, each with how many articles it holds. Every book is ticked when you add
the library (the first 20 when it has more); a source searches at most 20 books. Untick the ones you don't want and
**Save**. A book the library updates stays ticked.

![A Kiwix library's page with its books and their article counts, one book unticked](../../../assets/docs-source-kiwix-books.png)

A library isn't part of **All**, as each search waits on the library: under All's results, a note says *Not searched
here: name (searched live on the library). Search it ›*, which picks the library's filter. With its filter picked,
results come from the library, in the library's own order, taking one from each book in turn, with the library's
passages, a *source · book* label and **Open original ↗**. The title opens the page's text, read live from the library
when you open it and not kept in Anorak.

![Drive search for a word under All, with the note that the Kiwix library isn't searched here and Search it](../../../assets/docs-source-kiwix-search-all.png)

![Drive search with the library's filter picked: results from several books, each with a source · book label](../../../assets/docs-source-kiwix-search.png)

![A library page read live, with the address it came from and Open original](../../../assets/docs-source-kiwix-text.png)

When the library doesn't answer, is slower than 15 seconds, or a picked book is gone from it, the search says *name
didn't answer* and why, instead of showing no results. A server makes at most four calls to libraries at once and
reads at most 1 MiB of each answer. A library on your lab network needs its IP address in `ALLOWED_HOST_LIST`, as above.
