'use strict';

// Browser-free test for internal/web/pharos-workbench.js, run under node by
// workbench_relay_test.go. Stubs the browser globals the relay touches, loads
// the real relay source, then drives its two seams:
//   - workbench-event -> toWire() -> ingest batch (field passthrough)
//   - SSE workbench-command -> exec channel -> reply POST (ops + queue + previous)
const fs = require('fs');
const assert = require('assert');

const src = fs.readFileSync(process.argv[2], 'utf8');

const listeners = {};
const learnerProblem = {
  label: "Learner's drill",
  concept: 'select',
  prompt: 'Keep me',
  test: { rows: [['x']] },
};

const el = {
  loadedProblem: learnerProblem,
  setProblemCalls: [],
  runGradedCalls: [],
  resetCalls: 0,
  getAttribute(name) {
    return name === 'namespace' ? 'lesson-1' : null;
  },
  addEventListener(type, fn) {
    listeners[type] = fn;
  },
  setProblem(p) {
    this.setProblemCalls.push(p);
    this.loadedProblem = p;
  },
  runGraded(sql, opts) {
    this.runGradedCalls.push({ sql, actor: opts && opts.actor });
    return Promise.resolve({
      outcome: { kind: 'ok', rowCount: 1 },
      verdict: { outcome: 'pass' },
    });
  },
  reset() {
    this.resetCalls++;
    return Promise.resolve();
  },
};

const ingestBodies = [];
const replyBodies = [];
let eventSource = null;

global.window = { __pharos: { workspace: 'ws1', workbenchToken: 'tok' } };
global.document = {
  querySelectorAll: (sel) => (sel === 'sql-workbench' ? [el] : []),
  querySelector: () => el,
  documentElement: {},
  addEventListener: (type, fn) => {
    listeners['doc:' + type] = fn;
  },
  visibilityState: 'visible',
};
global.MutationObserver = class {
  observe() {}
};
const dbStub = {
  transaction: () => ({
    objectStore: () => ({
      get: () => {
        const q = {};
        setTimeout(() => q.onsuccess && q.onsuccess({ target: { result: [] } }), 0);
        return q;
      },
      put() {},
    }),
  }),
};
global.indexedDB = {
  open: () => {
    const r = {};
    r.result = dbStub;
    setTimeout(() => r.onsuccess && r.onsuccess(), 0);
    return r;
  },
};
global.EventSource = class {
  constructor() {
    eventSource = this;
  }
  close() {}
};
global.fetch = (url, opts) => {
  const body = JSON.parse(opts.body);
  if (url.includes('workbench-replies')) replyBodies.push(body);
  else ingestBodies.push(body);
  return Promise.resolve({
    ok: true,
    json: () => Promise.resolve({ accepted: Array.isArray(body.events) ? body.events.length : 1, rejected: [] }),
  });
};

eval(src);

// ── Journal relay: toWire() field passthrough ───────────────────────
let seq = 0;
const base = () => ({ id: 'ev-' + ++seq, ts: 1700000000000 + seq, fixture: 'movies' });
const dispatch = (detail) => listeners['workbench-event']({ detail, currentTarget: el });

dispatch({ ...base(), type: 'query', sql: 'SELECT 1', ok: true, mode: 'check', actor: 'learner' });
dispatch({ ...base(), type: 'query', sql: 'SELECT 2', ok: true, mode: 'run' });
dispatch({ ...base(), type: 'query', sql: 'SELECT 3', ok: true });
dispatch({ ...base(), type: 'query', sql: 'SELECT 4', ok: true, mode: 'bogus' }); // dropped
dispatch({
  ...base(),
  type: 'step',
  outcome: 'pass',
  title: 'Books nobody reviewed',
  concept: 'left-join',
  actor: 'learner',
  queryId: 'query-1',
});
dispatch({ ...base(), type: 'step', outcome: 'miss', queryId: 42 }); // non-string ignored
dispatch({ ...base(), type: 'step', outcome: 'miss' });

document.visibilityState = 'hidden';
listeners['doc:visibilitychange']();

// ── Exec channel: setProblem previous + check op + queue advance ────
const sendCommand = (cmd) =>
  eventSource.onmessage({ data: JSON.stringify({ type: 'workbench-command', data: cmd }) });

sendCommand({ id: 'c1', op: 'setProblem', problem: { label: 'Candidate', test: { rows: [['a']] } } });
sendCommand({ id: 'c2', op: 'check', sql: 'SELECT 1' });
sendCommand({ id: 'c3', op: 'run', sql: 'SELECT 2' });

setTimeout(() => {
  try {
    assert.strictEqual(ingestBodies.length, 1, 'one ingest batch flushed');
    const events = ingestBodies[0].events;
    assert.strictEqual(events.length, 7, 'all events relayed');

    assert.strictEqual(events[0].type, 'query');
    assert.strictEqual(events[0].payload.sql, 'SELECT 1');
    assert.strictEqual(events[0].payload.mode, 'check');
    assert.strictEqual(events[0].payload.actor, 'learner');

    assert.strictEqual(events[1].payload.mode, 'run');
    assert.ok(!('mode' in events[2].payload), 'absent mode stays absent');
    assert.strictEqual(events[3].payload.sql, 'SELECT 4');
    assert.ok(!('mode' in events[3].payload), 'invalid mode is not relayed');

    assert.strictEqual(events[4].type, 'step');
    assert.strictEqual(events[4].payload.outcome, 'pass');
    assert.strictEqual(events[4].payload.queryId, 'query-1');
    assert.strictEqual(events[4].payload.title, 'Books nobody reviewed');
    assert.strictEqual(events[4].payload.concept, 'left-join');
    assert.strictEqual(events[4].payload.actor, 'learner');

    assert.strictEqual(events[5].payload.outcome, 'miss');
    assert.ok(!('queryId' in events[5].payload), 'non-string queryId is not relayed');
    assert.strictEqual(events[6].payload.outcome, 'miss');
    assert.ok(!('queryId' in events[6].payload));

    const replies = Object.fromEntries(replyBodies.map((r) => [r.id, r.reply]));
    assert.deepStrictEqual(replies.c1, {
      id: 'c1',
      ok: true,
      op: 'setProblem',
      previous: learnerProblem,
    });
    assert.strictEqual(replies.c2.ok, true, 'check reply ok');
    assert.strictEqual(replies.c2.op, 'check');
    assert.deepStrictEqual(replies.c2.verdict, { outcome: 'pass' });
    assert.strictEqual(replies.c3.ok, true, 'queue advanced to run after check');
    assert.strictEqual(replies.c3.op, 'run');

    assert.strictEqual(el.setProblemCalls.length, 1);
    assert.deepStrictEqual(el.runGradedCalls, [
      { sql: 'SELECT 1', actor: 'agent' },
      { sql: 'SELECT 2', actor: 'agent' },
    ]);
    console.log('pharos-workbench relay harness: ok');
  } catch (err) {
    console.error(err && err.stack ? err.stack : err);
    process.exit(1);
  }
  process.exit(0);
}, 80);
