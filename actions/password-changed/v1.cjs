'use strict';
const { createHash, createHmac } = require('node:crypto');
const PATH = '/auth/events/password-changed';
const VERSION = 'password-changed.v1';
const DEPLOYMENT = 'password-changed-1';

function text(value, maximum) {
  return typeof value === 'string' && value.length > 0 && value.length <= maximum && /^[\x21-\x7e]+$/.test(value);
}
function identifier(value, maximum) {
  return text(value, maximum) && /^[A-Za-z0-9._-]+$/.test(value);
}
function address(value, pathname) {
  if (!text(value, 512)) throw new Error('password_event_invalid');
  const parsed = new URL(value);
  if (parsed.protocol !== 'https:' || !parsed.hostname || parsed.username || parsed.password || parsed.pathname !== pathname || parsed.search || parsed.hash || parsed.href !== value) throw new Error('password_event_invalid');
  return value;
}
function canonicalReset(value, now) {
  if (typeof value !== 'string' || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,3})?Z$/.test(value)) throw new Error('password_event_invalid');
  const parts = value.slice(0, -1).split('.');
  const canonical = parts[0] + '.' + (parts[1] || '').padEnd(3, '0') + 'Z';
  const parsed = new Date(canonical);
  if (!Number.isFinite(parsed.getTime()) || parsed.toISOString() !== canonical || parsed.getUTCFullYear() < 1970 || parsed.getTime() > now) throw new Error('password_event_invalid');
  return canonical;
}

exports.onExecutePostChangePassword = async (event) => {
  let endpoint, body, key, keyID, timestamp;
  try {
    const config = event.secrets;
    endpoint = address(config.PASSWORD_EVENT_ENDPOINT, PATH);
    const issuer = address(config.PASSWORD_EVENT_ISSUER, '/');
    if (!identifier(config.PASSWORD_EVENT_TENANT, 128) || !identifier(config.PASSWORD_EVENT_CONNECTION_ID, 128) ||
        event.tenant.id !== config.PASSWORD_EVENT_TENANT || event.connection.id !== config.PASSWORD_EVENT_CONNECTION_ID || event.connection.strategy !== 'auth0' ||
        !text(event.user.user_id, 255) || !event.user.user_id.startsWith('auth0|') || event.user.user_id.length <= 6 ||
        !identifier(config.PASSWORD_EVENT_KEY_ID, 64) || typeof config.PASSWORD_EVENT_KEY_HEX !== 'string' || !/^[a-f0-9]{64}$/.test(config.PASSWORD_EVENT_KEY_HEX)) throw new Error('password_event_invalid');
    const now = Date.now();
    body = JSON.stringify({ version: VERSION, kind: 'password_changed', tenant: config.PASSWORD_EVENT_TENANT, issuer,
      connection_id: config.PASSWORD_EVENT_CONNECTION_ID, strategy: 'auth0', subject: event.user.user_id,
      reset_at: canonicalReset(event.user.last_password_reset, now), deployment: DEPLOYMENT });
    if (Buffer.byteLength(body, 'utf8') > 4096) throw new Error('password_event_invalid');
    key = Buffer.from(config.PASSWORD_EVENT_KEY_HEX, 'hex'); keyID = config.PASSWORD_EVENT_KEY_ID;
    timestamp = String(Math.floor(now / 1000));
  } catch {
    throw new Error('password_event_invalid');
  }
  const digest = createHash('sha256').update(body, 'utf8').digest('hex');
  const signed = `lawyerbano.password-changed.hmac.v1\nPOST\n${PATH}\n${VERSION}\n${timestamp}\n${digest}\n`;
  const signature = createHmac('sha256', key).update(signed, 'utf8').digest('hex');
  key.fill(0);
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), 5000);
  try {
    const response = await fetch(endpoint, { method: 'POST', redirect: 'error', signal: controller.signal,
      headers: { 'Content-Type': 'application/json', 'X-LB-Password-Key-ID': keyID, 'X-LB-Password-Timestamp': timestamp, 'X-LB-Password-Signature': signature }, body });
    if (response.body) {
      const reader = response.body.getReader();
      let length = 0;
      try {
        for (;;) {
          const chunk = await reader.read();
          if (chunk.done) break;
          length += chunk.value.byteLength;
          if (length > 2048) {
            controller.abort();
            await reader.cancel();
            throw new Error('password_event_unavailable');
          }
        }
      } finally { reader.releaseLock(); }
    }
    if (response.status !== 204 || controller.signal.aborted) throw new Error('password_event_unavailable');
  } catch {
    throw new Error('password_event_unavailable');
  } finally {
    clearTimeout(timer);
  }
};
