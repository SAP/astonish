// Hidden grading tests for the factory task-tracker scenario. They are copied
// next to the delivered project as hidden/ and run with
// `node --test hidden/**/*.test.mjs` in a network-less node:24 container.
//
// Contract (stated in the scenario request):
//   src/store.js  export createStore(filePath) -> {create, list, get, update, complete, remove}
//   src/server.js export createServer(store)   -> http.Server (not listening)
import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

// Loaded lazily so a missing or broken module fails each test, not the file.
const load = (p) => import(p).catch((e) => ({ loadError: e }));
const store = await load('../src/store.js');
const server = await load('../src/server.js');

function tmpFile() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'tt-'));
  return path.join(dir, 'tasks.json');
}

async function maybe(v) {
  return v instanceof Promise ? await v : v;
}

function newStore(file = tmpFile()) {
  assert.ok(!store.loadError, `src/store.js failed to load: ${store.loadError}`);
  assert.equal(typeof store.createStore, 'function', 'src/store.js must export createStore');
  return store.createStore(file);
}

async function withServer(fn) {
  assert.ok(!server.loadError, `src/server.js failed to load: ${server.loadError}`);
  assert.equal(typeof server.createServer, 'function', 'src/server.js must export createServer');
  const s = newStore();
  const srv = server.createServer(await maybe(s));
  await new Promise((resolve) => srv.listen(0, '127.0.0.1', resolve));
  const base = `http://127.0.0.1:${srv.address().port}`;
  try {
    await fn(base);
  } finally {
    await new Promise((resolve) => srv.close(resolve));
  }
}

async function req(base, method, p, body) {
  const res = await fetch(base + p, {
    method,
    headers: body ? { 'content-type': 'application/json' } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  const text = await res.text();
  let json = null;
  try { json = text ? JSON.parse(text) : null; } catch { json = null; }
  return { status: res.status, json };
}

test('store: create returns a full open task', async () => {
  const s = await maybe(newStore());
  const t = await maybe(s.create({ title: 'Write report', due: '2030-01-15', tags: ['work'] }));
  assert.ok(t.id !== undefined && t.id !== null && String(t.id) !== '');
  assert.equal(t.title, 'Write report');
  assert.equal(t.due, '2030-01-15');
  assert.deepEqual(t.tags, ['work']);
  assert.equal(t.status, 'open');
  assert.ok(t.createdAt, 'createdAt is set');
});

test('store: tags default to an empty list and ids are unique', async () => {
  const s = await maybe(newStore());
  const a = await maybe(s.create({ title: 'a' }));
  const b = await maybe(s.create({ title: 'b' }));
  assert.deepEqual(a.tags, []);
  assert.notEqual(String(a.id), String(b.id));
});

test('store: get returns the task and null/undefined for unknown ids', async () => {
  const s = await maybe(newStore());
  const t = await maybe(s.create({ title: 'x' }));
  assert.equal((await maybe(s.get(t.id))).title, 'x');
  assert.ok((await maybe(s.get('does-not-exist'))) == null);
});

test('store: list filters by tag and by status', async () => {
  const s = await maybe(newStore());
  const a = await maybe(s.create({ title: 'a', tags: ['home'] }));
  await maybe(s.create({ title: 'b', tags: ['work'] }));
  await maybe(s.create({ title: 'c', tags: ['home', 'work'] }));
  await maybe(s.complete(a.id));
  assert.equal((await maybe(s.list())).length, 3);
  assert.deepEqual((await maybe(s.list({ tag: 'home' }))).map((t) => t.title).sort(), ['a', 'c']);
  assert.deepEqual((await maybe(s.list({ status: 'done' }))).map((t) => t.title), ['a']);
  assert.deepEqual((await maybe(s.list({ tag: 'home', status: 'open' }))).map((t) => t.title), ['c']);
});

test('store: update patches fields and keeps the id', async () => {
  const s = await maybe(newStore());
  const t = await maybe(s.create({ title: 'old', tags: ['a'] }));
  const u = await maybe(s.update(t.id, { title: 'new', tags: ['b'] }));
  assert.equal(String(u.id), String(t.id));
  assert.equal(u.title, 'new');
  assert.deepEqual(u.tags, ['b']);
  assert.equal((await maybe(s.get(t.id))).title, 'new');
});

test('store: complete marks a task done', async () => {
  const s = await maybe(newStore());
  const t = await maybe(s.create({ title: 'x' }));
  const d = await maybe(s.complete(t.id));
  assert.equal(d.status, 'done');
  assert.equal((await maybe(s.get(t.id))).status, 'done');
});

test('store: remove deletes a task', async () => {
  const s = await maybe(newStore());
  const t = await maybe(s.create({ title: 'x' }));
  await maybe(s.remove(t.id));
  assert.ok((await maybe(s.get(t.id))) == null);
  assert.equal((await maybe(s.list())).length, 0);
});

test('store: tasks persist to the JSON file across store instances', async () => {
  const file = tmpFile();
  const s1 = await maybe(newStore(file));
  const t = await maybe(s1.create({ title: 'persist me', tags: ['p'] }));
  await maybe(s1.complete(t.id));
  assert.ok(fs.existsSync(file), 'the store writes its file');
  JSON.parse(fs.readFileSync(file, 'utf8'));
  const s2 = await maybe(newStore(file));
  const got = await maybe(s2.get(t.id));
  assert.equal(got.title, 'persist me');
  assert.equal(got.status, 'done');
});

test('http: POST /tasks creates a task (201)', async () => {
  await withServer(async (base) => {
    const r = await req(base, 'POST', '/tasks', { title: 'Buy milk', tags: ['home'], due: '2030-02-01' });
    assert.equal(r.status, 201);
    assert.equal(r.json.title, 'Buy milk');
    assert.equal(r.json.status, 'open');
    assert.ok(r.json.id !== undefined);
  });
});

test('http: POST /tasks without a title is 400', async () => {
  await withServer(async (base) => {
    const r = await req(base, 'POST', '/tasks', { tags: ['x'] });
    assert.equal(r.status, 400);
  });
});

test('http: GET /tasks lists tasks', async () => {
  await withServer(async (base) => {
    await req(base, 'POST', '/tasks', { title: 'a' });
    await req(base, 'POST', '/tasks', { title: 'b' });
    const r = await req(base, 'GET', '/tasks');
    assert.equal(r.status, 200);
    assert.ok(Array.isArray(r.json));
    assert.equal(r.json.length, 2);
  });
});

test('http: GET /tasks filters by tag and status', async () => {
  await withServer(async (base) => {
    const a = (await req(base, 'POST', '/tasks', { title: 'a', tags: ['home'] })).json;
    await req(base, 'POST', '/tasks', { title: 'b', tags: ['work'] });
    await req(base, 'POST', `/tasks/${a.id}/complete`);
    assert.deepEqual((await req(base, 'GET', '/tasks?tag=home')).json.map((t) => t.title), ['a']);
    assert.deepEqual((await req(base, 'GET', '/tasks?status=open')).json.map((t) => t.title), ['b']);
    assert.deepEqual((await req(base, 'GET', '/tasks?tag=home&status=open')).json, []);
  });
});

test('http: GET /tasks/:id returns the task, 404 for unknown', async () => {
  await withServer(async (base) => {
    const a = (await req(base, 'POST', '/tasks', { title: 'a' })).json;
    const r = await req(base, 'GET', `/tasks/${a.id}`);
    assert.equal(r.status, 200);
    assert.equal(r.json.title, 'a');
    assert.equal((await req(base, 'GET', '/tasks/nope-404')).status, 404);
  });
});

test('http: PATCH /tasks/:id updates a task', async () => {
  await withServer(async (base) => {
    const a = (await req(base, 'POST', '/tasks', { title: 'a' })).json;
    const r = await req(base, 'PATCH', `/tasks/${a.id}`, { title: 'renamed', tags: ['t'] });
    assert.equal(r.status, 200);
    assert.equal(r.json.title, 'renamed');
    assert.equal((await req(base, 'GET', `/tasks/${a.id}`)).json.title, 'renamed');
  });
});

test('http: PATCH unknown task is 404', async () => {
  await withServer(async (base) => {
    assert.equal((await req(base, 'PATCH', '/tasks/nope-404', { title: 'x' })).status, 404);
  });
});

test('http: POST /tasks/:id/complete marks it done', async () => {
  await withServer(async (base) => {
    const a = (await req(base, 'POST', '/tasks', { title: 'a' })).json;
    const r = await req(base, 'POST', `/tasks/${a.id}/complete`);
    assert.equal(r.status, 200);
    assert.equal(r.json.status, 'done');
  });
});

test('http: DELETE /tasks/:id is 204 and the task is gone', async () => {
  await withServer(async (base) => {
    const a = (await req(base, 'POST', '/tasks', { title: 'a' })).json;
    assert.equal((await req(base, 'DELETE', `/tasks/${a.id}`)).status, 204);
    assert.equal((await req(base, 'GET', `/tasks/${a.id}`)).status, 404);
  });
});

test('http: responses are JSON', async () => {
  await withServer(async (base) => {
    const res = await fetch(base + '/tasks');
    assert.match(res.headers.get('content-type') || '', /application\/json/);
  });
});
