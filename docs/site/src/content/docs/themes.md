---
title: Themes
head:
  - tag: title
    content: "Themes: Dark, Light, Terminal, Mono and Ember | Anorak"
description: Pick how Anorak looks from the cards under Settings → Appearance, from Dark, Light and Auto to Terminal, Mono and Ember. Set the default or limit the list for your server, and give your own theme file a card.
---

A theme changes Anorak's colours for you alone. Sizes, spacing and where things sit stay the same in every theme.

## The themes

| Theme | What it looks like | Name in `app.ini` |
| --- | --- | --- |
| **Dark** | Dark slate with purple. The default. | `gitea-dark` |
| **Light** | White with purple. | `gitea-light` |
| **Auto** | Light or Dark, following your device. | `gitea-auto` |
| **Terminal** | Black with one green, and typewriter letters everywhere. | `anorak-terminal` |
| **Mono** | Black and white, with colour only where it means something: waiting, fine, failed. | `anorak-mono` |
| **Ember** | Warm grey with orange. | `anorak-ember` |

Dark, Light and Auto each come in two more versions for people who are colour-blind, one for red and green and one for
blue and yellow. They change the colours of added and removed lines.

Terminal, Mono and Ember are dark. As in every theme, amber means something waits for you, green means fine and red
means failed. In these three the task list's marks also differ by shape, so you can tell them apart without colour: a
dot waits for you, a ring is working, a tick is finished and a cross failed. In Terminal and Mono a link in a sentence
is underlined, because its colour is close to the words around it.

![Home in the Terminal theme: black, with green typewriter letters and a green Start task button](../../assets/theme-terminal.png)

![Home in the Mono theme: black and white, with an amber dot on the task that waits for you](../../assets/theme-mono.png)

![Home in the Ember theme: warm grey, with an orange logo and an orange Start task button](../../assets/theme-ember.png)

## Pick a theme

Press your picture at the top right and pick **Settings**, then **Appearance** in the menu on the left. Under
**Theme**, each theme is a card with a small preview in its own colours. Press a card, then **Update Theme**: the page
comes back in that theme. The theme is saved on your account, so every device you sign in on shows it, the
[phone app](/phone-app/) too. On a phone the browser's own bar takes the colour of the theme's top bar.

![Settings → Appearance: the themes as cards, each with a small preview, its name and a radio mark, then the colour-blind versions and the Update Theme button](../../assets/settings-themes.png)

- **Auto** follows your device's light or dark setting.
- Under the cards, **Color blindness Theme Support** lists the colour-blind versions of Auto, Light and Dark, for
  red-green and for blue-yellow.
- With the keyboard: Tab to the cards, the arrow keys go from one theme to the next, typing a letter jumps to the next
  theme whose name starts with it, and Tab goes on, past the **Color blindness Theme Support** link, to
  **Update Theme**.

The footer of most pages also has the themes as a list, at the bottom right under the current theme's name. A pick
there is saved on your account like one from the cards. People who aren't signed in see the server's default theme,
and a theme they pick in the footer is kept in that browser.

## Terminal's letters

Terminal shows all of Anorak in the typewriter (monospace) font your device has, for example SF Mono on a Mac or
Consolas on Windows. Its letters are wider than the usual ones, so a line holds a little less. Code keeps the code font
in every theme.

## For admins: the default and the list

Both settings are under `[ui]` in `/etc/anorak/app.ini` and use the names from the table above.

```ini
[ui]
; the theme for new accounts and for people who aren't signed in
DEFAULT_THEME = anorak-ember
; the themes people can pick from; leave it out to offer every theme
THEMES = gitea-auto,gitea-light,gitea-dark,anorak-terminal,anorak-mono,anorak-ember
```

Restart Anorak after a change (`sudo systemctl restart anorak`; a Mac's command is under
[Install and upgrade](/install-and-upgrade/#start-at-boot)). Someone whose saved theme is no longer in the list gets
the default.

## Your own theme file's card

A theme file a site admin adds as `/var/lib/anorak/custom/public/assets/css/theme-<name>.css` shows as a card too,
named `<name>`, with a plain grey preview. Make the folders if they aren't there, add `<name>` to `THEMES` if that
list is set, and restart Anorak so it finds the file. The file can say what it is in a `gitea-theme-meta-info` block:

```css
gitea-theme-meta-info {
  --theme-display-name: "Harbor";
  --theme-description: "blue and sand"; /* the small line under the name */
  --theme-color-scheme: "dark"; /* or "light", or "auto" */
  --theme-browser-color: "#0b1522"; /* the top bar, which a phone's browser gives its own bar */
  --theme-preview-bg: "#0f1b2d"; /* the card's preview: the page */
  --theme-preview-line: "#2c4160"; /* lines */
  --theme-preview-text: "#e8e2d0"; /* words */
  --theme-preview-accent: "#e0b973"; /* buttons and links */
}
```

Each colour is a plain hex colour of three or six digits. With anything else in a preview line, or one of the four
missing, the card keeps the plain preview. Without `--theme-browser-color`, or with anything but a plain hex colour
there, the browser's bar takes Dark's or Light's top bar colour. A theme that follows the device can add
`--theme-preview-bg-light`: its card then shows that colour and `--theme-preview-bg` side by side, as Auto's does.

## Your own theme file on Anorak's pages

Home, the task pages, the jump box and Anorak's other own pages have a lighter and a darker set of colours. Say which
one your theme takes with `--theme-color-scheme` in the same `gitea-theme-meta-info` block: `"dark"`, `"light"`, or
`"auto"` for a file that follows the device. Without that line they take the lighter set, also in a dark theme.

Anorak's own colour and its colours for "waits for you", "fine" and "failed" are fifteen variables. A theme file that
sets none of them keeps Anorak's purple, amber, green and red. To change them, set them in the file's `:root`:

```css
:root {
  --color-anorak-accent: #e0b973; /* buttons, ticks, the top bar's logo */
  --color-anorak-accent-tint-rgb: 224, 185, 115; /* the same colour as three numbers, for see-through washes */
  --color-anorak-accent-text: #e0b973; /* links and icons on the page */
  --color-anorak-accent-light: #ecd3a4; /* a lighter step */
  --color-anorak-accent-contrast: #0f1b2d; /* words on a button in that colour */
}
```

Amber, green and red have the same parts: `--color-anorak-amber`, `--color-anorak-amber-tint-rgb` and
`--color-anorak-amber-text`; `--color-anorak-green`, `--color-anorak-green-tint-rgb`, `--color-anorak-green-text` and
`--color-anorak-green-contrast`; `--color-anorak-red`, `--color-anorak-red-tint-rgb` and `--color-anorak-red-text`.
