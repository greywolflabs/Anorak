import {POST} from '../../modules/fetch.ts';

// uploads a file to an agents attachments route, answering its UUID
export async function uploadAttachment(url: string, file: File): Promise<string> {
  const data = new FormData();
  data.append('file', file);
  const resp = await POST(url, {data});
  if (!resp.ok) throw new Error(String(resp.status));
  return (await resp.json()).uuid;
}

// removes an upload no message sent
export async function removeAttachment(url: string, uuid: string) {
  try {
    await POST(`${url}/${encodeURIComponent(uuid)}/remove`);
  } catch {} // left unsent, as any upload never sent
}

// the files a paste attaches: none for copied spreadsheet cells, which come with a picture of them
export function pastedFiles(e: ClipboardEvent): File[] {
  const files = Array.from(e.clipboardData?.files ?? []);
  return e.clipboardData!.types.includes('text/plain') && files.every((f) => f.type.startsWith('image/')) ? [] : files;
}
