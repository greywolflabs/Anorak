# Anorak docs

The user docs for Anorak, an [Astro Starlight](https://starlight.astro.build/) site at https://docs.anorak.sh.
Promoting a release to production publishes it there
([docs/anorak/releases.md](../anorak/releases.md#promoting-to-production)). CI builds it and checks its links, and
publishes develop's docs as a preview on the development repository's GitHub Pages address, built with `DOCS_SITE` and
`DOCS_BASE` for that address's `/Anorak` base. Pages are Markdown in `src/content/docs/`, images in `src/assets/`, and
the sidebar order is in `astro.config.mjs`.

The sidebar is grouped. A long page becomes a chapter: a folder whose `index.md` keeps the page's old address, and
a group in the sidebar with its pages in reading order.

Links between pages start at the site's root, like `/agent-hosts/#connect-claude-codex-opencode-gemini-cli-or-antigravity`; the preview build puts
its base in front of them in the built pages. The build fails on a link to a page or heading that doesn't exist.

```sh
pnpm install
pnpm build    # into dist/, checking every link
pnpm preview  # serves dist/
```

A change to what users see in Anorak updates the page that describes it in the same pull request.
