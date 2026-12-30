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

/** Server-side cap on the subscription filter (see private_notification_subscriptions_server.go). */
export const MAX_FILTER_LENGTH = 2048;
