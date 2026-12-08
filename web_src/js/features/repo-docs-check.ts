export type UploadCheck = {refused: 'size' | null, quotaWarning: boolean};

// checkUpload is the check made before a file is sent: only the size refuses it, the quota only warns. The server
// decides the type from the content.
export function checkUpload(size: number, opts: {maxFileSize: number, maxSize: number, used: number}): UploadCheck {
  return {refused: size > opts.maxFileSize ? 'size' : null, quotaWarning: opts.maxSize > 0 && opts.used + size > opts.maxSize};
}
