"""The real CSS of an Anorak checkout: index.css's imports in order, then the dark theme and the merge form's Vue styles, rem as px."""
import re

# pages this mockup never draws; leaving them out keeps the file small and changes nothing it shows
SKIP = {
    'modules/codeeditor.css', 'modules/new-project.css', 'font_i18n.css', 'install.css', 'home.css',
    'features/dropzone.css', 'features/gitgraph.css', 'features/heatmap.css', 'features/imagediff.css', 'features/projects.css',
    'features/acp-agents.css', 'features/cropper.css', 'features/console.css', 'features/captcha.css', 'markup/jupyter.css',
    'repo/release-tag.css', 'repo/wiki.css', 'repo/home.css', 'repo/home-file-list.css', 'repo/agents.css', 'repo/agents-repos.css',
    'repo/agent-hours.css', 'repo/docs.css', 'repo/pipelines-builder.css', 'repo/packages.css', 'repo/clone.css',
    'user/agent-permissions.css', 'org.css', 'dashboard.css', 'admin.css', 'admin-fleet.css', 'explore.css', 'actions.css',
}
SP = 3.5  # tailwind's spacing unit, .25rem at the 14px root

def vue_styles(path):
    return '\n'.join(re.findall(r'<style[^>]*>(.*?)</style>', open(path).read(), flags=re.S))

def css(repo):
    w = repo.rstrip('/') + '/web_src/'
    out = []
    for name in re.findall(r'@import "\./([^"]+)";', open(w + 'css/index.css').read()):
        if name not in SKIP:
            out.append(f'/* {name} */\n' + open(w + 'css/' + name).read())
    out.append('/* themes/theme-gitea-dark.css */\n' + open(w + 'css/themes/theme-gitea-dark.css').read())
    out.append('/* PullRequestMergeForm.vue */\n' + vue_styles(w + 'js/components/PullRequestMergeForm.vue'))
    c = '\n'.join(out)
    c = re.sub(r'/\*.*?\*/', '', c, flags=re.S)
    c = re.sub(r'@(import|tailwind)[^;]*;', '', c)
    c = re.sub(r'[^;{}]*url\((?!["\']?data:)[^)]*\)[^;{}]*;?', '', c)  # asset files the page can't load
    c = re.sub(r'(\d*\.?\d+)rem\b', lambda m: f'{float(m[1]) * 14:g}px', c)
    return re.sub(r'\n\s*\n+', '\n', c)

def _len(v):
    if v.startswith('[') and v.endswith(']'):
        return v[1:-1]
    if v == 'auto':
        return 'auto'
    if v == 'px':
        return '1px'
    return f'{float(v) * SP:g}px'

SIDES = {'': ('',), 'x': ('-left', '-right'), 'y': ('-top', '-bottom'), 't': ('-top',), 'r': ('-right',), 'b': ('-bottom',), 'l': ('-left',)}
FIXED = {
    'flex': 'display:flex', 'inline-flex': 'display:inline-flex', 'block': 'display:block', 'inline-block': 'display:inline-block',
    'grid': 'display:grid', 'flex-1': 'flex:1 1 0%', 'flex-wrap': 'flex-wrap:wrap', 'flex-col': 'flex-direction:column',
    'items-center': 'align-items:center', 'items-start': 'align-items:flex-start', 'items-baseline': 'align-items:baseline',
    'justify-end': 'justify-content:flex-end', 'justify-between': 'justify-content:space-between',
    'shrink-0': 'flex-shrink:0', 'flex-shrink-0': 'flex-shrink:0', 'font-mono': 'font-family:var(--fonts-monospace)',
    'font-normal': 'font-weight:var(--font-weight-normal)', 'font-medium': 'font-weight:var(--font-weight-medium)',
    'font-semibold': 'font-weight:var(--font-weight-semibold)', 'font-bold': 'font-weight:var(--font-weight-bold)',
    'break-anywhere': 'overflow-wrap:anywhere', 'whitespace-nowrap': 'white-space:nowrap', 'whitespace-pre-wrap': 'white-space:pre-wrap',
    'w-full': 'width:100%', 'invisible': 'visibility:hidden', 'relative': 'position:relative', 'align-middle': 'vertical-align:middle',
    'text-base': 'font-size:14px', 'text-sm': 'font-size:12px', 'line-through': 'text-decoration-line:line-through',
    'rounded': 'border-radius:var(--border-radius)', 'm-0': 'margin:0',
}

def tw_rule(cls, colors):
    n = cls[3:]
    if n == 'hidden':
        return None  # helpers.css has it
    if n in FIXED:
        d = FIXED[n]
    elif m := re.fullmatch(r'(text|bg)-(.+)', n) and n[n.index('-') + 1:] in colors:
        k, col = n.split('-', 1)
        d = f'{"color" if k == "text" else "background-color"}:var(--color-{col})'
    elif m := re.fullmatch(r'text-(\d+|\[\d+px\])', n):
        d = f'font-size:{m[1].strip("[]")}{"" if m[1].startswith("[") else "px"}'
    elif m := re.fullmatch(r'([mp])([xytrbl]?)-(.+)', n):
        prop = 'margin' if m[1] == 'm' else 'padding'
        d = ';'.join(f'{prop}{s}:{_len(m[3])}' for s in SIDES[m[2]])
    elif m := re.fullmatch(r'gap-(.+)', n):
        d = f'gap:{_len(m[1])}'
    elif m := re.fullmatch(r'(min-h|max-w|w|h)-(\[.+\])', n):
        d = f'{ {"min-h": "min-height", "max-w": "max-width", "w": "width", "h": "height"}[m[1]] }:{_len(m[2])}'
    else:
        raise SystemExit(f'no tailwind rule for {cls}')
    sel = re.sub(r'([\[\].#%])', r'\\\1', cls)
    return '.' + sel + '{' + ';'.join(p + ' !important' for p in d.split(';')) + '}'

def tailwind(html, repo):
    th = open(repo.rstrip('/') + '/web_src/css/themes/theme-gitea-dark.css').read()
    colors = set(re.findall(r'--color-([\w-]+):', th))
    used = sorted({c for cl in re.findall(r'class="([^"]*)"', html) for c in cl.split() if c.startswith('tw-')})
    return '\n'.join(r for r in (tw_rule(c, colors) for c in used) if r)
