// a colour per agent from the ACP list, the same on every page: one of the theme's, picked by its id
export function acpTileClass(id: string): string {
  let h = 7;
  for (let i = 0; i < id.length; i++) h = (h * 31 + id.charCodeAt(i)) >>> 0;
  return `acp-tile-${h % 6}`;
}

// fills a locale text's %[n]s or %[n]d, and a lone %s or %d with the first argument
export function formatText(text: string, ...args: (string | number)[]): string {
  let out = text;
  for (const [i, a] of args.entries()) {
    out = out.replaceAll(`%[${i + 1}]s`, () => String(a)).replaceAll(`%[${i + 1}]d`, () => String(a));
  }
  return out.replace(/%[sd]/, () => String(args[0] ?? ''));
}
