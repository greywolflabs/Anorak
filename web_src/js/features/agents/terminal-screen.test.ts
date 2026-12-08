import {Terminal} from '@xterm/xterm';
import {clearTerminal, openTerminalLink, signInHints, terminalLines} from './terminal-screen.ts';

test('clearTerminal clears output still queued', async () => {
  const el = document.createElement('div');
  document.body.append(el);
  const term = new Terminal({rows: 5, cols: 20});
  term.open(el);
  term.write('old output\r\nmore');
  clearTerminal(term);
  await new Promise<void>((resolve) => term.write('new', resolve));
  const lines = Array.from({length: 2}, (_, i) => term.buffer.active.getLine(i)!.translateToString(true));
  expect(lines).toEqual(['new', '']);
  term.dispose();
  el.remove();
});

test('openTerminalLink opens web links only, apart from this page', () => {
  const open = vi.spyOn(window, 'open').mockReturnValue(null);
  const click = new MouseEvent('click');
  openTerminalLink(click, 'https://claude.com/cai/oauth/authorize?x=1');
  openTerminalLink(click, 'data:text/html,hello');
  openTerminalLink(click, 'file:///etc/passwd');
  expect(open.mock.calls).toEqual([['https://claude.com/cai/oauth/authorize?x=1', '_blank', 'noopener,noreferrer']]);
  open.mockRestore();
});

test('signInHints finds the one-time code and the sign-in page', () => {
  expect(signInHints([
    '  1. Open this link in your browser and sign in',
    '     https://auth.openai.com/codex/device',
    '  2. Enter this one-time code after you are signed in (expires in 15 minutes)',
    '     ABCD-EFGHI',
  ])).toEqual({code: 'ABCD-EFGHI', link: 'https://auth.openai.com/codex/device'});
  expect(signInHints(['│  WXYZ-12345  │', 'Visit https://claude.com/cai/oauth/authorize?e2e=1.'])).toEqual({code: 'WXYZ-12345', link: 'https://claude.com/cai/oauth/authorize?e2e=1'});
  expect(signInHints(['│ https://auth.openai.com/codex/device│'])).toEqual({code: '', link: 'https://auth.openai.com/codex/device'});
  expect(signInHints(['Paste code here if prompted >', 'ok-not-a-code', 'NO-SPACE CODE'])).toEqual({code: '', link: ''});
});

test('terminalLines joins a wrapped line back', async () => {
  const el = document.createElement('div');
  document.body.append(el);
  const term = new Terminal({rows: 5, cols: 10});
  term.open(el);
  await new Promise<void>((resolve) => term.write('https://example.com/abc\r\nnext', resolve));
  expect(terminalLines(term).slice(0, 2)).toEqual(['https://example.com/abc', 'next']);
  term.dispose();
  el.remove();
});
