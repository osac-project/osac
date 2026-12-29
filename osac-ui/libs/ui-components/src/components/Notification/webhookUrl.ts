/**
 * Client-side gate mirroring the server's webhook URL rules. The fulfillment
 * service is the authority and re-validates on create/update (userinfo and
 * control characters are rejected there); this exists so the form can catch
 * those before submitting instead of surfacing a raw gRPC error.
 */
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

/**
 * Structural sanity check for an advanced CEL filter: balanced brackets and
 * closed string literals outside comments. This gates the subscription form
 * against truncated or garbled input — it is not a substitute for the server's
 * CEL compiler, which still rejects semantically invalid expressions at submit
 * time. Returns true when the input is structurally broken.
 */
export const filterSyntaxError = (filter: string): boolean => {
  let paren = 0;
  let bracket = 0;
  let brace = 0;
  let inString: '"' | "'" | null = null;
  let index = 0;
  while (index < filter.length) {
    const char = filter[index];
    const next = filter[index + 1];
    if (inString === '"') {
      if (char === '\\') {
        index += 2;
        continue;
      }
      if (char === '"') {
        inString = null;
      }
      index += 1;
      continue;
    }
    if (inString === "'") {
      // Single-quoted CEL strings escape a quote by doubling it.
      if (char === "'") {
        if (next === "'") {
          index += 2;
          continue;
        }
        inString = null;
      }
      index += 1;
      continue;
    }
    if (char === '/' && next === '/') {
      const endOfLine = filter.indexOf('\n', index);
      index = endOfLine === -1 ? filter.length : endOfLine + 1;
      continue;
    }
    if (char === '/' && next === '*') {
      const endOfComment = filter.indexOf('*/', index + 2);
      if (endOfComment === -1) {
        return true;
      }
      index = endOfComment + 2;
      continue;
    }
    if (char === '"' || char === "'") {
      inString = char;
      index += 1;
      continue;
    }
    if (char === '(') {
      paren += 1;
    } else if (char === ')') {
      paren -= 1;
    } else if (char === '[') {
      bracket += 1;
    } else if (char === ']') {
      bracket -= 1;
    } else if (char === '{') {
      brace += 1;
    } else if (char === '}') {
      brace -= 1;
    }
    if (paren < 0 || bracket < 0 || brace < 0) {
      return true;
    }
    index += 1;
  }
  return inString !== null || paren !== 0 || bracket !== 0 || brace !== 0;
};

/** Server-side cap on the subscription filter (see private_notification_subscriptions_server.go). */
export const MAX_FILTER_LENGTH = 2048;
