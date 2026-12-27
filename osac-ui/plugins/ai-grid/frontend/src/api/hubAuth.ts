// The BFF's challenge header cannot come from a relayed Perses response.
const isHubAuthChallenge = (response: Response) =>
  response.status === 401 && response.headers.get('X-AI-Grid-Hub-Auth') === 'required';

export const navigateIfHubAuthRequired = (response: Response, body: unknown): boolean => {
  if (
    !isHubAuthChallenge(response) ||
    !body ||
    typeof body !== 'object' ||
    !('code' in body) ||
    body.code !== 'HUB_AUTH_REQUIRED' ||
    !('authorizationUrl' in body) ||
    typeof body.authorizationUrl !== 'string'
  ) {
    return false;
  }
  const url = URL.parse(body.authorizationUrl);
  if (!url || url.protocol !== 'https:' || url.username || url.password || url.pathname !== '/oauth/authorize') {
    return false;
  }
  window.location.assign(url.href);
  return true;
};
