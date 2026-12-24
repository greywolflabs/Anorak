"""Kept sessions mockup: the task page's line. Usage: python3 -B gen.py <anorak checkout>

Writes ../kept-sessions.html from the task page's own CSS (the themes' variables, base.css, agents.css,
AgentTask.vue and AgentTaskContext.vue); shot.sh shoots its parts as ../kept-sessions-*.png."""
import base64
import html as H
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = sys.argv[1].rstrip('/') if len(sys.argv) > 1 else sys.exit(__doc__)
W = REPO + '/web_src/'
SVG = REPO + '/public/assets/img/svg/'
AV = 'data:image/png;base64,' + base64.b64encode(open(HERE + '/../avatar.png', 'rb').read()).decode()


def read(path):
    return open(W + path).read()


def vue_style(path):
    return '\n'.join(re.findall(r'<style[^>]*>(.*?)</style>', read(path), flags=re.S))


def blocks(css):
    """The top-level blocks of a style sheet as (prelude, body), comments dropped."""
    css = re.sub(r'/\*.*?\*/', '', css, flags=re.S)
    out, depth, start, prelude = [], 0, 0, ''
    for i, ch in enumerate(css):
        if ch == '{':
            if depth == 0:
                prelude, start = css[start:i].strip(), i + 1
            depth += 1
        elif ch == '}':
            depth -= 1
            if depth == 0:
                out.append((prelude, css[start:i]))
                start = i + 1
    return out


def pick(css, names, source):
    """The rules whose every class is one of names, @media blocks left out, rem as px at the page's 14px."""
    keep = []
    for prelude, body in blocks(css):
        if prelude.startswith('@'):
            continue
        sels = [s.strip() for s in prelude.split(',') if (cl := re.findall(r'\.([\w-]+)', s)) and all(c in names for c in cl)]
        if sels:
            keep.append(',\n'.join(sels) + ' {' + body.rstrip() + '\n}')
    rules = '\n'.join(keep)
    return f'/* {source} */\n' + re.sub(r'(\d*\.?\d+)rem\b', lambda m: f'{float(m[1]) * 14:g}px', rules)


def theme(name, scope):
    root = next(body for prelude, body in blocks(read(f'css/themes/theme-gitea-{name}.css')) if prelude == ':root')
    return f'/* css/themes/theme-gitea-{name}.css */\n{scope} {{{root}}}'


def page_css():
    base = next(body for prelude, body in blocks(read('css/base.css')) if prelude == ':root')
    task = vue_style('js/components/AgentTask.vue')
    return '\n'.join([
        f'/* css/base.css */\n.t-light, .t-dark {{{base}\n  --fonts-regular: var(--fonts-proportional), "Noto Sans", "Liberation Sans", sans-serif, var(--fonts-emoji);\n}}',
        theme('light', '.t-light'), theme('dark', '.t-dark'),
        pick(task, {'agent-chat', 'agent-msg', 'agent-msg-avatar', 'agent-anorak', 'agent-msg-body', 'agent-msg-who', 'agent-bubble',
                    'agent-msg-human', 'agent-reply', 'agent-composer', 'agent-composer-box', 'agent-composer-input', 'agent-composer-controls',
                    'agent-composer-ends', 'agent-pick', 'agent-msg-agent', 'agent-meter', 'agent-composer-foot',
                    'agent-task-body', 'agent-task-main', 'agent-task-side'}, 'js/components/AgentTask.vue'),
        pick(read('css/repo/agents.css'), {'agent-seg', 'active', 'agent-send', 'agent-composer-icon', 'agent-pill', 'agent-where'}, 'css/repo/agents.css'),
        pick(vue_style('js/components/AgentTaskContext.vue'), {n for n in re.findall(r'\.(agent-ctx[\w-]*)', vue_style('js/components/AgentTaskContext.vue'))} | {'off'},
             'js/components/AgentTaskContext.vue'),
        pick(read('css/modules/label.css'), {'ui', 'label', 'basic', 'mini'}, 'css/modules/label.css'),
    ])


def ic(name, size=16):
    t = open(SVG + name + '.svg').read().strip()
    return re.sub(r'width="\d+" height="\d+"', f'width="{size}" height="{size}"', t, count=1).replace('<svg ', '<svg style="vertical-align:-2px;fill:currentColor" ', 1)


def e(s):
    return H.escape(s, quote=True)


# the words of the line, as the page would say them
CONTINUED = 'Continued its session'
NEW = 'New session'
SHORTENED = 'Shortened its session'
REASONS = [  # code, words after "New session ·", when; in the contract's order (docs/anorak/agents.md, Kept sessions)
    ('first', '', 'the first message of planning or of building: nothing to continue'),
    ('takeover', 'after a takeover', 'someone else took the task over since'),
    ('unfinished', "the last message didn't finish", 'it failed, was stopped or lost its agent host, or this is a retry'),
    ('between', 'other work ran in between', 'planning ran between two building messages, or the other way round'),
    ('too_much', 'too much happened since', "what happened since can't all be told in lines, or is over 64 KiB"),
    ('engine', 'switched to Codex', 'the task runs on another engine now'),
    ('model_server', 'switched model server', 'the task runs on another model server, or moved to or from one'),
    ('other_task', 'another task used the folder', "a project folder's session was another task's"),
    ('instructions', "the agent's instructions changed", 'the agent the task runs as was edited'),
    ('rules', 'its tools or settings changed', 'a setting behind one of its tools changed'),
    ('references', 'something it was told is gone', 'the memory, the linked issues, the other tasks or the epic it was given are empty now'),
    ('pause', 'after a long pause', 'its prompt cache ran out with a big context: starting new costs less'),
    ('compacted', 'its last session was shortened', 'the agent shortened the session by itself: its summary may lack what it was told'),
    ('state', "its saved session couldn't be used", "the agent host couldn't use what it kept"),
    ('gone', 'the old session was gone', 'the engine no longer had it (Claude Code deletes one after 30 days)'),
    ('continue_failed', 'continuing failed', "continuing didn't start, before the message was sent"),
    ('folder', 'the folder was made again', "the task's folder was made again, and nothing above"),
    ('none', 'nothing was kept from the last message', 'no session was kept and the cause isn\'t known'),
]

STATES = {
    'continued': {'line': CONTINUED, 'title': 'This message continued the session of the message before', 'used': '41% · 412k / 1M',
                  'history': [(CONTINUED, '')], 'kept': True},
    'new': {'line': f"{NEW} · the agent's instructions changed",
            'title': "This message started a new session, with the conversation so far: the agent's instructions changed, after a long pause",
            'used': '5% · 46k / 1M', 'history': [(NEW, "the agent's instructions changed, after a long pause"), ('Earlier turns 1–4, as a summary', '')], 'kept': False},
    'shortened': {'line': f'{CONTINUED} · {SHORTENED}', 'title': 'The agent shortened its session at 967k tokens: it goes on from a summary',
                  'used': '4% · 38k / 1M', 'history': [(CONTINUED, ''), (SHORTENED, 'at 967k tokens')], 'kept': True},
    'off': {'line': '', 'title': '', 'used': '12% · 118k / 1M', 'history': [('Earlier turns 1–4, as a summary', '')], 'kept': False},
}


def header(wide):
    pill = '<span class="agent-pill" title="What ran the latest turn">Claude Code · Sonnet 5.5 · high effort · subscription</span>'
    branch = '<span style="font-family:var(--fonts-monospace)">task/42-dark-mode ← main</span>' if wide else ''
    return (f'<div class="mk-head"><div class="mk-title">Add a dark mode toggle <span class="mk-faint">#42</span></div>'
            f'<div class="mk-meta"><span class="agent-where">alex/webapp</span>{branch}<span>alex driving</span>{pill}</div></div>')


def chat():
    user = ('<div class="agent-msg agent-msg-human"><span class="agent-msg-avatar mk-av"></span>'
            '<div class="agent-msg-body"><div class="agent-msg-who"><strong>alex</strong><span class="ui mini basic label">Work</span>'
            '<span class="mk-faint">2 minutes ago</span></div><div class="agent-bubble">Also remember the choice in local storage.</div></div></div>')
    agent = (f'<div class="agent-msg"><span class="agent-msg-avatar agent-anorak">{ic("octicon-sparkle-fill")}</span><div class="agent-msg-body">'
             '<div class="agent-msg-who"><strong>Anorak</strong><span class="agent-msg-agent">Coding</span></div>'
             '<div class="agent-reply">Done: the toggle now saves <code>theme</code> in local storage and reads it before the first paint, '
             'so the page never flashes light. The tests in <code>theme.test.ts</code> cover both.</div></div></div>')
    return f'<div class="agent-chat">{user}{agent}</div>'


def composer(state, wide):
    s = STATES[state]
    send = '' if not wide else ' · Enter to send, Shift+Enter for a new line'
    line = f'<span class="agent-meter" title="How much of the context window the latest turn\'s session used">{s["used"]}</span>'
    if s['line']:
        line += f' · <span class="mk-session" title="{e(s["title"])}">{e(s["line"])}</span>'
    line = f' · <span class="mk-together">{line}</span>'
    return (f'<div class="agent-composer"><div class="agent-composer-box"><textarea class="agent-composer-input{" mk-tall" if wide else ""}" rows="1" '
            'placeholder="Reply to Anorak…"></textarea><div class="agent-composer-controls">'
            f'<button class="agent-composer-icon" type="button">{ic("octicon-paperclip")}</button>'
            '<div class="agent-seg"><button type="button" class="active">Work</button><button type="button">Plan</button></div>'
            '<span class="agent-pick mk-chip">Coding</span>'
            f'<span class="agent-pick mk-chip">{ic("octicon-eye", 14)} No reviews</span>'
            f'<span class="agent-composer-ends"><button class="agent-send" type="button">{ic("octicon-arrow-up")}</button></span></div></div>'
            f'<p class="agent-composer-foot mk-light">{ic("octicon-lock", 12)} Saved with this repo · visible to anyone who can read its code{send}{line}</p></div>')


def card(state, opened):
    s = STATES[state]
    rows = ''.join(f'<li class="agent-ctx-row"><span class="agent-ctx-dot"></span><span class="agent-ctx-label">{e(a)}</span>'
                   f'{f"<span class=agent-ctx-faint>{e(b)}</span>" if b else ""}</li>' for a, b in s['history'])
    kept = '<span class="tw-flex-1" style="flex:1"></span><span class="agent-ctx-faint">in the session</span>' if s['kept'] else ''
    groups = (f'<div class="agent-ctx-group"><div class="agent-ctx-group-name">This task</div><ul>{rows}</ul></div>'
              '<div class="agent-ctx-group"><div class="agent-ctx-group-name">Instructions</div><ul>'
              '<li class="agent-ctx-row"><span class="agent-ctx-dot"></span><span class="agent-ctx-label" style="font-family:var(--fonts-monospace)">AGENTS.md</span>'
              '<span class="ui mini basic label">repo</span><span style="flex:1"></span><span class="agent-ctx-faint">loaded</span></li></ul></div>'
              '<div class="agent-ctx-group"><div class="agent-ctx-group-name">Other tasks</div><ul>'
              f'<li class="agent-ctx-row"><span class="agent-ctx-dot"></span><span class="agent-ctx-label">Task list at the start: 6 tasks</span>{kept}</li></ul></div>'
              '<div class="agent-ctx-group"><div class="agent-ctx-group-name">Linked issues</div><ul>'
              f'<li class="agent-ctx-row"><span class="agent-ctx-dot"></span><a class="agent-ctx-label" href="#">#17 Dark mode</a>{kept}</li></ul></div>')
    body = (f'<div class="agent-ctx-body"><select class="agent-ctx-turn"><option>Turn 7</option></select>'
            f'<div class="agent-ctx-meta">Loaded during turn 7</div>{groups}</div>') if opened else ''
    return (f'<aside class="agent-ctx"><details class="agent-ctx-card"{" open" if opened else ""}><summary class="agent-ctx-top">'
            f'<span class="agent-ctx-head">{ic("octicon-book", 14)} Context used</span><span class="agent-ctx-faint">Turn 7 · 1 loaded</span>'
            f'<span style="flex:1"></span>{ic("octicon-chevron-down", 14)}</summary>{body}</details></aside>')


def frame(state, theme_name, wide):
    main = f'<div class="mk-main">{chat()}{composer(state, wide)}</div>'
    if wide:
        inner = f'{header(True)}<div class="mk-body">{main}<div class="mk-gutter"></div><div class="mk-side">{card(state, True)}</div></div>'
    else:
        inner = f'{header(False)}<div class="mk-side-narrow">{card(state, False)}</div>{main}'
    return f'<div class="t-{theme_name} mk-frame {"mk-wide" if wide else "mk-narrow"}">{inner}</div>'


MK_CSS = '''
.mk-av { display: inline-block; border-radius: 50%; background: url(AVATAR) center / cover; }
/* the mockup's own frame; everything inside a frame uses the page's rules above */
body { margin: 0; background: #e9e9ef; font: 14px/20px -apple-system, "Segoe UI", system-ui, Roboto, "Helvetica Neue", Arial, "Noto Sans", sans-serif; color: #222; }
.mk { max-width: 1340px; margin: 0 auto; padding: 24px; display: flex; flex-direction: column; gap: 28px; }
.mk h1 { font-size: 20px; margin: 0; }
.mk h2 { font-size: 15px; margin: 0 0 8px; }
.mk p.lead, .mk .note { max-width: 860px; margin: 6px 0 0; color: #555; }
.mk-row { display: flex; gap: 20px; flex-wrap: wrap; align-items: flex-start; width: fit-content; padding: 4px; }
.mk-frame { box-sizing: border-box; border-radius: 10px; padding: 16px; color: var(--color-text); background: var(--color-body); font-family: var(--fonts-regular);
  font-size: 14px; line-height: 20px; box-shadow: 0 1px 3px rgba(0,0,0,.25); }
:where(.mk-frame) *, :where(.mk-frame) ::before, :where(.mk-frame) ::after { box-sizing: border-box; border-width: 0; border-style: solid; border-color: currentcolor; }
:where(.mk-frame) code { font-family: var(--fonts-monospace); font-size: 12.5px; padding: 1px 4px; border-radius: 4px; background: var(--color-markup-code-inline); }
:where(.mk-frame) a { color: var(--color-primary); text-decoration: none; }
.mk-wide { width: 1080px; }
.mk-narrow { width: 390px; }
.mk-head { margin-bottom: 14px; }
.mk-title { font-size: 20px; line-height: 28px; font-weight: var(--font-weight-semibold); }
.mk-meta { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 8px; margin-top: 6px; font-size: 13px; color: var(--color-text-light); }
.mk-faint, .mk-light { color: var(--color-text-light); }
.mk-body { display: grid; grid-template-columns: minmax(0, 1fr) 16px 300px; align-items: start; }
.mk-side-narrow { margin-bottom: 12px; }
.mk-composer-gap { height: 0; }
.mk-tall { min-height: 4.5em; }
.mk-chip { display: inline-flex; align-items: center; gap: 4px; }
.mk-frame textarea::placeholder { color: var(--color-placeholder-text); }
:where(.mk-frame) button { font: inherit; }
.mk-frame .agent-composer { background: none; position: static; }
.mk-frame .agent-ctx-turn { border: 1px solid var(--color-input-border); border-radius: var(--border-radius); background: var(--color-input-background); color: var(--color-text); }
.mk-frame summary { list-style: none; }
.mk-frame summary::-webkit-details-marker { display: none; }
.mk-together { white-space: nowrap; } /* the figure and the line wrap as one */
/* the page's @media (pointer: coarse) rules, which a phone gets */
.mk-narrow .agent-seg button { min-height: 32px; }
.mk-narrow .agent-composer-icon { width: 32px; height: 32px; }
.mk-narrow .agent-pick { height: 32px; }
.mk-narrow .agent-ctx-top { min-height: 32px; margin-block: -6px; }
.mk-cap { font: 600 11px/1.3 system-ui, sans-serif; letter-spacing: .04em; text-transform: uppercase; color: #666; margin: 0 0 6px 2px; }
.mk-table { border-collapse: collapse; background: #fff; font-size: 13px; }
.mk-table td, .mk-table th { border: 1px solid #d6d6de; padding: 5px 8px; text-align: left; vertical-align: top; }
.mk-table code { font-size: 12px; }
'''

SCENES = [
    ('continued', 'A message that continued its session',
     'The line sits with the turn\'s other facts: after the context figure under the message box (the latest message), and first in the '
     'Context used card\'s "This task" group (any message, with the card\'s turn picker). A block the continued message didn\'t send again '
     'says "in the session": the agent has it from an earlier message.'),
    ('new', 'A message that started a new session, and why',
     'The reason in plain words after "New session". With more than one, the line under the message box shows the first, and the Context '
     'used card, which a tap or the keyboard opens, lists them all; the tooltip only repeats them. Every reason\'s words are in the table below.'),
    ('shortened', 'A message in which the agent shortened its session by itself',
     'Claude Code compacts a session near its window. The context figure drops to the new size, and the line says the agent shortened its '
     'session; the card says at how many tokens. A host shows it whatever its switch, as it happens in any long message. The next message '
     'starts a new session ("its last session was shortened").'),
    ('off', 'An agent host with the switch off, or an older one',
     'Nothing is added: the line under the message box and the Context used card are as they are today.'),
]


def page():
    parts = [f'<div class="mk"><div><h1>Kept sessions: the task page\'s line</h1><p class="lead">Step 5 of '
             '<a href="issue 1517">kept sessions</a> '
             '(<a href="issue 1522">#1522</a>); step 6 '
             '(<a href="issue 1523">#1523</a>) builds it. The record behind it is '
             '<a href="../../agents.md#the-record-of-a-turns-session">docs/anorak/agents.md, The record of a turn\'s session</a>. Drawn from the task page\'s own '
             'styles (generated by kept-sessions/gen.py), dark and light, wide and on a phone. Never a new row in the chat.</p></div>']
    for key, title, note in SCENES:
        parts.append(f'<section><h2>{e(title)}</h2><p class="note">{e(note)}</p>')
        parts.append(f'<div class="mk-cap">Wide, dark</div><div class="mk-row mk-shot" data-name="{key}-dark">{frame(key, "dark", True)}</div>')
        parts.append(f'<div class="mk-cap" style="margin-top:12px">Wide, light</div><div class="mk-row mk-shot" data-name="{key}-light">{frame(key, "light", True)}</div>')
        parts.append(f'<div class="mk-cap" style="margin-top:12px">Phone, dark and light</div><div class="mk-row mk-shot" data-name="{key}-phone">{frame(key, "dark", False)}{frame(key, "light", False)}</div></section>')
        if key == 'new':
            rows = ''.join(f'<tr><td><code>{c}</code></td><td>{e(NEW + (" · " + w if w else ""))}</td><td>{e(when)}</td></tr>' for c, w, when in REASONS)
            parts.append(f'<section><h2>The reasons in words</h2><table class="mk-table mk-shot" data-name="reasons"><tr><th>Code</th><th>The line says</th><th>When</th></tr>{rows}</table></section>')
    parts.append('</div>')
    return ''.join(parts)


def doc(body, title):
    return (f'<!doctype html><html lang="en"><head><meta charset="utf-8"><title>{e(title)}</title><style>\n{page_css()}\n{MK_CSS.replace("AVATAR", AV)}</style></head>'
            f'<body>{body}</body></html>\n')


def main():
    open(HERE + '/../kept-sessions.html', 'w').write(doc(page(), 'Anorak kept sessions mockup'))


main()
