/** Client-side copy of the server's webhook URL rules; the server re-validates on save. */
export const isValidWebhookUrl = (value: string): boolean => {
  const trimmed = value.trim();
  if (!trimmed) {
    return false;
  }
  for (const ch of trimmed) {
    const code = ch.charCodeAt(0);
    if (code < 0x20 || code === 0x7f || /\s/.test(ch)) {
      return false;
    }
  }
  try {
    const url = new URL(trimmed);
    return url.protocol === 'https:' && url.hostname.length > 0 && !url.username && !url.password;
  } catch {
    return false;
  }
};

/** Server-side cap on the subscription filter. */
export const MAX_FILTER_LENGTH = 2048;
