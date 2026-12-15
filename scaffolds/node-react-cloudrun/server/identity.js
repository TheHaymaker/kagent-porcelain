// Who is signed in, from Identity-Aware Proxy (see IAM.md).
//
// IAP adds `x-goog-authenticated-user-email` ("accounts.google.com:alice@example.com")
// and a signed `x-goog-iap-jwt-assertion`. On Cloud Run (K_SERVICE set) the JWT
// is always verified and the plain header ignored, because anything that can
// reach the service could send it. The audience is IAP_AUDIENCE when set,
// otherwise this service's own /projects/<number>/locations/<region>/services/<service>
// from the metadata server; with neither, every request gets 401 (fail closed).
// Off Cloud Run, for local runs and tests, the plain header and LOCAL_DEV_USER
// are accepted unless IAP_AUDIENCE is set.
import { OAuth2Client } from 'google-auth-library';

const oauth = new OAuth2Client();
const METADATA_REGION_URL = 'http://metadata.google.internal/computeMetadata/v1/instance/region';

export function parseEmailHeader(value) {
  if (!value) return undefined;
  const email = (value.includes(':') ? value.split(':').slice(1).join(':') : value).trim();
  return email.includes('@') ? email : undefined;
}

export async function verifyIapJwt(token, audience) {
  const { pubkeys } = await oauth.getIapPublicKeys();
  const ticket = await oauth.verifySignedJwtWithCertsAsync(token, pubkeys, audience, [
    'https://cloud.google.com/iap',
  ]);
  const email = ticket.getPayload()?.email;
  if (!email) throw new Error('IAP JWT has no email claim');
  return email;
}

// "projects/123456789/regions/europe-west1" (Cloud Run container contract).
export async function metadataRegion() {
  const res = await fetch(METADATA_REGION_URL, {
    headers: { 'Metadata-Flavor': 'Google' },
    signal: AbortSignal.timeout(2000),
  });
  if (!res.ok) throw new Error(`metadata server answered ${res.status}`);
  return (await res.text()).trim();
}

export function audienceFromRegion(region, service) {
  const parts = region.split('/');
  const ok = parts.length === 4 && parts[0] === 'projects' && parts[2] === 'regions';
  if (!ok || parts.some((p) => !p)) {
    throw new Error(`unexpected metadata region ${JSON.stringify(region)}`);
  }
  return `/projects/${parts[1]}/locations/${parts[3]}/services/${service}`;
}

function logAudienceError(err) {
  const message = `IAP audience unknown, refusing every request: set IAP_AUDIENCE (${err.message})`;
  console.error(JSON.stringify({ severity: 'ERROR', message }));
}

export function identityMiddleware({
  env = process.env,
  verify = verifyIapJwt,
  region = metadataRegion,
  onAudienceError = logAudienceError,
} = {}) {
  let derived;
  async function audience() {
    if (env.IAP_AUDIENCE) return env.IAP_AUDIENCE;
    if (!env.K_SERVICE) return undefined;
    derived ??= audienceFromRegion(await region(), env.K_SERVICE);
    return derived;
  }

  return async (req, res, next) => {
    let aud;
    try {
      aud = await audience();
    } catch (err) {
      onAudienceError(err);
      return res.status(401).json({ error: 'Sign-in could not be verified' });
    }
    try {
      if (aud) {
        const token = req.get('x-goog-iap-jwt-assertion');
        if (!token) return res.status(401).json({ error: 'Sign-in required' });
        req.user = { email: await verify(token, aud) };
        return next();
      }
      // Only reached off Cloud Run with no IAP_AUDIENCE: local runs.
      const email = parseEmailHeader(req.get('x-goog-authenticated-user-email'));
      if (email) {
        req.user = { email };
        return next();
      }
      if (env.LOCAL_DEV_USER) {
        req.user = { email: env.LOCAL_DEV_USER };
        return next();
      }
      return res.status(401).json({ error: 'Sign-in required' });
    } catch {
      return res.status(401).json({ error: 'Sign-in could not be verified' });
    }
  };
}
