# Anorak branding

The selected identity is purple, with custom angular ANORAK lettering and the split A symbol. The wordmark uses the tightened letter spacing approved during design. This kit contains reusable artwork; it does not replace the application's current assets.

Open [portfolio.html](portfolio.html) for the visual guide. Exact colours, RGB values, gradient stops, typography and sizing rules are also in [brand.json](brand.json).

## Choosing an asset

| Asset | Recommended use |
| --- | --- |
| `logos/svg/wordmark-purple-gloss.svg` | Large wordmark on dark backgrounds |
| `logos/svg/wordmark-purple-flat.svg` | Navigation, compact branding and simple reproduction |
| `logos/svg/symbol-purple-gloss.svg` | Large standalone split A |
| `logos/svg/symbol-purple-flat.svg` | Small standalone split A |
| `logos/svg/*-white.svg` | White artwork on dark backgrounds |
| `logos/svg/*-black.svg` | Black artwork on light backgrounds |
| `logos/png/` | Transparent PNG exports for presentations, documents and raster workflows |
| `icons/` | Favicons, Apple touch icon and square app icons |
| `social/` | Reusable 1200 × 630 social card in SVG and PNG |

Use SVG whenever possible. Its paths preserve the shape at any size without installing a font. Use the flat version at small sizes; reserve gloss for larger artwork. The wordmark already starts with the symbol, so avoid placing another split A directly before it.

## Colours

All values use sRGB. The selected brand colour is **Anorak Purple, #925BEB**.

| Role | Hex | RGB |
| --- | --- | --- |
| Primary flat purple | `#925BEB` | 146, 91, 235 |
| Gloss highlight | `#BD96FA` | 189, 150, 250 |
| Gloss upper midtone | `#A677EE` | 166, 119, 238 |
| Gloss shadow | `#7440C8` | 116, 64, 200 |
| Gloss lower reflection | `#9F68EE` | 159, 104, 238 |
| Preferred dark background | `#14151B` | 20, 21, 27 |
| White | `#FFFFFF` | 255, 255, 255 |
| Black | `#000000` | 0, 0, 0 |

The vertical gloss gradient uses the five purple shades at 0%, 28%, 53%, 85% and 100%. Translucent white highlights and a subtle black outline complete the finish. Exact geometry, opacities and stroke widths are preserved in the SVG masters; do not recreate the gloss from this table alone.

The purple palette is for branding, not an accessibility specification for application text or status indicators. Check the final foreground/background pairing for its actual use. Print colours require a printer's colour-managed conversion; no CMYK or Pantone equivalent has been selected.

## Typography

**Logo lettering:** custom geometric uppercase vector artwork. It is not an installed font, has no font filename and is not a complete alphabet. Only the letters in ANORAK were drawn. Do not retype the logo or apply letter-spacing to it; use the supplied SVG or PNG.

**Suggested supporting typography:** a system sans-serif, separate from the logo artwork. This is a proposed supporting scale, not a change to the application's existing typography.

```css
font-family: system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
```

For code and technical metadata:

```css
font-family: ui-monospace, SFMono-Regular, Consolas, monospace;
```

| Supporting style | Font size | Line height | Weight |
| --- | --- | --- | --- |
| Heading | 32 px | 40 px | 700 |
| Subheading | 20 px | 28 px | 600 |
| Body | 16 px | 24 px | 400 |
| Caption | 12 px | 16 px | 400 |

These stacks use fonts already available on the viewing device; their appearance varies by platform. No third-party font files are bundled or required.

## Sizes and clear space

The wordmark SVG canvas is **344 × 64**, ratio **43:8**. The symbol canvas is **64 × 64**, ratio **1:1**. Sizes below refer to the exported canvas, including its intrinsic padding, rather than just the visible letter bounds.

| Asset | Suggested minimum canvas | Typical use |
| --- | --- | --- |
| Flat wordmark | 172 × 32 px | Navigation and compact layouts |
| Gloss wordmark | 344 × 64 px | Large display branding |
| Flat symbol | 16 × 16 px | Favicon; prefer 24–32 px in navigation |
| Gloss symbol | 64 × 64 px | Large standalone identity |

Other useful wordmark display sizes are **215 × 40**, **344 × 64** and **516 × 96 px**. Keep the aspect ratio; these are proposed usage guidelines and should be checked in the final placement.

Leave external clear space of at least **one eighth of the rendered SVG canvas height** on every side, in addition to the SVG's built-in padding. A 344 × 64 wordmark needs at least 8 px external padding; a 32 × 32 symbol needs at least 4 px.

Do not stretch the artwork, change individual letter positions, crop the symbol, apply new outlines or shadows, or put the purple logo on a similar purple background. Use the white variant when the purple variant lacks separation from its background.

## Export inventory

- Each wordmark variant: transparent PNGs at 172 × 32, 344 × 64, 688 × 128, 1376 × 256 and 2064 × 384.
- Each symbol variant: transparent PNGs at 16, 24, 32, 48, 64, 128, 256, 512 and 1024 px square.
- Favicon: SVG, PNG at 16/32/48 px, and an ICO containing those three sizes.
- Apple touch icon: 180 × 180 PNG, dark background with a padded flat purple symbol.
- App icons: 192 × 192 and 512 × 512 PNG, dark background with a padded flat purple symbol. These are ordinary square icons, not declared maskable.
- Social card: 1200 × 630 SVG and PNG, dark background with the glossy purple wordmark.

[manifest.json](manifest.json) lists every PNG's dimensions. PNG logos are transparent; app icons and the social card intentionally include their dark backgrounds. SVG files are the editable vector masters, with no font dependency.

Example placement:

```html
<img src="branding/logos/svg/wordmark-purple-flat.svg" width="172" height="32" alt="Anorak">
```

## Rebuilding exports

The four purple SVGs in `logos/svg/` are the source artwork. The exporter derives the monochrome variants, PNGs, icons, social card, JSON specifications and standalone HTML portfolio from them. Edit the selected master SVGs deliberately before regenerating.

```sh
python3 -m venv /tmp/anorak-branding-venv
/tmp/anorak-branding-venv/bin/python -m pip install -r branding/requirements.txt
/tmp/anorak-branding-venv/bin/python branding/export.py
```

The dependencies and their verified versions are in [requirements.txt](requirements.txt). Run the exporter from any working directory. It rewrites generated assets within this folder and creates `output/anorak-brand-kit.zip` in the repository root. The ZIP contains the complete `branding/` folder, including this guide and the exporter.
