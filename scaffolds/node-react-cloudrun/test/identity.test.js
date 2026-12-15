import express from 'express';
import request from 'supertest';
import { describe, expect, it } from 'vitest';
import { audienceFromRegion, identityMiddleware } from '../server/identity.js';

const ALICE = { 'x-goog-authenticated-user-email': 'accounts.google.com:alice@example.com' };

function appWith(options) {
  const app = express();
  app.use(identityMiddleware({ onAudienceError: () => {}, ...options }));
  app.get('/me', (req, res) => res.json(req.user));
  return app;
}

describe('identity on Cloud Run', () => {
  const env = { K_SERVICE: 'workbench-app' };
  const region = async () => 'projects/123456/regions/europe-west1';

  it('refuses the plain header without IAP_AUDIENCE', async () => {
    const app = appWith({ env, region, verify: async () => 'mallory@example.com' });
    expect((await request(app).get('/me').set(ALICE)).status).toBe(401);
  });

  it('verifies the JWT against its own audience, asking the metadata server once', async () => {
    const seen = [];
    let asked = 0;
    const app = appWith({
      env,
      region: async () => {
        asked += 1;
        return region();
      },
      verify: async (token, audience) => {
        seen.push(audience);
        return 'dana@example.com';
      },
    });
    for (let i = 0; i < 2; i += 1) {
      const res = await request(app).get('/me').set('x-goog-iap-jwt-assertion', 'token');
      expect(res.body.email).toBe('dana@example.com');
    }
    expect(seen).toEqual(Array(2).fill('/projects/123456/locations/europe-west1/services/workbench-app'));
    expect(asked).toBe(1);
  });

  it('prefers IAP_AUDIENCE when set', async () => {
    const seen = [];
    const app = appWith({
      env: { ...env, IAP_AUDIENCE: '/projects/9/locations/us-central1/services/other' },
      region: async () => {
        throw new Error('should not be asked');
      },
      verify: async (token, audience) => seen.push(audience) && 'x@example.com',
    });
    expect((await request(app).get('/me').set('x-goog-iap-jwt-assertion', 't')).status).toBe(200);
    expect(seen).toEqual(['/projects/9/locations/us-central1/services/other']);
  });

  it('fails closed when the audience is unknown', async () => {
    const app = appWith({
      env,
      region: async () => {
        throw new Error('no metadata server');
      },
      verify: async () => 'eve@example.com',
    });
    const res = await request(app).get('/me').set(ALICE).set('x-goog-iap-jwt-assertion', 'token');
    expect(res.status).toBe(401);
  });

  it('never accepts LOCAL_DEV_USER', async () => {
    const app = appWith({ env: { ...env, LOCAL_DEV_USER: 'dev@example.com' }, region });
    expect((await request(app).get('/me')).status).toBe(401);
  });
});

describe('audienceFromRegion', () => {
  it('builds the Cloud Run audience', () => {
    expect(audienceFromRegion('projects/1/regions/europe-west1', 'svc')).toBe(
      '/projects/1/locations/europe-west1/services/svc',
    );
  });

  it.each(['', 'projects/1/zones/x', 'projects//regions/x', 'a/b/c/d/e'])('refuses %j', (value) => {
    expect(() => audienceFromRegion(value, 'svc')).toThrow();
  });
});
