# Anorak docs

The user docs for Anorak, an [Astro Starlight](https://starlight.astro.build/) site at https://docs.anorak.sh.
Promoting a release to production publishes it there
([docs/anorak/releases.md](../anorak/releases.md#promoting-to-production)). CI builds it, checks its links, and serves
the build of the last run that deployed, from develop or a pull request in this repository, on the local Docker host
(`tools/docs-local.sh`, port `DOCS_LOCAL_PORT` or 4322) for a look before it goes public; a failed deploy keeps the
last site and doesn't fail CI. Pages are Markdown in `src/content/docs/`, images in `src/assets/`, and the sidebar order
is in `astro.config.mjs`.

The sidebar is grouped. A long page becomes a chapter: a folder whose `index.md` keeps the page's old address, and
a group in the sidebar with its pages in reading order.

Links between pages start at the site's root, like `/agent-hosts/#connect-claude-codex-opencode-gemini-cli-or-antigravity`.
The build fails on a link to a page or heading that doesn't exist.

```sh
pnpm install
pnpm build    # into dist/, checking every link
pnpm preview  # serves dist/
```

A change to what users see in Anorak updates the page that describes it in the same pull request.

## The changelog page

`src/content/docs/changelog.md` follows the GitHub Projects that hold Anorak's planned work:

- **A new Project** gets a short section in **Coming next**, named after its feature, saying what people will be able
  to do, in a docs-only pull request opened when the Project is made. A Project that only holds checks, fixes or
  development work (CI, the production move) gets none.
- **A finished Project** (closed, or all its issues done) has its section brought in line with what was built, then
  moved under **In the next release**, at the top of **Released**, which that pull request adds when it isn't there.
- **A release** turns **In the next release** into its own heading, with its date and the smaller changes since the
  last release promoted to production
  ([docs/anorak/releases.md](../anorak/releases.md#cutting-a-release)). Only promoted releases are listed.

Write for the people using Anorak: what they can do, linked to the page that explains it. Production drops links to
the development repository's issues and pull requests, so the page has none.
