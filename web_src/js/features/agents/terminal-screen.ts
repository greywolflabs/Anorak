import type {Terminal} from '@xterm/xterm';

// clearTerminal resets the terminal through its write queue (RIS), behind the output already queued: reset() acts at
// once, and output still queued would then draw on the cleared screen
export function clearTerminal(term: Terminal) {
  term.write('\x1bc');
}

// openTerminalLink opens a web link the terminal shows, such as an engine's sign-in page, in a new tab that can't reach
// this one; anything but http(s) stays closed
export function openTerminalLink(_e: MouseEvent, uri: string) {
  if (!/^https?:\/\//i.test(uri)) return;
  window.open(uri, '_blank', 'noopener,noreferrer');
}

// terminalLines are the terminal's last lines as written, at most the last `last` rows, a line the terminal wrapped
// joined back
export function terminalLines(term: Terminal, last = 200): string[] {
  const buffer = term.buffer.active;
  const lines: string[] = [];
  for (let i = Math.max(0, buffer.length - last); i < buffer.length; i++) {
    const line = buffer.getLine(i);
    if (!line) continue;
    const text = line.translateToString(true);
    if (line.isWrapped && lines.length) {
      lines[lines.length - 1] += text;
    } else {
      lines.push(text);
    }
  }
  return lines;
}

// signInHints finds the latest one-time code a sign-in shows on a line of its own, as Codex's device sign-in does, and
// the latest web link, so the page offers them without selecting text: an engine that takes the mouse, as Codex's
// does, leaves a plain drag selecting nothing
export function signInHints(lines: string[]): {code: string, link: string} {
  let code = '', link = '';
  for (const line of lines) {
    const text = line.replace(/^[^A-Za-z0-9]+|[^A-Za-z0-9]+$/g, ''); // spaces and a box's borders around it aren't part of it
    if (/^[A-Z0-9]{4,8}(?:-[A-Z0-9]{4,8})+$/.test(text)) code = text;
    const url = /https?:\/\/[^\s"'<>|│┃║]+/i.exec(line)?.[0]; // a box's border ends it
    if (url) link = url.replace(/[.,;:!?)\]]+$/, '');
  }
  return {code, link};
}
