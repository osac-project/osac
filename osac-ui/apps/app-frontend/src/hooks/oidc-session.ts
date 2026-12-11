export interface LoginInfo {
  username: string;
  roles: string[];
  groups: string[];
  tenantId: string;
}

export const exchangeCode = async (code: string, state: string): Promise<number> => {
  const resp = await fetch(`/api/login?state=${encodeURIComponent(state)}`, {
    method: 'POST',
    credentials: 'include',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ code }),
  });
  if (!resp.ok) {
    throw new Error((await resp.text()) || `Login failed (HTTP ${resp.status})`);
  }
  const { expiresIn } = (await resp.json()) as { expiresIn: number };
  return expiresIn;
};

export const fetchLoginInfo = async (): Promise<LoginInfo | null> => {
  const resp = await fetch('/api/login/info', { credentials: 'include' });
  if (resp.status === 401) {
    return null;
  }
  if (!resp.ok) {
    throw new Error(`Failed to get login info (HTTP ${resp.status})`);
  }
  return (await resp.json()) as LoginInfo;
};
