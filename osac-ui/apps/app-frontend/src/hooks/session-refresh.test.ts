import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { clearSessionExpiry, saveSessionExpiry, startSessionRefresh } from './session-refresh';

const expiryKey = 'osac.sessionExpiry';

const dispatchExpiryChange = () => {
  window.dispatchEvent(
    Object.assign(new Event('storage'), {
      key: expiryKey,
      newValue: localStorage.getItem(expiryKey),
      storageArea: localStorage,
    }),
  );
};

describe('OIDC session refresh', () => {
  const stops: Array<() => void> = [];

  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-01-01T00:00:00Z'));
  });

  afterEach(() => {
    stops.splice(0).forEach((stop) => stop());
    clearSessionExpiry();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it('keeps refreshing in the second tab after the tab that logged in closes', async () => {
    saveSessionExpiry(60);
    const first = vi.fn().mockResolvedValue(60);
    const second = vi.fn().mockResolvedValue(60);
    const closeFirst = startSessionRefresh(first);
    stops.push(startSessionRefresh(second));
    closeFirst();

    await vi.advanceTimersByTimeAsync(44_999);
    expect(second).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(45_001);
    expect(first).not.toHaveBeenCalled();
    expect(second).toHaveBeenCalledTimes(2);
    expect(Number(localStorage.getItem(expiryKey))).toBe(Date.now() / 1000 + 60);
  });

  it.each([undefined, 10])('refreshes on startup with %s seconds remaining', async (remaining) => {
    if (remaining !== undefined) {
      saveSessionExpiry(remaining);
    }
    const renew = vi.fn().mockResolvedValue(60);
    stops.push(startSessionRefresh(renew));
    await vi.advanceTimersByTimeAsync(0);
    expect(renew).toHaveBeenCalledOnce();
    expect(Number(localStorage.getItem(expiryKey))).toBe(Date.now() / 1000 + 60);
  });

  it.each([undefined, 0])('stops after a startup refresh returns a lifetime of %s', async (ttl) => {
    const renew = vi.fn().mockResolvedValue(ttl);
    stops.push(startSessionRefresh(renew));
    await vi.advanceTimersByTimeAsync(60_000);

    expect(renew).toHaveBeenCalledOnce();
    expect(vi.getTimerCount()).toBe(0);
  });

  it.each(['succeeds', 'fails'])(
    'stops refreshing after logout in another tab even if a pending renewal %s',
    async (outcome) => {
      saveSessionExpiry(15);
      const renew = vi.fn(async () => {
        await new Promise((resolve) => window.setTimeout(resolve, 100));
        if (outcome === 'fails') {
          throw new Error('Refresh unavailable');
        }
        return 60;
      });
      stops.push(startSessionRefresh(renew));
      await vi.advanceTimersByTimeAsync(0);
      expect(renew).toHaveBeenCalledOnce();

      clearSessionExpiry();
      dispatchExpiryChange();
      await vi.advanceTimersByTimeAsync(60_000);

      expect(localStorage.getItem(expiryKey)).toBeNull();
      expect(renew).toHaveBeenCalledOnce();

      saveSessionExpiry(30);
      dispatchExpiryChange();
      await vi.advanceTimersByTimeAsync(15_000);
      expect(renew).toHaveBeenCalledTimes(2);
    },
  );

  it.each([undefined, 15])(
    'keeps the expiry cleared when logout races a renewal starting with %s seconds remaining',
    async (remaining) => {
      if (remaining !== undefined) {
        saveSessionExpiry(remaining);
      }
      const renew = vi.fn(() => {
        clearSessionExpiry(); // The other tab's storage event hasn't arrived yet.
        return Promise.resolve(60);
      });
      stops.push(startSessionRefresh(renew));
      await vi.advanceTimersByTimeAsync(0);

      expect(localStorage.getItem(expiryKey)).toBeNull();
      await vi.advanceTimersByTimeAsync(60_000);
      expect(renew).toHaveBeenCalledOnce();
    },
  );

  it.each([true, false])(
    'recovers when the other tab holding the lock renews: %s',
    async (renewed) => {
      saveSessionExpiry(15);
      const renew = vi.fn().mockResolvedValue(60);
      const request = vi.fn(
        async (
          name: string,
          _options: LockOptions,
          callback: (lock: Lock | null) => Promise<void> | void,
        ) => {
          await callback({ name, mode: 'exclusive' });
        },
      );
      request.mockImplementationOnce(async (_name, _options, callback) => {
        await callback(null);
      });
      vi.stubGlobal('navigator', { locks: { request } });
      stops.push(startSessionRefresh(renew));

      await vi.advanceTimersByTimeAsync(0);
      expect(renew).not.toHaveBeenCalled();
      if (renewed) {
        saveSessionExpiry(60);
      }
      await vi.advanceTimersByTimeAsync(1_000);
      expect(renew).toHaveBeenCalledTimes(renewed ? 0 : 1);
      if (renewed) {
        await vi.advanceTimersByTimeAsync(44_000);
        expect(renew).toHaveBeenCalledOnce();
      }
    },
  );
});
