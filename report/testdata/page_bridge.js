// page_bridge.js: runs the findings page's script under node against a fake
// HolyArrs page bridge. Usage: node page_bridge.js index.html
//
// The page is parsed into a small DOM (only what the script uses), the
// script runs in a vm context whose window.parent records postMessage calls,
// and each scenario answers those calls the way HolyArrs' bridge does
// ({id, status, body}). Prints "ALL OK" or the failures and exits 1.
"use strict";
const fs = require("fs");
const vm = require("vm");

const html = fs.readFileSync(process.argv[2], "utf8");

// ---- a tiny DOM ----
const VOID = new Set(["meta", "br", "img", "input", "link", "hr"]);
const RAW = new Set(["script", "style"]);
const ENT = { amp: "&", lt: "<", gt: ">", quot: '"', apos: "'" };
function decode(s) {
  return s.replace(/&(#\d+|#x[0-9a-f]+|amp|lt|gt|quot|apos);/gi, (m, e) => {
    e = e.toLowerCase();
    if (e[0] === "#") return String.fromCodePoint(e[1] === "x" ? parseInt(e.slice(2), 16) : parseInt(e.slice(1), 10));
    return ENT[e];
  });
}
class El {
  constructor(tag, attrs, parent) {
    this.tagName = tag;
    this.attrs = attrs;
    this.parentNode = parent;
    this.children = [];
    this.text = null;
    this.disabled = "disabled" in attrs;
    this._cls = new Set((attrs.class || "").split(/\s+/).filter(Boolean));
    const me = this;
    this.classList = { add: (c) => me._cls.add(c), remove: (c) => me._cls.delete(c), contains: (c) => me._cls.has(c) };
    this.dataset = {};
    for (const k in attrs) {
      if (k.startsWith("data-")) this.dataset[k.slice(5).replace(/-([a-z])/g, (m, c) => c.toUpperCase())] = attrs[k];
    }
  }
  get className() { return [...this._cls].join(" "); }
  set className(v) { this._cls = new Set(String(v).split(/\s+/).filter(Boolean)); }
  get textContent() {
    if (this.text !== null) return this.text;
    return this.children.map((c) => (typeof c === "string" ? c : c.textContent)).join("");
  }
  set textContent(v) { this.children = []; this.text = String(v); }
  matches(sel) {
    const m = /^([a-z0-9]+)?(?:\.([\w-]+))?(?:\[([\w-]+)\])?$/.exec(sel);
    if (!m) throw new Error("selector not supported by the test DOM: " + sel);
    if (m[1] && m[1] !== this.tagName) return false;
    if (m[2] && !this._cls.has(m[2])) return false;
    if (m[3] && !(m[3] in this.attrs)) return false;
    return true;
  }
  closest(sel) {
    for (let e = this; e instanceof El; e = e.parentNode) if (e.matches(sel)) return e;
    return null;
  }
  querySelectorAll(sel) {
    const out = [];
    const walk = (e) => { for (const c of e.children) if (c instanceof El) { if (c.matches(sel)) out.push(c); walk(c); } };
    walk(this);
    return out;
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}
function parse(src) {
  const root = new El("#root", {}, null);
  const scripts = [];
  let cur = root;
  let last = 0;
  const re = /<!--[\s\S]*?-->|<!doctype[^>]*>|<\/([a-z0-9]+)\s*>|<([a-z0-9]+)((?:\s+[a-z-]+(?:="[^"]*")?)*)\s*\/?>/gi;
  let m;
  while ((m = re.exec(src))) {
    if (m.index > last) cur.children.push(decode(src.slice(last, m.index)));
    last = re.lastIndex;
    if (m[1]) {
      const t = m[1].toLowerCase();
      if (cur.tagName !== t) throw new Error(`</${t}> closes <${cur.tagName}>`);
      cur = cur.parentNode;
      continue;
    }
    if (!m[2]) continue;
    const tag = m[2].toLowerCase();
    const attrs = {};
    (m[3] || "").replace(/([a-z-]+)(?:="([^"]*)")?/gi, (x, k, v) => { attrs[k.toLowerCase()] = v === undefined ? "" : decode(v); });
    const el = new El(tag, attrs, cur);
    cur.children.push(el);
    if (RAW.has(tag)) {
      const end = src.indexOf("</" + tag + ">", last);
      if (end < 0) throw new Error("unclosed <" + tag + ">");
      el.text = src.slice(last, end);
      if (tag === "script") scripts.push(el.text);
      last = end + tag.length + 3;
      re.lastIndex = last;
      continue;
    }
    if (!VOID.has(tag)) cur = el;
  }
  if (cur !== root) throw new Error("unclosed <" + cur.tagName + ">");
  return { root, scripts };
}

// ---- one fresh page with a fake parent ----
function load() {
  const { root, scripts } = parse(html);
  if (scripts.length !== 1) throw new Error("want 1 script, got " + scripts.length);
  const env = { now: 1_000_000, timers: [], posted: [], images: [], listeners: { window: {}, document: {} }, root };
  const parent = {
    postMessage(m, origin) {
      if (origin !== "*") throw new Error("postMessage target " + origin);
      env.posted.push(JSON.parse(JSON.stringify(m)));
    },
  };
  env.parent = parent;
  const on = (where) => (t, f) => { (env.listeners[where][t] = env.listeners[where][t] || []).push(f); };
  class Img { set src(v) { this._src = v; env.images.push(this); } get src() { return this._src; } }
  const ctx = {
    window: { parent, addEventListener: on("window") },
    document: { addEventListener: on("document"), querySelectorAll: (s) => root.querySelectorAll(s), querySelector: (s) => root.querySelector(s) },
    Image: Img,
    setTimeout: (f, ms) => { env.timers.push({ f, at: env.now + ms }); return env.timers.length; },
    clearTimeout: (id) => { if (env.timers[id - 1]) env.timers[id - 1].f = null; },
    Date: { now: () => env.now },
    Promise, Number, String, JSON, Object, Array, Math, parseInt, isFinite,
  };
  vm.createContext(ctx);
  vm.runInContext(scripts[0], ctx);
  env.click = (b) => { for (const f of env.listeners.document.click || []) f({ target: b }); };
  env.deliver = (data, source = parent) => { for (const f of env.listeners.window.message || []) f({ source, origin: "null", data }); };
  env.reply = (status, body, i = env.posted.length - 1) => env.deliver({ id: env.posted[i].id, status, body });
  env.advance = (ms) => {
    env.now += ms;
    for (const t of env.timers) if (t.f && t.at <= env.now) { const f = t.f; t.f = null; f(); }
  };
  env.cell = (album) => root.querySelectorAll("td").find((c) => c.matches("td.act") && c.dataset.album === String(album));
  env.btn = (album, act) => env.cell(album).querySelectorAll("button").find((b) => b.dataset.act === act);
  env.st = (album) => env.cell(album).querySelector(".st");
  env.row = (album) => env.cell(album).closest("tr");
  return env;
}
const flush = async () => { for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r)); };

// ---- scenarios ----
const failures = [];
let current = "";
function check(cond, msg) { if (!cond) failures.push(current + ": " + msg); }
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

const scenarios = {
  async "rescan: POST, job id shown, row marked"() {
    const p = load();
    const b = p.btn(1, "rescan");
    p.click(b);
    check(p.posted.length === 1, "one call");
    const m = p.posted[0];
    check(m.method === "POST" && m.path === "/api/v1/titles/42/rescan" && !("body" in m), "call " + JSON.stringify(m));
    check(typeof m.id === "string", "id is a string");
    check(b.disabled, "busy button disabled");
    p.reply(202, { job_id: 7 });
    await flush();
    check(/job 7/.test(p.st(1).textContent), "status " + p.st(1).textContent);
    check(b.disabled && b.classList.contains("done") && p.row(1).classList.contains("actioned"), "done marks");
  },
  async "search: choose false + album id, 409 and 429 shown, button back"() {
    const p = load();
    const b = p.btn(1, "search");
    p.click(b);
    p.click(b); // busy: ignored
    check(p.posted.length === 1, "busy button posted twice");
    const m = p.posted[0];
    check(m.method === "POST" && m.path === "/api/v1/titles/42/search" && same(m.body, { choose: false, album_id: 1 }), "call " + JSON.stringify(m));
    p.reply(409, { error: "No Source to search. Add one or turn one on in Settings > Sources." });
    await flush();
    check(p.st(1).textContent === "No Source to search. Add one or turn one on in Settings > Sources.", "409 text " + p.st(1).textContent);
    check(p.st(1).classList.contains("err") && !b.disabled, "error state");
    p.click(b);
    p.reply(429, null);
    await flush();
    check(/busy/.test(p.st(1).textContent), "429 text " + p.st(1).textContent);
    p.click(b);
    p.reply(202, { job_ids: [1] });
    await flush();
    check(/nothing is grabbed/.test(p.st(1).textContent) && b.disabled, "ok text " + p.st(1).textContent);
  },
  async "pressing: two presses, confirm expires, 403 shown, then PUT ok"() {
    const p = load();
    const b = p.btn(3, "pressing");
    const label = b.textContent;
    check(/Small Hours \(2025, XW, "Deluxe" <b>, 3 tracks\)/.test(label), "label " + label);
    p.click(b);
    check(p.posted.length === 0, "first press sent a call");
    check(/^Confirm/.test(b.textContent), "armed label " + b.textContent);
    p.advance(16000);
    check(b.textContent === label, "label restored after timeout: " + b.textContent);
    p.click(b);
    check(p.posted.length === 0, "re-armed press sent a call");
    p.click(b);
    check(p.posted.length === 1, "second press: one call");
    const m = p.posted[0];
    check(m.method === "PUT" && m.path === "/api/v1/albums/3" && same(m.body, { pressing_id: 19002 }), "call " + JSON.stringify(m));
    check(b.textContent === label, "label back while working");
    p.reply(403, null);
    await flush();
    check(/not allowed/.test(p.st(3).textContent) && !b.disabled, "403 " + p.st(3).textContent);
    p.click(b);
    p.click(b);
    p.reply(200, { id: 3 });
    await flush();
    check(/pressing chosen/.test(p.st(3).textContent) && b.disabled, "ok " + p.st(3).textContent);
  },
  async "turn down: looks up the grabbed release, confirm names it, POST with reason"() {
    const p = load();
    const b = p.btn(1, "turndown");
    p.click(b);
    const g = p.posted[0];
    check(g && g.method === "GET" && g.path === "/api/v1/titles/42/releases?album_id=1" && !("body" in g), "lookup " + JSON.stringify(g));
    p.reply(200, { releases: [{ id: 5, state: "refused", name: "bad" }, { id: 8, state: "chosen", name: "Lab.Lanterns-Small.Hours-WEB-FLAC" }, { id: 6, state: "chosen", name: "older" }], total: 3 });
    await flush();
    check(p.posted.length === 1, "turned down before confirm");
    check(b.textContent === "Confirm: turn down Lab.Lanterns-Small.Hours-WEB-FLAC", "armed " + b.textContent);
    p.click(b);
    const m = p.posted[1];
    check(m && m.method === "POST" && m.path === "/api/v1/releases/8/turn-down", "call " + JSON.stringify(m));
    check(m && m.body && m.body.reason === 'Music Checks: files: 01 - "x" <b>.flac: damaged frame after 4 s', "reason " + JSON.stringify(m && m.body));
    p.reply(200, { id: 8, state: "turned_down" });
    await flush();
    check(/turned down/.test(p.st(1).textContent) && b.disabled, "ok " + p.st(1).textContent);
  },
  async "turn down: no grabbed release, nothing sent"() {
    const p = load();
    const b = p.btn(1, "turndown");
    p.click(b);
    p.reply(200, { releases: [{ id: 5, state: "refused", name: "bad" }], total: 1 });
    await flush();
    check(p.posted.length === 1 && /no grabbed release/.test(p.st(1).textContent) && !b.disabled && !/^Confirm/.test(b.textContent), "state " + p.st(1).textContent);
    p.click(b);
    p.reply(500, { error: "boom" });
    await flush();
    check(p.st(1).textContent === "boom", "500 " + p.st(1).textContent);
  },
  async "re-check: image request to the plugin, no bridge call"() {
    const p = load();
    const b = p.btn(1, "recheck");
    p.click(b);
    check(p.posted.length === 0, "bridge used");
    check(p.images.length === 1 && /^recheck\/1\.svg\?/.test(p.images[0].src), "image " + (p.images[0] && p.images[0].src));
    p.images[0].onload();
    await flush();
    check(/re-check queued/.test(p.st(1).textContent) && b.disabled, "ok " + p.st(1).textContent);
    // HolyArrs sends Cross-Origin-Resource-Policy: same-origin and the
    // sandboxed frame has an opaque origin, so a queued Re-check still
    // fires onerror: say it was sent, neutrally, and don't offer a repeat.
    const b4 = p.btn(4, "recheck");
    p.click(b4);
    p.images[1].onerror();
    await flush();
    check(/re-check sent/.test(p.st(4).textContent) && /open this page again/.test(p.st(4).textContent), "sent " + p.st(4).textContent);
    check(!p.st(4).classList.contains("err") && b4.disabled, "sent state");
  },
  async "re-check: a stale page says open it again"() {
    const p = load();
    p.advance(10 * 60 * 1000);
    p.click(p.btn(1, "recheck"));
    await flush();
    check(p.images.length === 0 && /open it again/.test(p.st(1).textContent), "stale " + p.st(1).textContent);
  },
  async "foreign or malformed messages are ignored; no answer times out"() {
    const p = load();
    const b = p.btn(1, "rescan");
    p.click(b);
    const id = p.posted[0].id;
    p.deliver({ id, status: 200, body: {} }, { not: "the parent" });
    p.deliver({ id: "other", status: 200, body: {} });
    p.deliver(null);
    p.deliver("text");
    p.deliver({ id: 12, status: 200 });
    await flush();
    check(b.disabled && !p.row(1).classList.contains("actioned"), "acted on a foreign message");
    p.advance(31000);
    await flush();
    check(/no answer/.test(p.st(1).textContent) && !b.disabled, "timeout " + p.st(1).textContent);
    p.deliver({ id, status: 202, body: {} }); // late: ignored
    await flush();
    check(!p.row(1).classList.contains("actioned"), "late answer acted on");
  },
  async "a click outside the buttons does nothing"() {
    const p = load();
    p.click(p.cell(1));
    p.click(p.root);
    check(p.posted.length === 0 && p.images.length === 0, "something was sent");
  },
};

(async () => {
  for (const [name, fn] of Object.entries(scenarios)) {
    current = name;
    try { await fn(); } catch (e) { failures.push(name + ": threw " + (e && e.stack || e)); }
  }
  if (failures.length) {
    console.log(failures.join("\n"));
    process.exit(1);
  }
  console.log(Object.keys(scenarios).length + " scenarios\nALL OK");
})();
