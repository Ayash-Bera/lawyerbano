'use strict';
const { readFileSync } = require('node:fs');
const vm = require('node:vm');
const config = JSON.parse(readFileSync(0, 'utf8'));
const source = readFileSync(__dirname + '/v1.cjs', 'utf8');
const runtime = { exports: {}, require, Buffer, URL, AbortController, Date, setTimeout, clearTimeout,
  fetch: async (url, options) => { process.stdout.write(JSON.stringify({ url, body: options.body, headers: options.headers })); return { status: 204, body: null }; },
};
vm.runInNewContext(source, runtime, { filename: 'v1.cjs' });
runtime.exports.onExecutePostChangePassword(config).catch(() => { process.stderr.write('fixture refused'); process.exitCode = 1; });
