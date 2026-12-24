"""Pull request reviewer mockup. Usage: python3 -B gen.py <anorak checkout or tree of origin/develop>

Writes index.html next to this file; shot.sh turns it into mockup.png."""
import base64
import html as H
import os
import re
import sys

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
from css import css, tailwind  # noqa: E402

REPO = sys.argv[1].rstrip('/') if len(sys.argv) > 1 else sys.exit(__doc__)
SVG = REPO + '/public/assets/img/svg/'
AV = 'data:image/png;base64,' + base64.b64encode(open(HERE + '/av.png', 'rb').read()).decode()
LOGO = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64" width="30" height="30" aria-hidden="true"><path fill="#925beb" d="M4 56 26 8h14L18 56zm39-39 18 39H47l-5-11H24l5.5-12h7L35 30z"/></svg>'


def ic(name, size=16, cls=''):
    t = open(SVG + name + '.svg').read().strip()
    t = re.sub(r'width="\d+" height="\d+"', f'width="{size}" height="{size}"', t, count=1)
    return t.replace('class="svg ', f'class="svg {cls} ' if cls else 'class="svg ', 1)


def av(size, cls='ui avatar tw-align-middle', name='sam'):
    return f'<img loading="lazy" alt class="{cls}" src="{AV}" title="{name}" width="{size}" height="{size}">'


def who(name):
    return f'<a class="tw-font-semibold" href="#">{name}</a>'


# Anorak's "Made by agent" label (templates/repo/issue/agent_made_badge.tmpl), with the engine's name after it
MARK = f'<span class="ui basic tiny label agent-made-issue" title="Anorak\'s reviewer wrote this on sam\'s AI login">{ic("octicon-dependabot", 12)} Made by agent · Claude</span>'
REACT = f'<div class="item action ui dropdown jump pointing top right select-reaction"><a class="muted">{ic("octicon-smiley")}</a></div>'
CTX = f'<div class="item action ui dropdown jump pointing top right context-dropdown"><a class="context-menu muted">{ic("octicon-kebab-horizontal")}</a></div>'


def role(r):
    return f'<div class="ui basic label role-label">{r}</div>' if r else ''


# ---------- code ----------
KW = 'const|let|for|if|return|await|async|export|function|throw|new|continue|of|import|from'


HL = {1: 'c1', 2: 's1', 3: 'k', 4: 'kc', 5: 'mi', 6: 'nf', 7: 'no', 8: 'o', 9: 'nx'}


def hl(s):
    out = ''
    for m in re.finditer(rf"(//.*$)|('[^']*')|\b({KW})\b|\b(null|true|false)\b|\b(\d+)\b|(\w+)(?=\()|([A-Z][A-Z_]+)\b|(===|=>|\*=|<|>|\|\||&&|\?\.|=|!)|(\w+)|(\s+)|(.)", s):
        g, t = m.lastindex, H.escape(m[0], quote=False)
        out += f'<span class="{HL[g]}">{t}</span>' if g in HL else t
    return out


def row(kind, old, new, code, files=False):
    if kind == 'tag':
        return (f'<tr class="tag-code nl-0 ol-0" data-line-type="tag"><td colspan="2" class="lines-num"></td><td class="lines-escape"></td>'
                f'<td class="lines-type-marker"><span class="tw-font-mono" data-type-marker=""></span></td>'
                f'<td class="chroma lines-code blob-hunk"><code class="code-inner">{H.escape(code)}</code></td></tr>')
    mark = {'add': '+', 'del': '-', 'same': ''}[kind]
    btn = f'<button type="button" class="ui primary button add-code-comment add-code-comment-{"left" if kind == "del" else "right"}">{ic("octicon-plus")}</button>' if files else ''
    return (f'<tr class="{kind}-code" data-line-type="{kind}">'
            f'<td class="lines-num lines-num-old" data-line-num="{old or ""}"><span></span></td>'
            f'<td class="lines-num lines-num-new" data-line-num="{new or ""}"><span></span></td>'
            f'<td class="lines-escape"></td><td class="lines-type-marker"><span class="tw-font-mono" data-type-marker="{mark}"></span></td>'
            f'<td class="chroma lines-code{" lines-code-old" if not new else ""}">{btn}<code class="code-inner">{hl(code)}</code></td></tr>')


COLS = '<colgroup><col width="50"><col width="50"><col width="10"><col width="10"><col></colgroup>'

CLIENT = [  # src/upload/client.ts, the pull request's version
    ('tag', 0, 0, '@@ -34,9 +34,24 @@ export async function upload(file: Blob, url: string): Promise<Response> {'),
    ('same', 34, 34, 'export async function upload(file: Blob, url: string): Promise<Response> {'),
    ('same', 35, 35, '  const body = await file.arrayBuffer();'),
    ('del', 36, 0, "  return fetch(url, {method: 'PUT', body});"),
    ('add', 0, 36, '  let wait = 500;'),
    ('add', 0, 37, '  for (let attempt = 1; ; attempt++) {'),
    ('add', 0, 38, "    const res = await fetch(url, {method: 'PUT', body}).catch(() => null);"),
    ('add', 0, 39, '    if (res?.ok) return res;'),
    ('add', 0, 40, '    if (attempt === MAX_TRIES) throw new UploadError(res);'),
    ('add', 0, 41, '    await sleep(wait);'),
    ('add', 0, 42, '    wait *= 2;'),
    ('add', 0, 43, '  }'),
    ('same', 37, 44, '}'),
]
TEST = [
    ('tag', 0, 0, "@@ -8,6 +8,14 @@ describe('upload', () => {"),
    ('same', 8, 8, "describe('upload', () => {"),
    ('add', 0, 9, "  it('retries five times', async () => {"),
    ('add', 0, 10, '    const server = failingServer(2);'),
    ('add', 0, 11, '    await upload(blob, server.url);'),
    ('add', 0, 12, '    expect(server.calls).toBe(3);'),
]


def preview(rows):
    body = ''.join(row(*r) for r in rows)
    return (f'<div class="ui table segment"><div class="diff-file-box file-content"><div class="file-body file-code code-view code-diff code-diff-unified unicode-escaped">'
            f'<table data-paste-markdown-skip>{COLS}<tbody>{body}</tbody></table></div></div></div>')


# ---------- the reviewer's comments ----------
SEV = {'High': 'red', 'Medium': 'orange', 'Low': ''}


def sev(s):
    return f'<span class="ui mini basic label {SEV[s]}">{s}</span>'


SUGGEST_ROWS = [('del', 40, 0, '    if (attempt === MAX_TRIES) throw new UploadError(res);'),
                ('add', 0, 40, '    if (attempt === MAX_TRIES || (res && res.status < 500)) {'),
                ('add', 0, 41, '      throw new UploadError(res);'),
                ('add', 0, 42, '    }')]


def suggestion(state='open'):
    rows = ''.join(row(*r) for r in SUGGEST_ROWS)
    if state == 'open':
        foot = (f'<div class="ai-suggest-foot"><button type="button" class="ui tiny primary button">{ic("octicon-check", 14)} Apply</button>'
                f'<button type="button" class="ui tiny basic button">{ic("octicon-dependabot", 14)} Fix with an agent</button>'
                f'<span class="ai-suggest-hint">Apply adds one commit with these lines to <code>maria/upload-retry</code>.</span></div>')
    elif state == 'applied':
        foot = f'<div class="ai-suggest-foot ai-suggest-done">{ic("octicon-check", 16, "tw-text-green")} Applied in commit <a class="tw-font-mono" href="#">9f8e7d6</a> by <b>maria</b></div>'
    elif state == 'fixing':
        foot = f'<div class="ai-suggest-foot ai-suggest-done">{ic("gitea-running", 16, "rotate-clockwise tw-text-yellow")} An agent is fixing this · <a href="#">Task #42: Stop retrying a refused upload</a></div>'
    else:
        foot = f'<div class="ai-suggest-foot ai-suggest-done">{ic("octicon-check", 16, "tw-text-green")} Fixed in commit <a class="tw-font-mono" href="#">4c3b2a1</a> by an agent · <a href="#">Task #42</a></div>'
    return (f'<div class="ai-suggest"><div class="ai-suggest-head">{ic("octicon-light-bulb", 14)} Suggested change <span class="tw-text-text-light-2">· line 40</span></div>'
            f'<div class="diff-file-box file-content"><div class="file-body file-code code-diff code-diff-unified"><table>{COLS}<tbody>{rows}</tbody></table></div></div>{foot}</div>')


A_TEXT = 'A refused upload (an answer like 400 or 403) is tried again too, so a bad request goes out 3 times and the person waits for nothing. Try again only when the network fails or the server answers 500 or above.'
B_TEXT = 'The wait doubles each time with no upper limit. If someone raises <code>MAX_TRIES</code> later, the waits grow very long. Cap it, for example at 5 seconds.'
B_REPLY = 'That’s on purpose: we only try 3 times, so the longest wait is 2 seconds.'
B_ANSWER = 'You’re right, with 3 tries the wait stays short, so I’ll leave this as it is. A cap only matters if <code>MAX_TRIES</code> grows.'
C_TEXT = 'The test name says five times, but <code>MAX_TRIES</code> is 3 and the test checks 3 calls. Rename it to “retries three times”.'


def code_comment(name, when, body, extra='', agent=False, r=''):
    return (f'<div class="comment code-comment"><div class="content comment-container"><div class="comment-header"><div class="comment-header-left">'
            f'<a class="avatar">{av(20, name=name)}</a><span class="tw-text-text-light muted-links">{who(name)} {MARK if agent else ""} commented <a href="#">{when}</a></span></div>'
            f'<div class="comment-header-right">{role(r)}{REACT}{CTX}</div></div>'
            f'<div class="text comment-content"><div class="render-content markup">{body}</div>{extra}</div></div></div>')


EDITOR_ICONS = [['octicon-heading', 'octicon-bold', 'octicon-italic'], ['octicon-quote', 'octicon-code', 'octicon-link'],
                ['octicon-list-unordered', 'octicon-list-ordered', 'octicon-tasklist'], ['octicon-mention', 'octicon-cross-reference'], ['octicon-typography']]


def reply_form():
    groups = ''.join('<div class="markdown-toolbar-group">' + ''.join(f'<button type="button" class="markdown-toolbar-button">{ic(i)}</button>' for i in g) + '</div>' for g in EDITOR_ICONS)
    return (f'<form class="ui form comment-form"><div class="field"><div class="combo-markdown-editor">'
            f'<div class="ui top tabular menu"><a class="active item">Write</a><a class="item">Preview</a></div>'
            f'<div class="ui tab active"><markdown-toolbar>{groups}</markdown-toolbar>'
            f'<text-expander><textarea class="markdown-text-editor" placeholder="Leave a comment" rows="3"></textarea></text-expander></div></div></div>'
            f'<div class="field footer"><div class="flex-text-block tw-justify-end"><button class="ui submit primary tiny button btn-reply" type="button">Reply</button>'
            f'<button type="button" class="ui submit tiny basic button btn-cancel">Cancel</button></div></div></form>')


def conversation(path, rows, comments, resolved=None, open_reply=False):
    head_right = (f'<button type="button" class="btn tiny hide-outdated">{ic("octicon-fold", 16, "tw-mr-2")}Hide resolved</button>' if resolved else '')
    left = (f'<div class="ui grey text">{ic("octicon-check", 16, "tw-mr-1")}<b>{resolved}</b> marked this conversation as resolved</div>' if resolved else '')
    btns = ('<button type="button" class="ui tiny basic button resolve-conversation">' + ('Unresolve conversation' if resolved else 'Resolve conversation') + '</button>')
    if not open_reply:
        btns += f'<button type="button" class="comment-form-reply ui primary icon tiny button">{ic("octicon-reply", 12)}Reply</button>'
    return (f'<div class="ui segments conversation-holder"><div class="ui segment collapsible-comment-box tw-py-2 flex-left-right">'
            f'<div class="tw-flex tw-items-center"><a href="#" class="file-comment tw-ml-2 tw-break-anywhere">{path}</a></div><div class="tw-flex tw-items-center">{head_right}</div></div>'
            f'{preview(rows)}<div class="comment-code-cloud ui segment"><div class="ui comments tw-mb-0">{"".join(comments)}</div>'
            f'<div class="flex-text-block tw-flex-wrap tw-my-2"><div class="tw-flex-1">{left}</div><div class="flex-text-block">{btns}</div></div>'
            f'{reply_form() if open_reply else ""}</div></div>')


CONV_A = conversation('src/upload/client.ts', CLIENT[5:10], [code_comment('sam', '2 hours ago', f'<p>{sev("High")} {A_TEXT}</p>', suggestion(), True, 'Owner')], open_reply=True)
CONV_B = conversation('src/upload/client.ts', CLIENT[8:12], [
    code_comment('sam', '2 hours ago', f'<p>{sev("Medium")} {B_TEXT}</p>', agent=True, r='Owner'),
    code_comment('maria', '1 hour ago', f'<p>{B_REPLY}</p>', r='Author'),
    code_comment('sam', '1 hour ago', f'<p>{B_ANSWER}</p>', agent=True, r='Owner')], resolved='maria')
CONV_C = conversation('src/upload/client.test.ts', TEST[1:3], [code_comment('sam', '2 hours ago', f'<p>{sev("Low")} {C_TEXT}</p>', agent=True, r='Owner')])

# ---------- page chrome ----------


def navbar():
    return (f'<nav id="navbar"><div class="navbar-left"><a class="item" id="navbar-logo" href="#">{LOGO}</a>'
            '<a class="item" href="#">Issues</a><a class="item" href="#">Pull Requests</a><a class="item" href="#">Explore</a></div>'
            f'<div class="navbar-right"><button type="button" class="item navbar-jump not-mobile">{ic("octicon-search", 13)}<span class="navbar-jump-text">Jump to</span></button>'
            f'<a class="item" href="#">{ic("octicon-bell")}</a><div class="ui dropdown jump item"><span class="flex-text-block">{ic("octicon-plus")}<span class="not-mobile flex-text-block">{ic("octicon-triangle-down")}</span></span></div>'
            f'<div class="ui dropdown jump item"><span class="flex-text-block">{av(24, name="lee")}<span class="not-mobile flex-text-block">{ic("octicon-triangle-down")}</span></span></div></div></nav>')


TABS = [('octicon-code', 'Code', None), ('octicon-file-directory', 'Drive', None), ('octicon-issue-opened', 'Issues', 4), ('octicon-git-pull-request', 'Pull Requests', 2),
        ('octicon-workflow', 'Pipelines', None), ('octicon-tag', 'Releases', 3), ('octicon-pulse', 'Activity', None), ('octicon-book', 'Wiki', None), ('octicon-tools', 'Settings', None)]


def repo_header(active):
    items = ''.join(f'<a class="{"active " if t == active else ""}item" href="#">{ic(i)} {t}' + (f' <span class="ui small label">{n}</span>' if n else '') + '</a>' for i, t, n in TABS)
    return (f'<div class="secondary-nav"><div class="ui container"><div class="repo-header flex-left-right"><div class="flex-text-block">'
            f'<div class="repo-icon">{ic("octicon-repo", 24)}</div><div class="flex-text-block tw-flex-wrap tw-text-18"><a class="muted tw-font-normal" href="#">acme</a>/<a class="muted" href="#">webapp</a></div></div>'
            f'<div class="flex-text-block tw-flex-wrap"><a class="ui compact small basic button" href="#">{ic("octicon-eye")} Watch <span class="ui small label">4</span></a>'
            f'<a class="ui compact small basic button" href="#">{ic("octicon-star")} Star <span class="ui small label">12</span></a>'
            f'<a class="ui compact small basic button" href="#">{ic("octicon-repo-forked")} Fork <span class="ui small label">2</span></a></div></div></div>'
            f'<div class="ui container"><overflow-menu class="ui secondary pointing menu" data-ready=""><div class="overflow-menu-items">{items}</div></overflow-menu></div><div class="ui tabs divider"></div></div>')


def pr_title(commits, tab):
    t = {'conv': 'Conversation', 'files': 'Files Changed'}
    def a(key, icon, label, n):
        return f'<a class="item {"active" if key == tab else ""}" href="#">{ic(icon)} {label} <span class="ui small label">{n}</span></a>'
    return (f'<div class="issue-title-header"><div class="issue-title" id="issue-title-display"><h1>Add retry to the upload client <span class="index">#128</span></h1>'
            f'<div class="issue-title-buttons"><button type="button" class="ui small basic button">Edit</button></div></div>'
            f'<div class="issue-title-meta flex-text-block"><div class="ui green label issue-state-label">{ic("octicon-git-pull-request")} Open</div>'
            f'<div class="flex-text-block"><span class="pull-desc"><a href="#">maria</a> wants to merge {commits} commits from <code><a href="#">maria/upload-retry</a></code> into <code id="branch_target"><a href="#">main</a></code></span></div></div></div>'
            f'<div class="ui pull tabs container"><div class="ui top attached pull tabular menu">{a("conv", "octicon-comment-discussion", "Conversation", 7)}'
            f'{a("commits", "octicon-git-commit", "Commits", commits)}{a("files", "octicon-diff", "Files Changed", 2)}'
            f'<div class="flex-text-block tw-flex-shrink-0 tw-text-[13px] tw-ml-auto tw-pl-3 tw-font-semibold"><span><strong class="tw-text-diff-added-fg">+60</strong> <strong class="tw-text-diff-removed-fg">-6</strong></span>'
            f'<span class="diff-stats-bar"><div class="diff-stats-add-bar" style="width: 90.9%"></div></span></div></div><div class="ui tabs divider"></div></div>')


def page(cls, body, active='Pull Requests'):
    return f'<div class="mk-page">{navbar()}<div role="main" class="page-content {cls}">{repo_header(active)}{body}</div></div>'


# ---------- screen 1: conversation ----------


def description():
    return (f'<div class="timeline-item comment issue-content-comment"><a class="timeline-avatar" href="#">{av(40, name="maria")}</a><div class="content comment-container">'
            f'<div class="comment-header avatar-content-left-arrow"><div class="comment-header-left"><a class="inline-timeline-avatar" href="#">{av(24, name="maria")}</a>'
            f'<span class="tw-text-text-light muted-links">{who("maria")} commented <a href="#">3 hours ago</a></span></div>'
            f'<div class="comment-header-right">{REACT}{CTX}</div></div>'
            f'<div class="ui attached segment comment-body"><div class="render-content markup"><p>Uploads fail for good when the network drops for a moment.<br>'
            f'This tries a failed upload again, up to 3 times, and waits a little longer before each try.</p></div></div></div></div>')


def review(when, body, foot=True, approved=False):
    hint = (f'<div class="ai-review-foot"><span class="tw-flex-1 tw-text-text-light-2 tw-text-12">Reply to a comment to talk to the reviewer. Write <code>/review</code> for a fresh review.</span>'
            f'<button type="button" class="ui small basic button">{ic("octicon-sync", 14)} Review again</button></div>') if foot else ''
    badge = f'<span class="badge tw-text-white tw-bg-green">{ic("octicon-check")}</span>' if approved else f'<span class="badge">{ic("octicon-comment")}</span>'
    return (f'<div class="timeline-item event"><a class="timeline-avatar timeline-avatar-offset" href="#">{av(40)}</a>{badge}'
            f'<span class="comment-text-line">{who("sam")} {MARK} {"approved these changes" if approved else "reviewed"} <a href="#">{when}</a></span></div>'
            f'<div class="timeline-item comment"><div class="content comment-container"><div class="comment-header avatar-content-left-arrow"><div class="comment-header-left">'
            f'<a class="inline-timeline-avatar" href="#">{av(24)}</a><span class="comment-text-line">{who("sam")} left a comment</span></div>'
            f'<div class="comment-header-right">{role("Owner")}{REACT}{CTX}</div></div><div class="ui attached segment comment-body">{body}{hint}</div></div></div>')


REVIEW1 = (f'<div class="ai-review-verdict"><span class="ui small orange label">Changes needed</span>'
           f'<span class="ui small basic red label">1 High</span><span class="ui small basic orange label">2 Medium</span><span class="ui small basic label">1 Low</span></div>'
           '<div class="render-content markup"><p>This adds retries to uploads and fixes dropped uploads on a bad network. One real problem: refused uploads, '
           'like a 400 or 403 answer, are tried again, so a bad request goes out 3 times. The rest is small: an error loses its status code, the wait has no cap, and a test name is off.</p></div>'
           '<div class="ai-review-range">Reviewed 3 commits, <a class="tw-font-mono" href="#">a1b2c3d</a> to <a class="tw-font-mono" href="#">e4f5a6b</a></div>')
REVIEW2 = ('<div class="ai-review-verdict"><span class="ui small green label">Looks good</span></div>'
           '<div class="render-content markup"><p>Reviewed 2 new commits. The High and one Medium finding are fixed. Nothing new.</p></div>'
           '<div class="ai-review-range">Reviewed 2 new commits, <a class="tw-font-mono" href="#">e4f5a6b</a> to <a class="tw-font-mono" href="#">7c8d9e0</a></div>')


def push():
    commits = [('9f8e7d6', 'Apply the review’s suggestion on client.ts line 40'), ('7c8d9e0', 'Keep the status code in UploadError')]
    lst = ''.join(f'<div class="flex-text-block"><span class="badge badge-commit">{ic("octicon-git-commit")}</span>{av(20, name="maria")}'
                  f'<span class="tw-flex-1 tw-font-mono gt-ellipsis"><a class="muted" href="#">{m}</a></span>'
                  f'<span class="flex-text-block"><span class="flex-text-inline">{ic("octicon-check", 18, "commit-status icon tw-text-green")}</span><a class="ui label commit-id-short tw-font-mono" href="#">{s}</a></span></div>' for s, m in commits)
    return (f'<div class="timeline-item event"><span class="badge">{ic("octicon-repo-push")}</span><span class="comment-text-line">{who("maria")} added 2 commits <a href="#">40 minutes ago</a></span></div>'
            f'<div class="timeline-item commits-list">{lst}</div>')


REQ = '<div class="ui label">Required</div>'


def status(ok, ctx, desc, req=False):
    icon = ic('octicon-check', 18, 'commit-status icon tw-text-green') if ok else ic('octicon-x', 18, 'commit-status icon tw-text-red')
    return (f'<div class="item commit-status-item"><div class="flex-text-block tw-flex-1">{icon}<div class="gt-ellipsis">{ctx} <span class="tw-text-text-light-2">{desc}</span></div></div>'
            f'<div class="flex-text-block">{REQ if req else ""}<a href="#">Details</a></div></div>')


def merge_box():
    return (f'<div class="timeline-item comment pull-merge-box"><div class="timeline-avatar tw-text-green">{ic("octicon-git-merge", 40)}</div><div class="content">'
            f'<div class="ui segment fitted avatar-content-left-arrow"><div class="merge-section flex-divided-list items-px-default">'
            f'<div class="item flex-left-right commit-status-toggle"><div>All checks were successful</div><button type="button" class="btn interact-fg">Hide all checks</button></div>'
            f'<div class="item tw-p-0"><div class="commit-status-list flex-divided-list items-px-default">'
            f'{status(True, "ci / build (pull_request)", "Successful in 1m 12s")}{status(True, "anorak-review", "Looks good · no High findings open", True)}</div></div>'
            f'<div class="item"><div class="flex-text-block">{ic("octicon-check")} This pull request can be merged automatically.</div></div>'
            f'<div class="item"><div class="tw-min-h-[40px] tw-w-full"><div class="tw-flex"><div class="ui buttons merge-button green"><button class="ui button">{ic("octicon-git-merge")}'
            f'<span class="button-text">Create merge commit</span></button><div class="ui dropdown icon button">{ic("octicon-triangle-down", 14)}</div></div></div></div></div>'
            f'</div></div></div></div>')


EMPTY = '<span class="item empty-list">%s</span>'


def sidebar():
    def sec(title, body):
        return f'<div class="issue-sidebar-combo"><div class="ui dropdown full-width"><a class="fixed-text muted"><strong>{title}</strong> {ic("octicon-gear")}</a></div><div class="ui relaxed list flex-items-block">{body}</div></div>'
    rev = (f'<div class="item"><div class="flex-text-inline tw-flex-1"><a class="muted flex-text-inline tw-gap-2" href="#">{av(20)} sam</a></div>'
           f'<div class="flex-text-inline"><span class="tw-text-text-light">{ic("octicon-comment")}</span></div></div>')
    return (f'<div class="issue-content-right ui segment">{sec("Reviewers", rev)}<div class="divider"></div>'
            f'{sec("Labels", EMPTY % "No labels")}<div class="divider"></div>'
            f'{sec("Milestone", EMPTY % "No milestone")}<div class="divider"></div>'
            f'{sec("Assignees", EMPTY % "No one")}<div class="divider"></div>'
            f'<div class="ui participants"><span class="text"><strong>2 participants</strong></span><div class="flex-text-block tw-flex-wrap tw-mt-2">{av(28, name="maria")}{av(28)}</div></div></div>')


def screen1():
    tl = (description()
          + f'<div class="timeline-item-group">{review("2 hours ago", REVIEW1)}<div class="timeline-item event code-comments-list">{CONV_A}{CONV_B}{CONV_C}</div></div>'
          + push()
          + f'<div class="timeline-item-group">{review("20 minutes ago", REVIEW2, foot=False)}</div>'
          + merge_box())
    body = f'<div class="ui container">{pr_title(5, "conv")}<div class="issue-content"><div class="issue-content-left"><div class="comment-list">{tl}</div></div>{sidebar()}</div></div>'
    return page('repository view issue pull', body)


# ---------- screen 2: files changed ----------
CLIENT_FILES = CLIENT[:]


def file_box(name, add, dele, rows_html, viewed=False):
    return (f'<div class="diff-file-box file-content tw-mt-0"><div class="diff-file-header sticky-2nd-row ui top attached header">'
            f'<div class="diff-file-name tw-flex tw-flex-1 tw-items-center tw-gap-1 tw-flex-wrap"><div class="flex-text-block"><button type="button" class="fold-file btn interact-bg tw-flex-shrink-0 tw-p-1">{ic("octicon-chevron-down", 18)}</button>'
            f'<a class="muted file-link tw-font-mono" href="#">{name}</a></div><button type="button" class="btn interact-fg tw-p-2 tw-shrink-0">{ic("octicon-copy", 14)}</button></div>'
            f'<div class="diff-file-header-actions flex-text-block tw-justify-end tw-flex-wrap"><div class="flex-text-block tw-flex-shrink-0 tw-text-[13px]"><span><strong class="tw-text-diff-added-fg">+{add}</strong> <strong class="tw-text-diff-removed-fg">-{dele}</strong></span>'
            f'<span class="diff-stats-bar"><div class="diff-stats-add-bar" style="width: {100 * add / (add + dele):.1f}%"></div></span></div>'
            f'<label class="viewed-file-form unselectable"><input type="checkbox"> Viewed</label><button type="button" class="btn tw-p-1">{ic("octicon-kebab-horizontal", 18)}</button></div></div>'
            f'<div class="diff-file-body ui attached unstackable table segment"><div class="file-body file-code unicode-escaped code-diff code-diff-unified">'
            f'<table class="chroma" data-paste-markdown-skip>{COLS}<tbody>{rows_html}</tbody></table></div></div></div>')


def diff_comment(name, when, body, extra='', agent=False):
    return (f'<div class="comment"><div class="tw-mt-2 tw-mr-4"><a class="avatar" href="#">{av(28, name=name)}</a></div><div class="content comment-container">'
            f'<div class="comment-header avatar-content-left-arrow"><div class="comment-header-left"><span class="tw-text-text-light muted-links"><a href="#">{name}</a> {MARK if agent else ""} commented <a href="#">{when}</a></span></div>'
            f'<div class="comment-header-right"><div class="ui label basic small">Review</div>{REACT}{CTX}</div></div>'
            f'<div class="ui attached segment comment-body"><div class="render-content markup">{body}</div>{extra}</div></div></div>')


def diff_conversation(comments):
    return (f'<div class="conversation-holder"><div class="field comment-code-cloud"><div class="comment-list"><div class="ui comments">{comments}</div></div>'
            f'<div class="flex-text-block tw-mt-2 tw-flex-wrap tw-justify-end"><div class="ui buttons"><button type="button" class="ui icon tiny basic button previous-conversation">{ic("octicon-arrow-up", 12)} Previous</button>'
            f'<button type="button" class="ui icon tiny basic button next-conversation">{ic("octicon-arrow-down", 12)} Next</button></div>'
            f'<button type="button" class="ui icon tiny basic button resolve-conversation">Resolve conversation</button>'
            f'<button type="button" class="comment-form-reply ui primary icon tiny button">{ic("octicon-reply", 12)}Reply</button></div></div></div>')


def add_comment_row(conv):
    return f'<tr class="add-comment" data-line-type="add"><td class="add-comment-left add-comment-right" colspan="5">{conv}</td></tr>'


def screen2():
    rows = ''
    for r in CLIENT:
        rows += row(*r, files=True)
        if r[2] == 40 and r[0] == 'add':
            rows += add_comment_row(diff_conversation(diff_comment('sam', '2 hours ago', f'<p>{sev("High")} {A_TEXT}</p>', suggestion(), True)))
    test_rows = ''.join(row(*r, files=True) for r in TEST)
    detail = (f'<div class="diff-detail-box"><div class="flex-text-block tw-flex-wrap tw-ml-0.5"><button type="button" class="diff-toggle-file-tree-button not-mobile btn interact-fg">{ic("octicon-sidebar-collapse", 20, "icon")}</button>'
              f'<div class="diff-detail-stats tw-flex tw-items-center tw-flex-wrap">{ic("octicon-diff", 16, "tw-mr-1")}<strong> 2 changed files</strong>&nbsp;with&nbsp;<strong>60 additions</strong>&nbsp;and&nbsp;<strong>6 deletions</strong></div></div>'
              f'<div class="diff-detail-actions"><div class="not-mobile tw-flex tw-items-center tw-flex-col tw-whitespace-nowrap tw-mr-1"><label>0 / 2 files viewed</label><progress value="0" max="2"></progress></div>'
              f'<div class="ui dropdown tiny basic button">{ic("gitea-whitespace")}</div><div class="ui dropdown tiny basic button">{ic("octicon-kebab-horizontal")}</div>'
              f'<div class="ui jump dropdown tiny basic button custom">{ic("octicon-git-commit")}</div>'
              f'<div id="review-box"><button type="button" class="ui tiny primary button tw-pr-1 js-btn-review">Review <span class="ui small label review-comments-counter">0</span>{ic("octicon-triangle-down", 14, "dropdown icon")}</button></div></div></div>')
    body = (f'<div class="ui container fluid padded">{pr_title(5, "files")}{detail}<div id="diff-container"><div id="diff-boxes-column"><div id="diff-file-boxes">'
            f'{file_box("src/upload/client.ts", 38, 4, rows)}{file_box("src/upload/client.test.ts", 22, 2, test_rows)}</div></div></div></div>')
    return page('repository view issue pull files diff', body)


def screen2_after():
    conv = diff_conversation(diff_comment('sam', '2 hours ago', f'<p>{sev("High")} {A_TEXT}</p>', suggestion('applied'), True))
    return f'<div class="mk-page mk-pad"><div class="page-content repository view issue pull files diff"><div class="mk-narrow">{conv}</div></div></div>'


# ---------- screen 3: states of the review row ----------


def state_row(icon, text, action='', by_agent=False):
    lead = f'{who("sam")} {MARK} ' if by_agent else ''
    return f'<div class="timeline-item event"><span class="badge">{icon}</span><span class="comment-text-line">{lead}{text}</span>{action}</div>'



def screen3():
    rows = [
        ('1 · Running', state_row(ic('gitea-running', 16, 'rotate-clockwise tw-text-yellow'), 'Reviewing… started <a href="#">40 seconds ago</a>', by_agent=True)),
        ('2 · Draft', state_row(ic('octicon-git-pull-request-draft'), '<span class="tw-text-text">Draft. The review starts when this is marked ready.</span>')),
        ('3 · From a fork', state_row(ic('octicon-repo-forked'), '<span class="tw-text-text">This pull request comes from a fork. The review runs on sam’s AI login once someone with write access says yes.</span>',
                                     '<button type="button" class="ui small basic button tw-ml-auto">Review this pull request</button>')),
        ('4 · No login', state_row(ic('octicon-alert', 16, 'tw-text-yellow'), '<span class="tw-text-text">No review: sam is not signed in to an AI engine on this repository’s agent host.</span> <a class="tw-text-primary" href="#">Open settings</a>')),
    ]
    inner = ''.join(f'<div class="mk-sub">{t}</div><div class="comment-list">{r}</div>' for t, r in rows)
    return f'<div class="mk-page mk-pad"><div class="page-content repository view issue pull"><div class="mk-narrow">{inner}</div></div></div>'


# ---------- screen 4: settings ----------


def settings_nav():
    def a(t, on=False):
        return f'<a class="{"active " if on else ""}item" href="#">{t}</a>'
    return (f'<div class="flex-container-nav settings-nav"><div class="ui fluid vertical menu" id="settings-nav-menu"><div class="header item"><span class="settings-nav-title">Settings</span></div>'
            + a('Repository') + a('Public Access') + a('Collaborators') + a('Webhooks') + a('Branches') + a('Tags') + a('Deploy Keys') + a('Pipelines')
            + f'<details class="item" open><summary>Agents</summary><div class="menu">{a("Host", True)}{a("Memories")}</div></details>'
            + '<details class="item"><summary>Actions</summary></details>' + a('Audit Log') + '</div></div>')


def chk(name, on, label, help_):
    return (f'<div class="field"><div class="ui checkbox"><input type="checkbox" id="{name}" {"checked" if on else ""}><label for="{name}">{label}</label>'
            f'<p class="help">{help_}</p></div></div>')


def screen4():
    host = ('<h4 class="ui top attached header">Agent host</h4><div class="ui attached segment"><p>Agents for everyone who can write to this repository run on this host, each as their own OS user.</p>'
            '<form class="ui form"><div class="field"><label>Agent host</label><div class="ui selection dropdown">'
            f'{ic("octicon-triangle-down", 14, "dropdown icon")}<div class="text"><span class="flex-text-inline tw-gap-3">build-box <span class="tw-text-text-light">Repository</span> <span class="tw-text-green">Online</span></span></div></div></div>'
            '<button type="button" class="ui primary button">Update Settings</button></form></div>')
    reviewers = ''.join(
        f'<label class="agent-repo-chk"><input type="checkbox" {"checked" if on else ""}><span class="agent-eng {cls}" aria-hidden="true">{letter}</span><span class="gt-ellipsis">{name}</span><small>{hint}</small></label>'
        for on, cls, letter, name, hint in [(True, 'agent-eng-claude', 'C', 'Careful reviewer', 'Claude · Opus 5.5'), (False, 'agent-eng-codex', 'X', 'Second opinion', 'Codex · GPT-5.5')])
    picker = (f'<div class="ui selection dropdown ai-person">{ic("octicon-triangle-down", 14, "dropdown icon")}<div class="text"><span class="flex-text-inline tw-gap-2">{av(20)} sam <span class="tw-text-text-light">Owner</span></span></div></div>')
    reviews = (
        '<h4 class="ui top attached header">Pull request reviews</h4><div class="ui attached segment"><form class="ui form">'
        '<div class="field"><div class="ui toggle checkbox"><input type="checkbox" id="pr-reviews" checked><label for="pr-reviews">Review pull requests</label></div>'
        '<p class="help">The reviewer reads every new pull request and leaves a review with comments on lines. Anyone can ask for a fresh review by writing <code>/review</code> in a comment.</p></div>'
        f'<div class="field"><label>Reviews run as</label>{picker}<p class="help">Reviews use this person’s AI login and count toward their usage.</p></div>'
        + chk('count-approval', False, 'Count “Looks good” as sam’s approval',
              'Only sam can turn this on. When it is on, a review that finds nothing to fix approves the pull request in sam’s name. It never approves sam’s own pull requests.')
        + f'<div class="field"><span class="agent-profiles-label">Reviewers</span><div class="agent-profiles">{reviewers}</div><p class="agent-profiles-help">From sam’s agents. Each one ticked posts its own review.</p></div>'
        + chk('skip-drafts', True, 'Skip drafts', 'A draft gets its review when it is marked ready.')
        + chk('new-commits', True, 'Review new commits', 'New commits pushed to an open pull request get a review of only what changed.')
        + '<div class="ui message">To stop merging until the review passes, require the <code>anorak-review</code> check in <a href="#">branch protection</a>.</div>'
        '<button type="button" class="ui primary button">Update Settings</button></form></div>')
    issues = ('<h4 class="ui top attached header">Issues</h4><div class="ui attached segment"><form class="ui form">'
              + chk('auto-issues', True, 'Create issues for tasks', 'A task opens an issue for its work when the agent first changes a file, and a bigger job becomes an epic with a step issue for each part.')
              + '<button type="button" class="ui primary button">Update Settings</button></form></div>')
    body = (f'<div class="ui container flex-container">{settings_nav()}<div class="flex-container-main"><div class="repo-setting-content">{host}'
            f'<div class="ai-new">{reviews}</div>{issues}</div></div></div>')
    return page('repository settings agents', body, 'Settings')


# ---------- screen 5: fix with an agent ----------


def screen5():
    a = conversation('src/upload/client.ts', CLIENT[8:10], [code_comment('sam', '2 hours ago', f'<p>{sev("High")} {A_TEXT}</p>', suggestion('fixing'), True, 'Owner')])
    b = conversation('src/upload/client.ts', CLIENT[8:10], [code_comment('sam', '2 hours ago', f'<p>{sev("High")} {A_TEXT}</p>', suggestion('fixed'), True, 'Owner')])
    return (f'<div class="mk-page mk-pad"><div class="page-content repository view issue pull"><div class="mk-narrow">'
            f'<div class="mk-sub">While the agent works</div><div class="comment-list"><div class="timeline-item event code-comments-list">{a}</div></div>'
            f'<div class="mk-sub">When it has pushed</div><div class="comment-list"><div class="timeline-item event code-comments-list">{b}</div></div></div></div></div>')


# ---------- screen 6: "Looks good" counted as an approval ----------
REVIEW2_BODY = REVIEW2.split('<div class="ai-review-range">')[0]


def screen6():
    tl = f'<div class="timeline-item-group">{review("20 minutes ago", REVIEW2_BODY, foot=False, approved=True)}</div>{merge_box()}'
    before = (f'<div class="ui segment"><div class="flex-text-block">{ic("octicon-x", 16, "tw-text-red")} '
              'This pull request doesn&#39;t have enough required approvals yet. 0 of 1 official approvals granted.</div></div>')
    return (f'<div class="mk-page mk-pad"><div class="page-content repository view issue pull"><div class="mk-narrow">'
            f'<div class="mk-sub">Timeline · main asks for 1 approval, now 1 of 1</div><div class="comment-list">{tl}</div>'
            f'<div class="mk-sub">The approvals line the same box showed before this review</div>{before}</div></div></div>')


# ---------- the sheet ----------
SCREENS = [
    ('s1', 'First version', '1 · Pull request, Conversation tab',
     'The reviewer posts as sam, marked as made by an agent. Both reviews are plain reviews here, because counting “Looks good” as an approval is off unless sam turns it on (screen 6). '
     'Comment (a) is drawn before its Apply click. One of the two Medium comments is left out to keep the picture short.', screen1),
    ('s2', 'First version', '2 · Files changed tab',
     'Comment (a) inline at line 40 of the new file, with its suggested change and Apply.', screen2),
    ('s2b', 'First version', '2 · The same comment after maria clicks Apply', 'The buttons give way to the commit that carries the lines.', screen2_after),
    ('s3', 'First version', '3 · The review row on the Conversation tab, four states',
     'Where the review will appear, the timeline shows what is happening instead.', screen3),
    ('s4', 'First version', '4 · Repository settings → Agents → Host, new “Pull request reviews” section',
     'The new section (outlined) sits between the existing Agent host and Issues sections of this page.', screen4),
    ('s5', 'Later step', '5 · What Fix with an agent leads to', 'The comment hands its finding to a coding agent, which pushes a commit to the pull request.', screen5),
    ('s6', 'First version', '6 · When “Count Looks good as approval” is on',
     'The second review approves the pull request in sam’s name, and the merge box counts it.', screen6),
]

OWN = '''
html,body{background:#0b0c10!important}
body{margin:0;padding:0 0 40px}
.mk-top{position:sticky;top:0;z-index:50;display:flex;flex-wrap:wrap;align-items:center;gap:6px;padding:10px 16px;background:#0b0c10;border-bottom:1px solid var(--color-secondary)}
.mk-top b{margin-right:8px;font-size:15px;color:var(--color-text)}
.mk-top button{font:inherit;font-size:13px;padding:4px 10px;border:1px solid var(--color-secondary);border-radius:999px;background:transparent;color:var(--color-text-light);cursor:pointer}
.mk-top button[aria-pressed="true"]{background:var(--color-primary);border-color:var(--color-primary);color:#fff}
.mk-sec{margin:28px 0 0}
.mk-cap{display:flex;align-items:center;gap:8px;padding:0 16px;margin:0 0 3px;font-size:16px;font-weight:600;color:var(--color-text)}
.mk-tag{font-size:11px;font-weight:600;letter-spacing:.03em;text-transform:uppercase;padding:1px 8px;border-radius:999px;background:rgba(63,185,80,.16);color:#7fd18b}
.mk-tag.later{background:rgba(146,91,235,.18);color:#bd96fa}
.mk-note{padding:0 16px;margin:0 0 10px;font-size:13px;color:var(--color-text-light-2)}
.mk-frame{width:1280px;max-width:100%;border:1px solid var(--color-secondary);border-radius:10px;overflow:hidden;background:var(--color-body)}
.mk-frame.small{width:auto;max-width:1000px;margin:0 16px}
.mk-page{background:var(--color-body);padding-bottom:28px}
.mk-pad{padding:16px 20px 20px}
.mk-narrow{max-width:900px}
.mk-sub{margin:14px 0 4px;font-size:12px;font-weight:600;color:var(--color-text-light-2);text-transform:uppercase;letter-spacing:.04em}
.mk-sub:first-child{margin-top:0}
.mk-page .page-content{margin-top:0}
.mk-pad .comment-list .timeline-item.event{padding-left:15px}

/* ---- new looks: nothing in the repo draws these yet ---- */
.agent-made-issue .agent-eng{margin-left:2px}
.ai-review-verdict{display:flex;flex-wrap:wrap;align-items:center;gap:6px;margin-bottom:10px}
.ai-review-verdict .ui.label{margin:0}
.ai-review-range{margin-top:8px;color:var(--color-text-light);font-size:13px}
.ai-review-foot{display:flex;align-items:center;gap:10px;margin:12px -1em -1em;padding:8px 1em;border-top:1px solid var(--color-secondary);background:var(--color-box-header);border-radius:0 0 var(--border-radius) var(--border-radius)}
.ai-suggest{margin-top:8px;border:1px solid var(--color-secondary);border-radius:var(--border-radius);overflow:hidden;background:var(--color-code-bg)}
.ai-suggest-head{display:flex;align-items:center;gap:6px;padding:5px 10px;font-size:13px;font-weight:var(--font-weight-semibold);background:var(--color-box-header);border-bottom:1px solid var(--color-secondary)}
.ai-suggest .diff-file-box{border:0;margin:0}
.ai-suggest .code-diff table{width:100%;border-collapse:collapse}
.ai-suggest-foot{display:flex;flex-wrap:wrap;align-items:center;gap:6px;padding:7px 10px;border-top:1px solid var(--color-secondary);background:var(--color-box-header)}
.ai-suggest-foot .ui.button{margin:0}
.ai-suggest-hint{margin-left:6px;font-size:12px;color:var(--color-text-light-2)}
.ai-suggest-done{gap:6px;font-size:13px;color:var(--color-text-light)}
.ai-suggest-done b{color:var(--color-text)}
.ai-new{position:relative;margin:0 0 14px;padding:0;outline:2px dashed rgba(146,91,235,.7);outline-offset:6px;border-radius:2px}
.ai-person{min-width:260px}
.ai-new .agent-profiles{display:block}
'''

JS = '''<script>
document.documentElement.classList.add('mk-js');
const b=[...document.querySelectorAll('.mk-top button')];
b.forEach(x=>x.addEventListener('click',()=>{b.forEach(y=>y.setAttribute('aria-pressed',y===x));
document.querySelectorAll('.mk-sec').forEach(s=>{s.hidden=x.dataset.s!=='all'&&!s.dataset.s.startsWith(x.dataset.s)})}));
</script>'''


def build():
    secs = []
    for sid, tag, cap, note, fn in SCREENS:
        small = sid in ('s2b', 's3', 's5', 's6')
        secs.append(f'<section class="mk-sec" data-s="{sid}"><div class="mk-cap"><span class="mk-tag{" later" if tag == "Later step" else ""}">{tag}</span>{cap}</div>'
                    f'<div class="mk-note">{note}</div><div class="mk-frame{" small" if small else ""}">{fn()}</div></section>')
    tabs = '<button type="button" data-s="all" aria-pressed="true">All</button>' + ''.join(
        f'<button type="button" data-s="s{i}" aria-pressed="false">{i} · {t}</button>' for i, t in [(1, 'Conversation'), (2, 'Files changed'), (3, 'Review row'), (4, 'Settings'), (5, 'Fix with an agent'), (6, 'Counts as approval')])
    body = f'<div class="mk-top"><b>Pull request reviewer · mockup</b>{tabs}</div>' + ''.join(secs)
    style = css(REPO) + '\n' + tailwind(body, REPO) + '\n' + OWN
    return (f'<!doctype html><html lang="en" data-theme="gitea-dark"><head><meta charset="utf-8"><meta name="viewport" content="width=1280">'
            f'<title>Pull request reviewer</title><style>{style}</style></head><body>{body}{JS}</body></html>')


if __name__ == '__main__':
    out = build()
    open(HERE + '/index.html', 'w').write(out)
    print(len(out))
