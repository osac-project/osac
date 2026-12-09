const EXPIRATION_KEY = 'osac.sessionExpiry';
const refreshLeadMs = 15_000;
const maxTimeout = 2 ** 31 - 1;

export const clearSessionExpiry = () => localStorage.removeItem(EXPIRATION_KEY);

const isValidLifetime = (expiresIn: unknown): expiresIn is number =>
  typeof expiresIn === 'number' && Number.isFinite(expiresIn) && expiresIn > 0;

export const saveSessionExpiry = (expiresIn: number) => {
  if (!isValidLifetime(expiresIn)) {
    throw new Error('Invalid session lifetime');
  }
  localStorage.setItem(EXPIRATION_KEY, String(Math.floor(Date.now() / 1000) + expiresIn));
};

const expiryTime = () => Number(localStorage.getItem(EXPIRATION_KEY)) * 1000 || 0;

export const startSessionRefresh = (
  renew: (signal: AbortSignal) => Promise<number | undefined>,
) => {
  let controller = new AbortController();
  let timer: number;

  const schedule = (delay: number, signal = controller.signal) => {
    if (signal.aborted) {
      return;
    }
    window.clearTimeout(timer);
    const expectedExpiry = expiryTime();
    if (!expectedExpiry) {
      return;
    }
    timer = window.setTimeout(
      () => {
        const refresh = () => refreshIfDue(expectedExpiry, signal);
        const request = navigator.locks
          ? navigator.locks.request(EXPIRATION_KEY, { ifAvailable: true }, (lock) => {
              // The storage event reschedules us on success. Retry in case the owner closes first.
              if (!lock) {
                schedule(1_000, signal);
                return;
              }
              return refresh();
            })
          : refresh();
        void request.catch(() => schedule(5_000, signal));
      },
      Math.min(maxTimeout, Math.max(0, delay)),
    );
  };

  const scheduleFromNewExpiry = () => {
    const remaining = expiryTime() - Date.now();
    // A newly issued token with a short lifetime should still last half its lifetime.
    schedule(Math.max(remaining / 2, remaining - refreshLeadMs));
  };

  const refreshIfDue = async (expectedExpiry: number, signal: AbortSignal) => {
    if (signal.aborted) {
      return;
    }
    // Another tab may have renewed the cookies since this timer was set.
    const currentExpiry = expiryTime();
    if (currentExpiry !== expectedExpiry || currentExpiry - Date.now() > refreshLeadMs) {
      if (currentExpiry) {
        scheduleFromNewExpiry();
      }
      return;
    }
    const expiresIn = await renew(signal);
    // The clear may already be visible in storage before its event reaches this tab.
    if (isValidLifetime(expiresIn) && !signal.aborted && expiryTime() === expectedExpiry) {
      saveSessionExpiry(expiresIn);
      scheduleFromNewExpiry();
    }
  };

  const onStorage = (event: StorageEvent) => {
    if (
      event.storageArea === localStorage &&
      (event.key === EXPIRATION_KEY || event.key === null)
    ) {
      if (event.newValue === null) {
        controller.abort();
        controller = new AbortController();
      }
      if (expiryTime()) {
        scheduleFromNewExpiry();
      } else {
        window.clearTimeout(timer);
      }
    }
  };

  window.addEventListener('storage', onStorage);
  if (!expiryTime()) {
    // Mark the first refresh as due now so another tab can cancel it by clearing the expiry.
    localStorage.setItem(EXPIRATION_KEY, String(Math.floor(Date.now() / 1000)));
  }
  schedule(expiryTime() - Date.now() - refreshLeadMs);
  return () => {
    controller.abort();
    window.clearTimeout(timer);
    window.removeEventListener('storage', onStorage);
  };
};
