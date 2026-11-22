const { test } = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const vm = require('node:vm');
const crypto = require('node:crypto');
const source = readFileSync(__dirname + '/v1.cjs', 'utf8');
const now = Date.parse('2026-11-22T12:00:00.000Z');
function event() {
  return {
    tenant: { id: 'tenant-test' }, connection: { id: 'con_test', strategy: 'auth0' },
    user: { user_id: 'auth0|user-test', last_password_reset: '2026-11-22T11:59:00.000Z', email: 'private@example.test' },
    secrets: { PASSWORD_EVENT_ENDPOINT: 'https://api.example/auth/events/password-changed', PASSWORD_EVENT_TENANT: 'tenant-test', PASSWORD_EVENT_ISSUER: 'https://identity.example/', PASSWORD_EVENT_CONNECTION_ID: 'con_test', PASSWORD_EVENT_KEY_ID: 'k1', PASSWORD_EVENT_KEY_HEX: Buffer.from('01234567890123456789012345678901').toString('hex') },
  };
}
function run(input = event(), respond = async () => ({ status: 204, body: null })) {
  const calls = [], timers = new Map();
  class FixedDate extends Date { static now() { return now; } }
  const context = { exports: {}, require: (name) => { assert.equal(name, 'node:crypto'); return crypto; }, Buffer, URL, AbortController, Date: FixedDate,
    setTimeout: (fn, ms) => { assert.equal(ms, 5000); timers.set(1, fn); return 1; }, clearTimeout: id => timers.delete(id),
    fetch: async (url, options) => { calls.push({ url, options }); return respond(url, options); },
  };
  vm.runInNewContext(source, context, { filename: 'v1.cjs' });
  return { promise: context.exports.onExecutePostChangePassword(input), calls, timers };
}
test('actual signer emits closed canonical event and one awaited request', async () => {
  const r = run(); await r.promise; assert.equal(r.calls.length, 1); assert.equal(r.timers.size, 0);
  const { url, options: o } = r.calls[0]; assert.equal(url, event().secrets.PASSWORD_EVENT_ENDPOINT);
  assert.equal(o.method, 'POST'); assert.equal(o.redirect, 'error'); assert.ok(o.signal);
  const body = JSON.parse(o.body); assert.equal(body.reset_at, event().user.last_password_reset);
  assert.deepEqual(Object.keys(body).sort(), ['connection_id','deployment','issuer','kind','reset_at','strategy','subject','tenant','version']);
  assert.equal(body.deployment, 'password-changed-1'); assert.equal(o.headers['Content-Type'], 'application/json');
  const sum = crypto.createHash('sha256').update(o.body).digest('hex');
  const text = `lawyerbano.password-changed.hmac.v1\nPOST\n/auth/events/password-changed\npassword-changed.v1\n${Math.floor(now / 1000)}\n${sum}\n`;
  assert.equal(o.headers['X-LB-Password-Signature'], crypto.createHmac('sha256', Buffer.from(event().secrets.PASSWORD_EVENT_KEY_HEX, 'hex')).update(text).digest('hex'));
  assert.ok(!o.body.includes('private@example')); assert.equal(o.headers.Authorization, undefined);
});
test('missing, malformed or foreign original evidence causes zero requests', async () => {
  const changes = [
    e => { delete e.user.last_password_reset; }, e => { delete e.user.user_id; },
    e => { e.user.last_password_reset = '2026-11-22T12:00:00.001Z'; },
    e => { e.user.last_password_reset = '2026-11-22T11:59:00.0001Z'; },
    e => { e.user.last_password_reset = '2026-02-30T11:59:00.000Z'; },
    e => { e.user.user_id = 'google-oauth2|user-test'; }, e => { e.user.user_id = 'auth0|'; },
    e => { e.tenant.id = 'other'; }, e => { e.connection.id = 'other'; }, e => { e.connection.strategy = 'google-oauth2'; },
    e => { e.secrets.PASSWORD_EVENT_ENDPOINT = 'http://api.example/auth/events/password-changed'; },
    e => { e.secrets.PASSWORD_EVENT_ENDPOINT += '?key=x'; },
    e => { e.secrets.PASSWORD_EVENT_ENDPOINT = 'https://api.example/auth/events/%70assword-changed'; },
    e => { e.secrets.PASSWORD_EVENT_ENDPOINT = 'https://user@api.example/auth/events/password-changed'; },
    e => { e.secrets.PASSWORD_EVENT_ISSUER = 'https://identity.example/authorize'; },
    e => { e.secrets.PASSWORD_EVENT_KEY_HEX = 'ff'; },
    e => { e.secrets.PASSWORD_EVENT_KEY_ID = 'key\nother'; },
  ];
  for (const change of changes) { const e = event(); change(e); const r = run(e); await assert.rejects(r.promise, /^Error: password_event_invalid$/); assert.equal(r.calls.length, 0); }
});
test('canonicalization preserves whole seconds without invented time or rounding', async () => {
  const e = event(); e.user.last_password_reset = '2026-11-22T11:59:00Z'; const r = run(e); await r.promise;
  assert.equal(JSON.parse(r.calls[0].options.body).reset_at, '2026-11-22T11:59:00.000Z');
});
test('response overflow cancels the stream and never retries', async () => {
  let cancelled = false;
  const r = run(event(), async () => ({ status: 204, body: { getReader: () => ({ read: async () => ({ done: false, value: new Uint8Array(2049) }), cancel: async () => { cancelled = true; }, releaseLock: () => {} }) } }));
  await assert.rejects(r.promise, /^Error: password_event_unavailable$/); assert.equal(r.calls.length, 1); assert.ok(cancelled); assert.equal(r.timers.size, 0);
});
test('response at exactly two KiB is accepted', async () => {
  let reads = 0;
  const r = run(event(), async () => ({ status: 204, body: { getReader: () => ({ read: async () => ++reads === 1 ? { done: false, value: new Uint8Array(2048) } : { done: true }, releaseLock: () => {} }) } }));
  await r.promise; assert.equal(r.calls.length, 1); assert.equal(reads, 2); assert.equal(r.timers.size, 0);
});
test('redirects, pending and server errors are never reported as confirmed', async () => {
  for (const status of [202, 200, 301, 302, 400, 503]) { const r = run(event(), async () => ({ status, body: null })); await assert.rejects(r.promise, /^Error: password_event_unavailable$/); assert.equal(r.calls.length, 1); }
});
test('transport cancellation is bounded and does not retry or leak provider errors', async () => {
  const r = run(event(), async (_, o) => new Promise((resolve, reject) => o.signal.addEventListener('abort', () => reject(new Error('private provider error')))));
  r.timers.get(1)(); await assert.rejects(r.promise, /^Error: password_event_unavailable$/); assert.equal(r.calls.length, 1); assert.equal(r.timers.size, 0);
});
test('timeout also covers stalled response consumption', async () => {
  const r = run(event(), async (_, o) => ({ status: 204, body: { getReader: () => ({ read: async () => new Promise((resolve,reject) => o.signal.addEventListener('abort', () => reject(new Error('stalled')))), cancel: async () => {}, releaseLock: () => {} }) } }));
  await new Promise(resolve => setImmediate(resolve)); r.timers.get(1)(); await assert.rejects(r.promise, /^Error: password_event_unavailable$/);
  assert.equal(r.calls.length, 1); assert.equal(r.timers.size, 0);
});
