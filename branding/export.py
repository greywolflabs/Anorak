from pathlib import Path
import io
import json
import xml.etree.ElementTree as ET
import zipfile

from PIL import Image
import resvg_py

ROOT = Path(__file__).resolve().parent
SVG = ROOT / 'logos' / 'svg'
PNG = ROOT / 'logos' / 'png'
ICONS = ROOT / 'icons'
SOCIAL = ROOT / 'social'
for folder in (PNG, ICONS, SOCIAL):
    folder.mkdir(exist_ok=True, parents=True)

palette = [
    ('purple', '#925BEB', 'Primary flat brand colour'),
    ('purple-highlight', '#BD96FA', 'Gloss highlight'),
    ('purple-upper', '#A677EE', 'Gloss upper midtone'),
    ('purple-shadow', '#7440C8', 'Gloss shadow'),
    ('purple-reflection', '#9F68EE', 'Gloss lower reflection'),
    ('background', '#14151B', 'Preferred dark logo background'),
    ('white', '#FFFFFF', 'Reversed artwork / neutral'),
    ('black', '#000000', 'Single-colour artwork'),
]
brand = {
    'name': 'Anorak',
    'version': 1,
    'colour_space': 'sRGB',
    'colours': {name: {'hex': value, 'rgb': [int(value[i:i+2], 16) for i in (1, 3, 5)], 'role': role}
                for name, value, role in palette},
    'gloss': {
        'gradient': [{'offset': p, 'hex': c} for p, c in zip([0, .28, .53, .85, 1],
                    ['#BD96FA', '#A677EE', '#925BEB', '#7440C8', '#9F68EE'])],
        'highlight': {'colour': '#FFFFFF', 'opacity_stops': [[0, .16], [.55, .035], [1, 0]]},
        'edge': {'colour': '#FFFFFF', 'opacity_stops': [[0, .4], [.55, 0], [1, .12]]},
        'outline': {'colour': '#000000', 'opacity': .16},
        'note': 'Master SVGs define exact geometry, stop coordinates, clipping and stroke widths.',
    },
    'typography': {
        'wordmark': {'type': 'Custom geometric uppercase vector lettering',
                     'font_file': None, 'letters': 'ANORAK',
                     'note': 'Outlined artwork, not a typeset font or complete alphabet. Preserve its kerning.'},
        'supporting': {'status': 'Suggested supporting typography, not part of the logo artwork',
                       'sans_stack': 'system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif',
                       'mono_stack': 'ui-monospace, SFMono-Regular, Consolas, monospace',
                       'scale_px': {'heading': [32, 40, 700], 'subheading': [20, 28, 600],
                                    'body': [16, 24, 400], 'caption': [12, 16, 400]},
                       'scale_order': ['font size', 'line height', 'weight']},
    },
    'sizing': {
        'wordmark_viewbox': [0, 0, 344, 64],
        'symbol_viewbox': [0, 0, 64, 64],
        'recommended_min_canvas_px': {'wordmark_flat': [172, 32], 'wordmark_gloss': [344, 64],
                                      'symbol_flat': [16, 16], 'symbol_gloss': [64, 64]},
        'clear_space': 'External padding >= 1/8 of rendered SVG canvas height, on all sides.',
        'note': 'These are proposed usage guidelines; assess legibility in the final placement.',
    },
}
(ROOT / 'brand.json').write_text(json.dumps(brand, indent=2) + '\n')

for kind in ('wordmark', 'symbol'):
    source = (SVG / f'{kind}-purple-flat.svg').read_text()
    for name, colour in [('black', '#000000'), ('white', '#FFFFFF')]:
        (SVG / f'{kind}-{name}.svg').write_text(source.replace('#925BEB', colour))

manifest = []

def render(svg, destination, width, height):
    ET.fromstring(svg)
    png = bytes(resvg_py.svg_to_bytes(svg_string=svg, width=width, height=height))
    image = Image.open(io.BytesIO(png))
    if image.size != (width, height):
        raise ValueError(f'Invalid dimensions: {destination}')
    destination.write_bytes(png)
    manifest.append({'path': str(destination.relative_to(ROOT)), 'width': width, 'height': height,
                     'mode': image.mode})
    return image.convert('RGBA')

for path in sorted(SVG.glob('*.svg')):
    svg = path.read_text()
    tree = ET.fromstring(svg)
    if tree.findall('.//{http://www.w3.org/2000/svg}text'):
        raise ValueError(f'Unexpected font dependency in {path}')
    if path.name.startswith('wordmark'):
        for width, height in [(172, 32), (344, 64), (688, 128), (1376, 256), (2064, 384)]:
            render(svg, PNG / f'{path.stem}-{width}x{height}.png', width, height)
    else:
        for size in (16, 24, 32, 48, 64, 128, 256, 512, 1024):
            render(svg, PNG / f'{path.stem}-{size}.png', size, size)

flat_symbol = (SVG / 'symbol-purple-flat.svg').read_text()
for size in (16, 32, 48):
    render(flat_symbol, ICONS / f'favicon-{size}.png', size, size)
Image.open(PNG / 'symbol-purple-flat-256.png').save(ICONS / 'favicon.ico', sizes=[(16, 16), (32, 32), (48, 48)])
(ICONS / 'favicon.svg').write_text(flat_symbol)

symbol_path = ET.fromstring(flat_symbol).find('.//{http://www.w3.org/2000/svg}path').attrib['d']
for size, name in [(180, 'apple-touch-icon'), (192, 'app-icon-192'), (512, 'app-icon-512')]:
    icon = f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><path fill="#14151B" d="M0 0H64V64H0Z"/><path transform="translate(8 8) scale(.75)" fill="#925BEB" d="{symbol_path}"/></svg>'
    render(icon, ICONS / f'{name}.png', size, size)

wordmark = (SVG / 'wordmark-purple-gloss.svg').read_text()
inside = wordmark[wordmark.index('>')+1:wordmark.rindex('</svg>')]
social = f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 630" fill="none"><path fill="#14151B" d="M0 0H1200V630H0Z"/><g transform="translate(170 235) scale(2.5)">{inside}</g></svg>'
(SOCIAL / 'social-card.svg').write_text(social)
render(social, SOCIAL / 'social-card-1200x630.png', 1200, 630)
(ROOT / 'manifest.json').write_text(json.dumps(manifest, indent=2) + '\n')

counter = 0

def inline(name, width=None):
    global counter
    counter += 1
    svg = (SVG / f'{name}.svg').read_text()
    svg = svg.replace('id="', f'id="p{counter}-').replace('url(#', f'url(#p{counter}-')
    if width:
        svg = svg.replace('<svg ', f'<svg style="width:{width}px;max-width:100%" ')
    return svg

variants = ''
for name, label, background in [('purple-gloss', 'Purple · gloss', '#14151B'),
                                 ('purple-flat', 'Purple · flat', '#14151B'),
                                 ('white', 'White · reversed', '#14151B'),
                                 ('black', 'Black · single colour', '#F4F3F7')]:
    variants += f'<article><div class="sample" style="background:{background}">{inline("wordmark-"+name)}<div class="symbol">{inline("symbol-"+name)}</div></div><div class="asset-label">{label}<a href="logos/svg/wordmark-{name}.svg">Wordmark SVG</a><a href="logos/svg/symbol-{name}.svg">Symbol SVG</a></div></article>'
swatches = ''.join(f'<div class="swatch"><div style="background:{value}"></div><b>{name}</b><code>{value}</code></div>' for name, value, _ in palette)
scale = ''.join(f'<div class="scale-row"><code>{width} × {height} px</code>{inline("wordmark-purple-flat",width)}</div>' for width,height in [(172,32),(215,40),(344,64)])
html = '''<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Anorak brand portfolio</title><style>
*{box-sizing:border-box}body{margin:0;font-family:var(--font-sans,system-ui,sans-serif);color:var(--foreground,#17151E)}a{color:var(--primary,#7440C8);font-size:12px}svg{display:block;width:100%;height:auto}h1{font-size:32px;letter-spacing:-1px;margin:0 0 8px}h2{font-size:20px;margin:28px 0 12px}p{font-size:14px;line-height:1.6;margin:8px 0;color:var(--muted-foreground,#666170)}.hero,.sample,.sizing,.type,.clear{border-radius:var(--radius,12px);padding:24px}.hero{background:#14151B;color:#FFFFFF}.hero svg{max-width:516px;margin:16px auto}.hero p{color:#BD96FA}.grid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:16px}.sample{display:flex;flex-direction:column;align-items:center;justify-content:center;gap:20px;min-height:160px}.symbol{width:40px}.asset-label{font-size:13px;padding-top:10px;display:flex;gap:10px;align-items:center;flex-wrap:wrap}.swatches{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:14px}.swatch>div{height:48px;border:1px solid var(--border,#DDD);border-radius:8px}.swatch b,.swatch code{display:block;font-size:11px;margin-top:6px;overflow-wrap:anywhere}.type,.clear{background:var(--secondary,#F3F0F9)}.type .heading{font-size:32px;line-height:40px;font-weight:700}.type .sub{font-size:20px;line-height:28px;font-weight:600}.type .body{font-size:16px;line-height:24px}.type .caption{font-size:12px;line-height:16px}.sizing{background:#14151B;color:#FFFFFF}.scale-row{display:flex;align-items:center;gap:20px;flex-wrap:wrap;margin:12px 0}.scale-row code{font-size:11px;color:#BD96FA;width:90px}.clear .diagram{padding:16px;background:#14151B;display:inline-block;border:1px dashed #A677EE;max-width:100%}.clear .diagram svg{width:344px;max-width:100%}.links{display:flex;gap:16px;flex-wrap:wrap;margin-top:20px}table{border-collapse:collapse;font-size:12px;width:100%}td,th{text-align:left;padding:10px 8px;border-bottom:1px solid var(--border,#DDD)}.social{width:100%;border-radius:var(--radius,12px)}@media(max-width:500px){.grid{grid-template-columns:1fr}.swatches{grid-template-columns:repeat(2,minmax(0,1fr))}.hero,.sample,.sizing,.type,.clear{padding:16px}}@media print{article,.type,.sizing,.clear{break-inside:avoid}*{print-color-adjust:exact;-webkit-print-color-adjust:exact}}
</style></head><body>
<h1>Anorak brand kit</h1><p>Purple identity · tightened custom lettering · reusable vector masters and raster exports.</p>
<div class="hero">'''+inline('wordmark-purple-gloss')+'''<p>Primary display wordmark on the preferred dark background.</p></div>
<h2>Logo portfolio</h2><p>Gloss for large display use. Flat artwork for navigation, small sizes and simple reproduction.</p><div class="grid">'''+variants+'''</div>
<h2>Colour palette · sRGB</h2><div class="swatches">'''+swatches+'''</div><p>Gloss stops: 0%, 28%, 53%, 85%, 100%. The primary flat purple is #925BEB. Highlight overlays also use white; exact opacities are in brand.json and the SVG masters.</p>
<h2>Typography</h2><p>The ANORAK wordmark is custom geometric uppercase vector lettering. There is no font file or complete alphabet. Use the supplied artwork to preserve the selected shapes and spacing.</p><div class="type"><div class="heading">Build something remarkable.</div><div class="sub">Suggested supporting typography</div><div class="body">System sans-serif · body 16 / 24 · regular 400</div><div class="caption">Headings 32 / 40 at 700 · subheads 20 / 28 at 600 · captions 12 / 16 at 400</div></div><p>Supporting type uses locally available system fonts and may vary by device. No external font download is required.</p>
<h2>Sizes and small-use examples</h2><div class="sizing">'''+scale+'''</div><table><thead><tr><th>Artwork</th><th>Suggested minimum canvas</th><th>Use</th></tr></thead><tbody><tr><td>Flat wordmark</td><td>172 × 32 px</td><td>Navigation and compact layouts</td></tr><tr><td>Gloss wordmark</td><td>344 × 64 px</td><td>Headers, presentations, large branding</td></tr><tr><td>Flat symbol</td><td>16 × 16 px</td><td>Favicon; prefer 24–32 px in navigation</td></tr><tr><td>Gloss symbol</td><td>64 × 64 px</td><td>Large identity marks</td></tr></tbody></table>
<h2>Clear space and placement</h2><div class="clear"><div class="diagram">'''+inline('wordmark-purple-flat')+'''</div><p>Leave external padding of at least one eighth of the rendered SVG canvas height around every side. At 344 × 64 px, that means 8 px of external padding. Preserve the aspect ratio and use the supplied spacing.</p></div><p>Use white on dark or black on light when a single colour is needed. Avoid putting a second symbol immediately before the wordmark: its first A already is the symbol. Do not stretch, retype, recolour individual letters or add new shadows.</p>
<h2>Reusable social card</h2><svg class="social" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 630">'''+social[social.index('>')+1:social.rindex('</svg>')].replace('id="','id="social-').replace('url(#','url(#social-')+'''</svg><p>1200 × 630 PNG and SVG supplied in social/. App icons and favicons are in icons/.</p>
<div class="links"><a href="README.md">Usage guide</a><a href="brand.json">Colour and type tokens</a><a href="manifest.json">PNG sizes</a></div>
</body></html>'''
(ROOT / 'portfolio.html').write_text(html)

archive = ROOT.parent / 'output' / 'anorak-brand-kit.zip'
archive.parent.mkdir(exist_ok=True)
with zipfile.ZipFile(archive, 'w', zipfile.ZIP_DEFLATED) as z:
    for path in sorted(ROOT.rglob('*')):
        if path.is_file() and '__pycache__' not in path.parts:
            z.write(path, 'branding/' + str(path.relative_to(ROOT)))
print(f'Validated 8 SVG masters; rendered {len(manifest)} PNG exports. Portfolio and archive created.')
