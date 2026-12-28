# Themes: how Anorak's styles take their colours

A theme is one file, `web_src/css/themes/theme-<name>.css`. Vite builds every file in that folder, and `services/webtheme` finds them (an admin's own files under `custom/public/assets/css/` too) and reads the name, light or dark and the colour-blind kind from the file's `gitea-theme-meta-info` block. `index.css` loads first and the theme's file after it, so a theme file wins over a style file at the same weight.

## The page says light or dark

`templates/base/head.tmpl` and `templates/status/500.tmpl` put the theme file's `--theme-color-scheme` line on the page:

```html
<html data-theme="gitea-dark" data-color-scheme="dark">
```

The value is `dark`, `light`, `auto`, or empty for a file without the line. Styles that need a different step in a dark theme pick it from that, never from the theme's name:

```css
:root:where([data-color-scheme="dark"]) .agent-task {
  --agent-preview-view: var(--color-nav-bg);
}
@media (prefers-color-scheme: dark) {
  :root:where([data-color-scheme="auto"]) .agent-task {
    --agent-preview-view: var(--color-nav-bg);
  }
}
```

`:where()` keeps the weight of a plain `:root`, so a theme file can still set the variable itself. A file with no line gets the light set. The lint (`selector-disallowed-list` in `stylelint.config.ts`) forbids `[data-theme…]` in a selector outside the themes folder; tippy's own `.tippy-box[data-theme="…"]` is left alone.

## Anorak's own colours

Gitea's variables (`--color-body`, `--color-secondary`, `--color-text`, …) cover the greys, the page and the code colours. Anorak adds fifteen for its own colour and its status colours. Their values for Light, Dark, Auto and the colour-blind versions are in `web_src/css/modules/theme-defaults.css`, picked by light or dark; a theme file that sets none of them gets the same.

| Variable | For |
| --- | --- |
| `--color-anorak-accent` | the theme's colour as a fill or a line: send buttons, ticks, the picked tab, spinners, the top bar's logo and the Ai mark |
| `--color-anorak-accent-tint-rgb` | what its see-through tints are made of, as `r, g, b` |
| `--color-anorak-accent-text` | the theme's colour for words, links and icons on the page |
| `--color-anorak-accent-light` | its lighter step |
| `--color-anorak-accent-contrast` | words and icons on an accent fill |
| `--color-anorak-amber`, `-amber-tint-rgb`, `-amber-text` | "waits for you": a mark, its tints, words |
| `--color-anorak-green`, `-green-tint-rgb`, `-green-text`, `-green-contrast` | fine, running: a mark, its tints, words, words on a green fill |
| `--color-anorak-red`, `-red-tint-rgb`, `-red-text` | failed, stopped: a mark, its tints, words |

A tint is written `rgba(var(--color-anorak-accent-tint-rgb), .14)`.

## Writing a page colour

A page's own colour variables (`--jb-*`, `--ap-*`, `--inbox-*`, `--pb-*`, …) are defined once, from the theme's variables and the fifteen above, with a second line under the dark selectors only where a dark theme takes another step. No colour is written out, with these exceptions:

- drop shadows, the dimming behind a dialog and the key-cap wash: black or white at a strength, picked by light or dark;
- an engine's own tile colour (`--eng-bg`, `--au-claude`, `--pb-claude`, `--pb-codex`) and the white page behind a doc that sets no background;
- the favicon, the wordmark, `logo.svg` and the offline page, which stay Anorak's purple in every theme.

## Light's and Dark's own shades

Light and Dark draw Anorak's pages as their mockups do, and some of those shades differ a little from what the theme's variables give (`#2f3140` for a line where `--color-secondary` is `#2a2c3a`). Those shades are at the end of `theme-gitea-light.css` and `theme-gitea-dark.css`, on the selector the variable has in its style file, under the built-in themes' names:

```css
:root:is([data-theme="gitea-dark"], …, [data-theme="gitea-auto-tritanopia"]) .agent-profiles { --ap-line: #2f3140; }
```

Only the nine built-in themes get them. A theme under any other name, also one that `@import`s Dark, takes every page colour from its own variables. A new page colour needs no line there unless Light or Dark should differ from the theme's variables.

## A new theme file

It sets every variable in `theme-gitea-dark.css`'s `:root`, the fifteen above, `color-scheme`, and the meta lines (`--theme-display-name`, `--theme-color-scheme`). It leaves out the blocks under the built-in names. What it doesn't set of the fifteen it gets from `theme-defaults.css` by its light-or-dark line: Light's values without one.

The other meta lines are the card's: `--theme-description`, `--theme-browser-color` (the top bar, for a phone browser's own bar and the installed app) and the four `--theme-preview-*` colours. Write each colour in quotes, or the build may rewrite it into a form the reader doesn't take.

Terminal, Mono and Ember (`theme-anorak-*.css`) are written this way, and show two more things a theme can do:

- **Dark words on a fill.** Their `--color-white` is the dark colour that words on a filled button take, because their fills are light. The few places that use `--color-white` for a light mark on a dark surface (a modal's close cross, a switch's knob when off, the alert's strong words on Home) get their own rule at the end of the theme file.
- **Its own letters.** Terminal sets `--fonts-override`, the `--fonts-default-override-<lang>` lines (a language sets `--fonts-override` itself, from those) and `--fonts-theme`. The last one is for the few places with a font of their own (the pipeline builder's labels and fields, the old editor's toolbar, the activity chart), which read `var(--fonts-theme, <their own font>)`: a language's `--fonts-override` must not reach them in the other themes.
