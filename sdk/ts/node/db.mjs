// kario.db under Node.js (kario run, kario test): db.js, the file
// kario-jsrt runs, over a core of node:sqlite on a worker thread
// (dbworker.mjs), as kario-jsrt works on the database on a thread of its
// own (jsrt/src/db.c).
import fs from "node:fs";
import { fileURLToPath } from "node:url";
import vm from "node:vm";
import { Worker } from "node:worker_threads";

const dbJS = new URL("./db.js", import.meta.url);
const factory = vm.runInThisContext(fs.readFileSync(dbJS, "utf8"), { filename: fileURLToPath(dbJS) });

export const DB_FILE = "kario-db.sqlite";
const DB_LIMIT = 256 << 20;

/** limitOf is the app's limit in bytes (KARIO_JSRT_DB_LIMIT_KB, else 256 MB). */
export function limitOf(env) {
  const kb = Number.parseInt(env.KARIO_JSRT_DB_LIMIT_KB ?? "", 10);
  return kb > 0 ? kb * 1024 : DB_LIMIT;
}

/**
 * createDb is the database at file (the thread starts with the first
 * operation): api is the module's db; queued() the operations queued so
 * far, done(seq) whether the first seq are done, settled() a promise that
 * those queued so far are, busy() whether any is not; listen(fn) calls fn
 * after each one. close() (kario test, whose launches share the process)
 * closes the database once those queued are done, and refuses more.
 */
export function createDb(file, limit) {
  let worker;
  let queued = 0;
  let finished = 0;
  const pending = new Map();
  const waits = [];
  let listener;
  let closed = false;

  // The thread takes none of the process's options: kario test's --import
  // of test.mjs would run there too.
  function start() {
    worker = new Worker(new URL("./dbworker.mjs", import.meta.url), { workerData: { file, limit }, execArgv: [] });
    worker.unref();
    worker.on("message", ({ seq, ok, value, error }) => {
      const p = pending.get(seq);
      pending.delete(seq);
      if (!pending.size) worker.unref();
      finished = seq;
      // Rows cross the thread as plain objects; the engine's have no prototype.
      if (Array.isArray(value)) value = value.map(bare);
      else if (value && typeof value === "object" && p.op === "get") value = bare(value);
      if (ok) p.resolve(value);
      else p.reject(error);
      while (waits.length && waits[0].seq <= finished) waits.shift().resolve();
      listener?.();
    });
    worker.on("error", (e) => {
      for (const p of pending.values()) p.reject({ message: e?.message ?? String(e) });
      pending.clear();
      finished = queued;
      while (waits.length) waits.shift().resolve();
      worker = undefined;
    });
  }

  function queue(op, a, b) {
    if (!worker) start();
    const seq = ++queued;
    if (!pending.size) worker.ref();
    return new Promise((resolve, reject) => {
      pending.set(seq, { op, resolve, reject });
      worker.postMessage({ seq, op, a, b });
    });
  }

  const core = (op, a, b) => (closed ? Promise.reject({ message: "the app has ended" }) : queue(op, a, b));

  const settled = () => {
    const seq = queued;
    return finished >= seq ? Promise.resolve() : new Promise((resolve) => waits.push({ seq, resolve }));
  };

  return {
    api: factory(core, limit),
    queued: () => queued,
    done: (seq) => finished >= seq,
    settled,
    busy: () => pending.size > 0,
    listen(fn) {
      listener = fn;
    },
    close() {
      if (closed) return;
      closed = true;
      if (worker)
        queue("close")
          .catch(() => {})
          .then(() => worker?.terminate());
    },
  };
}

function bare(row) {
  const o = Object.create(null);
  for (const k of Object.keys(row)) o[k] = row[k];
  return o;
}

// noDb is createDb's for an app without a data directory: each call of
// its db says so, as on kario-jsrt.
export function noDb(limit) {
  const none = () => {
    throw new Error("db: the app has no data directory");
  };
  return {
    api: Object.freeze({ exec: none, run: none, all: none, get: none, prepare: none, transaction: none, size: none, limit }),
    queued: () => 0,
    done: () => true,
    settled: () => Promise.resolve(),
    listen() {},
  };
}
