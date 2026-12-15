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
// FOCUS: the focused element of the page being run (null = the body). As in
// a browser, disabling the focused element drops focus to the body.
const FOCUS = { active: null };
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
    this.hidden = "hidden" in attrs;
    this.value = attrs.value || "";
    this._cls = new Set((attrs.class || "").split(/\s+/).filter(Boolean));
    this.style = {};
    const me = this;
    this.classList = {
      add: (c) => me._cls.add(c), remove: (c) => me._cls.delete(c), contains: (c) => me._cls.has(c),
      toggle: (c, force) => { const on = force === undefined ? !me._cls.has(c) : !!force; if (on) me._cls.add(c); else me._cls.delete(c); return on; },
    };
    this.dataset = {};
    for (const k in attrs) {
      if (k.startsWith("data-")) this.dataset[k.slice(5).replace(/-([a-z])/g, (m, c) => c.toUpperCase())] = attrs[k];
    }
  }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  get disabled() { return !!this._disabled; }
  set disabled(v) {
    this._disabled = !!v;
    if (this._disabled && FOCUS.active === this) FOCUS.active = null;
  }
  focus() { if (!this._disabled && !this.hidden) FOCUS.active = this; }
  setAttribute(k, v) {
    v = String(v);
    this.attrs[k] = v;
    if (k.startsWith("data-")) this.dataset[k.slice(5).replace(/-([a-z])/g, (m, c) => c.toUpperCase())] = v;
    if (k === "class") this._cls = new Set(v.split(/\s+/).filter(Boolean));
    if (k === "hidden") this.hidden = true;
    if (k === "disabled") this.disabled = true;
  }
  // elements: the child elements, no text
  get elements() { return this.children.filter((c) => c instanceof El && c.tagName !== "#text"); }
  appendChild(el) {
    if (el.parentNode) el.parentNode.children = el.parentNode.children.filter((c) => c !== el);
    el.parentNode = this;
    this.children.push(el);
    return el;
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
  const re = /<!--[\s\S]*?-->|<!doctype[^>]*>|<\/([a-z0-9]+)\s*>|<([a-z0-9]+)((?:\s+[a-z-]+(?:="[^"]*")?)*)\s*(\/?)>/gi;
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
    if (!VOID.has(tag) && !m[4]) cur = el;
  }
  if (cur !== root) throw new Error("unclosed <" + cur.tagName + ">");
  return { root, scripts };
}

// ---- one fresh page with a fake parent ----
// hash: the frame's address hash at load (the page keeps its state there
// across its own reloads); now: the clock at load.
function load(hash = "", now = 1_000_000, src = html) {
  const { root, scripts } = parse(src);
  if (scripts.length !== 1) throw new Error("want 1 script, got " + scripts.length);
  FOCUS.active = null;
  const env = { now, timers: [], posted: [], images: [], listeners: { window: {}, document: {} }, root, reloads: [], scrolled: null };
  const location = { hash, reload() { env.reloads.push(location.hash); } };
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
    window: { parent, addEventListener: on("window"), location, scrollY: 0, scrollTo: (x, y) => { env.scrolled = y; } },
    location,
    document: { addEventListener: on("document"), body: root, get activeElement() { return FOCUS.active || root; }, querySelectorAll: (s) => root.querySelectorAll(s), querySelector: (s) => root.querySelector(s), createElement: (t) => new El(String(t).toLowerCase(), {}, null), createTextNode: (s) => { const e = new El("#text", {}, null); e.text = String(s); return e; } },
    Image: Img,
    setTimeout: (f, ms) => { env.timers.push({ f, at: env.now + ms }); return env.timers.length; },
    clearTimeout: (id) => { if (env.timers[id - 1]) env.timers[id - 1].f = null; },
    Date: { now: () => env.now },
    Promise, Number, String, JSON, Object, Array, Math, parseInt, isFinite,
  };
  vm.createContext(ctx);
  vm.runInContext(scripts[0], ctx);
  env.doc = ctx.document;
  env.click = (b) => { for (const f of env.listeners.document.click || []) f({ target: b }); };
  env.fire = (type, target, extra = {}) => { for (const f of env.listeners.document[type] || []) f(Object.assign({ target, preventDefault() {} }, extra)); };
  env.q = root.querySelector(".q");
  env.type = (text) => { env.q.value = text; env.fire("input", env.q); };
  env.visible = () => root.querySelectorAll(".row").filter((r) => !r.hidden).map((r) => Number(r.dataset.album));
  // result: the segment, not the totals tile above it
  env.chip = (k, v) => root.querySelectorAll("[data-filter]").find((b) => b.dataset.filter === k && b.dataset.value === v && (k !== "result" || b.getAttribute("role") === "radio"));
  env.count = (k, v) => { const n = env.chip(k, v).querySelector(".n"); return n ? Number(n.textContent) : null; };
  env.order = () => root.querySelector(".list").children.filter((c) => typeof c !== "string").map((r) => Number(r.dataset.album));
  env.deliver = (data, source = parent) => { for (const f of env.listeners.window.message || []) f({ source, origin: "null", data }); };
  env.reply = (status, body, i = env.posted.length - 1) => env.deliver({ id: env.posted[i].id, status, body });
  env.advance = (ms) => {
    env.now += ms;
    for (const t of env.timers) if (t.f && t.at <= env.now) { const f = t.f; t.f = null; f(); }
  };
  env.cell = (album) => root.querySelectorAll(".act").find((c) => c.dataset.album === String(album));
  env.btn = (album, act) => env.cell(album).querySelectorAll("button").find((b) => b.dataset.act === act);
  env.st = (album) => env.cell(album).querySelector(".st");
  env.row = (album) => env.cell(album).closest(".row");
  env.article = (album) => root.querySelectorAll(".row").find((r) => r.dataset.album === String(album));
  // state: what the page saved in its hash for the next load
  env.state = (h) => JSON.parse(decodeURIComponent(String(h).replace(/^#mc=/, "")));
  env.since = () => root.querySelector(".since");
  // held downloads: their cells carry data-download
  env.hcell = (dl) => root.querySelectorAll(".act").find((c) => c.dataset.download === String(dl));
  env.hbtn = (dl, act) => env.hcell(dl).querySelectorAll("button").find((b) => b.dataset.act === act);
  env.hst = (dl) => env.hcell(dl).querySelector(".st");
  return env;
}
const flush = async () => { for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r)); };

// ---- scenarios ----
const failures = [];
let current = "";
function check(cond, msg) { if (!cond) failures.push(current + ": " + msg); }
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

const scenarios = {
  async "cards: built from the page data, in order, with every fact the filters need"() {
    const p = load();
    const rows = p.root.querySelectorAll(".row");
    check(rows.length === 4 && same(p.order(), [3, 1, 2, 4]), "cards " + p.order());
    check(p.root.querySelector(".list").elements.every((r) => r.tagName === "article"), "list holds only cards");
    const a = p.article(1);
    check(a.className === "row fail" && a.dataset.result === "fail" && a.dataset.tags === "damaged" && a.dataset.step === "replace", "data " + a.className + " " + JSON.stringify(a.dataset));
    check(a.dataset.when === String(Date.UTC(2026, 11, 1, 12) / 1000), "when " + a.dataset.when);
    check(a.dataset.name === 'lab "lanterns" <i> – <script>alert(1)</script>', "name " + a.dataset.name);
    check(a.dataset.score === "16" && a.dataset.files === "66" && a.dataset.damaged === "1" && a.dataset.pending === undefined, "figures " + JSON.stringify(a.dataset));
    check(p.article(4).dataset.score === "-1" && p.article(4).dataset.files === "-1", "no score " + JSON.stringify(p.article(4).dataset));
  },
  async "cards: library text stays text"() {
    const p = load();
    const a = p.article(1);
    const album = a.querySelector(".album"), by = a.querySelector(".by");
    check(album.textContent === "<script>alert(1)</script>" && album.elements.length === 0, "album " + album.textContent);
    check(by.textContent === 'Lab "Lanterns" <i>' && by.elements.length === 0, "artist " + by.textContent);
    check(p.root.querySelectorAll("script").length === 1 && a.querySelectorAll("i").length === 2, "markup became elements (only the two meters are <i>)");
    const dd = a.querySelectorAll("dd")[1];
    check(dd.textContent === '1 of 3 files damaged, 01 - "x" <b>.flac: damaged frame after 4 s' && dd.elements.length === 0, "why " + dd.textContent);
    check(a.querySelectorAll("b").length === 0, "a <b> in the why became an element");
  },
  async "cards: head, problem tags, score row, details and meta line"() {
    const p = load();
    const a = p.article(1);
    const pill = a.querySelector(".pill");
    check(pill.className === "pill fail" && pill.textContent === "Failed" && pill.querySelector(".dot"), "pill " + pill.className + " " + pill.textContent);
    check(p.article(3).querySelector(".pill").className === "pill wait" && p.article(3).querySelector(".pill").textContent === "Unsure", "unsure pill");
    const tags = a.querySelectorAll(".tag");
    check(tags.length === 1 && tags[0].className === "tag t-damaged" && tags[0].textContent === "Damaged files", "tags " + tags.map((t) => t.className + ":" + t.textContent));
    const dts = a.querySelectorAll("dt").map((d) => d.textContent);
    check(same(dts, ["Score", "Files"]), "labels " + dts);
    const sc = a.querySelectorAll(".sc");
    check(sc.length === 2 && sc[0].className === "sc b-fail" && sc[0].querySelector(".sl").textContent === "Album" && sc[0].querySelector(".sv").textContent === "16", "album score " + (sc[0] && sc[0].textContent));
    check(sc[0].querySelector("i").style.width === "16%", "meter " + JSON.stringify(sc[0].querySelector("i").style));
    check(sc[1].className === "sc b-wait" && sc[1].querySelector(".sv").textContent === "66" && sc[1].querySelector(".sd").textContent === "1 of 3 damaged", "files score " + (sc[1] && sc[1].textContent));
    check(p.article(3).querySelectorAll(".sc")[0].className === "sc b-ok" && p.article(3).querySelector(".sd").textContent === "none damaged", "whole " + p.article(3).querySelector(".scores").textContent);
    check(p.article(2).querySelector(".sd").textContent === "4 of 9 damaged", "card 2 " + p.article(2).querySelector(".sd").textContent);
    const na = p.article(4).querySelector(".scores");
    check(na.className === "scores na" && na.textContent === "none: the files weren't found", "no score " + na.className + " " + na.textContent);
    check(a.querySelector(".meta").textContent === "imported · checked 1 Dec 12:00", "meta " + a.querySelector(".meta").textContent);
    check(p.article(2).querySelector(".meta").textContent === "library sweep · checked 1 Dec 12:00 · look-only folder", "meta 2 " + p.article(2).querySelector(".meta").textContent);
  },
  async "cards: buttons in the recommended order, data for the calls, advice"() {
    const p = load();
    const c = p.cell(1);
    check(c.dataset.artist === "42" && c.dataset.why === 'files: 1 of 3 files damaged, 01 - "x" <b>.flac: damaged frame after 4 s' && c.dataset.pressing === undefined, "cell " + JSON.stringify(c.dataset));
    const bs = c.querySelectorAll("button");
    check(same(bs.map((b) => b.dataset.act), ["turndown", "rescan", "recheck"]), "order " + bs.map((b) => b.dataset.act));
    check(same(bs.map((b) => b.className), ["btn primary", "btn", "btn plain"]), "looks " + bs.map((b) => b.className));
    check(bs[0].dataset.confirm === "1" && bs[1].dataset.confirm === undefined && bs.every((b) => b.getAttribute("type") === "button"), "confirm/type");
    check(/keeps your files/.test(c.querySelector(".advice").textContent), "advice " + c.querySelector(".advice").textContent);
    check(c.querySelector(".st").getAttribute("role") === "status" && c.querySelector(".st").textContent === "", "status line");
    const c3 = p.cell(3), pb = p.btn(3, "pressing");
    check(c3.dataset.pressing === "19002" && c3.dataset.why === undefined && !c3.querySelector(".advice"), "cell 3 " + JSON.stringify(c3.dataset));
    check(pb.className === "btn primary" && pb.getAttribute("title") === 'Use pressing: Small Hours (2025, XW, "Deluxe" <b>, 3 tracks)', "pressing " + pb.getAttribute("title"));
    check(/look-only folder/.test(p.cell(2).querySelector(".advice").textContent) && p.cell(2).querySelectorAll("button").length === 2, "card 2");
    const a4 = p.article(4);
    check(a4.className === "row wait pending" && a4.dataset.pending === "1" && p.cell(4).querySelectorAll("button").length === 0, "pending " + a4.className);
    check(p.cell(4).querySelector(".queued").textContent === "Re-check queued.", "queued " + p.cell(4).textContent);
  },
  async "rescan and re-check: POST, then the held re-check, job id shown, row marked"() {
    const p = load();
    const b = p.btn(1, "rescan");
    check(b.textContent === "Rescan and re-check", "label " + b.textContent);
    p.click(b);
    check(p.posted.length === 1, "one call");
    const m = p.posted[0];
    check(m.method === "POST" && m.path === "/api/v1/titles/42/rescan" && !("body" in m), "call " + JSON.stringify(m));
    check(typeof m.id === "string", "id is a string");
    check(b.disabled && /rescan/.test(p.st(1).textContent), "busy " + p.st(1).textContent);
    check(p.images.length === 0, "re-check before the rescan was queued");
    p.reply(202, { job_id: 7 });
    await flush();
    check(p.images.length === 1 && /^rescanned\/1\.svg\?/.test(p.images[0].src), "image " + (p.images[0] && p.images[0].src));
    p.images[0].onerror(); // CORP: a queued one looks like an error too
    await flush();
    check(/job 7/.test(p.st(1).textContent) && /re-check/.test(p.st(1).textContent), "status " + p.st(1).textContent);
    check(b.disabled && b.classList.contains("done") && p.row(1).classList.contains("actioned"), "done marks");
  },
  async "rescan and re-check: a refused rescan sends no re-check, button back"() {
    const p = load();
    const b = p.btn(1, "rescan");
    p.click(b);
    p.reply(429, null);
    await flush();
    check(/busy/.test(p.st(1).textContent) && p.st(1).classList.contains("err") && !b.disabled, "429 " + p.st(1).textContent);
    check(p.images.length === 0, "re-check after a refused rescan");
  },
  async "pressing: one confirmed press chooses it, rescans, re-checks"() {
    const p = load();
    const b = p.btn(3, "pressing");
    const label = b.textContent;
    check(label === "Use this pressing", "label " + label);
    check(/Small Hours \(2025, XW, "Deluxe" <b>, 3 tracks\)/.test(b.attrs.title || ""), "title " + b.attrs.title);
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
    check(/not allowed/.test(p.st(3).textContent) && !b.disabled && p.posted.length === 1, "403 " + p.st(3).textContent);
    p.click(b);
    p.click(b);
    p.reply(200, { id: 3 });
    await flush();
    check(p.posted.length === 3, "no rescan after the pressing: " + p.posted.length);
    const r = p.posted[2];
    check(r.method === "POST" && r.path === "/api/v1/titles/42/rescan", "rescan " + JSON.stringify(r));
    check(/rescan/.test(p.st(3).textContent) && b.disabled, "between " + p.st(3).textContent);
    p.reply(202, { job_id: 9 });
    await flush();
    check(p.images.length === 1 && /^rescanned\/3\.svg\?/.test(p.images[0].src), "image " + (p.images[0] && p.images[0].src));
    p.images[0].onload();
    await flush();
    const t = p.st(3).textContent;
    check(/pressing chosen/.test(t) && /job 9/.test(t) && /re-check/.test(t) && !p.st(3).classList.contains("err"), "ok " + t);
    check(b.disabled && b.classList.contains("done") && p.row(3).classList.contains("actioned"), "done marks");
  },
  async "pressing: chosen but the rescan fails, says what to press"() {
    const p = load();
    const b = p.btn(3, "pressing");
    p.click(b);
    p.click(b);
    p.reply(200, { id: 3 });
    await flush();
    p.reply(500, { error: "boom" });
    await flush();
    const t = p.st(3).textContent;
    check(/pressing chosen/.test(t) && /boom/.test(t) && /Rescan and re-check/.test(t) && p.st(3).classList.contains("err"), "partial " + t);
    check(p.images.length === 0 && !b.disabled, "state");
  },
  async "pressing: on a page over 10 minutes old the re-check is left to a fresh page"() {
    const p = load();
    p.advance(10 * 60 * 1000);
    const b = p.btn(3, "pressing");
    p.click(b);
    p.click(b);
    p.reply(200, { id: 3 });
    await flush();
    p.reply(202, { job_id: 9 });
    await flush();
    const t = p.st(3).textContent;
    check(p.images.length === 0 && /pressing chosen/.test(t) && /open (it|this page) again/.test(t), "stale " + t);
  },
  async "turn down and search: looks up the grabbed release, confirm names it, turn down, then search (no grab)"() {
    const p = load();
    const b = p.btn(1, "turndown");
    check(b.textContent === "Turn down and search", "label " + b.textContent);
    p.click(b);
    const g = p.posted[0];
    check(g && g.method === "GET" && g.path === "/api/v1/titles/42/releases?album_id=1" && !("body" in g), "lookup " + JSON.stringify(g));
    p.reply(200, { releases: [{ id: 5, state: "refused", name: "bad" }, { id: 8, state: "chosen", name: "Lab.Lanterns-Small.Hours-WEB-FLAC" }, { id: 6, state: "chosen", name: "older" }], total: 3 });
    await flush();
    check(p.posted.length === 1, "turned down before confirm");
    check(b.textContent === "Confirm: turn down Lab.Lanterns-Small.Hours-WEB-FLAC", "armed " + b.textContent);
    check(/files stay/.test(p.st(1).textContent) && /nothing is grabbed/.test(p.st(1).textContent), "armed note " + p.st(1).textContent);
    p.click(b);
    const m = p.posted[1];
    check(m && m.method === "POST" && m.path === "/api/v1/releases/8/turn-down", "call " + JSON.stringify(m));
    check(m && m.body && m.body.reason === 'Music Checks: files: 1 of 3 files damaged, 01 - "x" <b>.flac: damaged frame after 4 s', "reason " + JSON.stringify(m && m.body));
    p.reply(200, { id: 8, state: "turned_down" });
    await flush();
    const s2 = p.posted[2];
    check(s2 && s2.method === "POST" && s2.path === "/api/v1/titles/42/search" && same(s2.body, { choose: false, album_id: 1 }), "search " + JSON.stringify(s2));
    p.reply(202, { job_ids: [1] });
    await flush();
    const t = p.st(1).textContent;
    check(/turned down/.test(t) && /nothing is grabbed/.test(t) && /pressing/.test(t) && b.disabled && b.classList.contains("done"), "ok " + t);
    check(/files are untouched/.test(t) && /delete the bad files/.test(t) && /Rescan and re-check/.test(t), "how to replace " + t);
  },
  async "turn down and search: turned down but the search is refused"() {
    const p = load();
    const b = p.btn(1, "turndown");
    p.click(b);
    p.reply(200, { releases: [{ id: 8, state: "chosen", name: "rel" }], total: 1 });
    await flush();
    p.click(b);
    p.reply(200, { id: 8, state: "turned_down" });
    await flush();
    p.reply(409, { error: "No Source to search. Add one or turn one on in Settings > Sources." });
    await flush();
    const t = p.st(1).textContent;
    check(/turned down/.test(t) && /No Source to search/.test(t) && p.st(1).classList.contains("err"), "partial " + t);
    // Not offered again: pressing it would look up a release that is turned down now.
    check(b.disabled && b.classList.contains("done"), "turn down offered again");
  },
  async "turn down: already turned down, says so and isn't offered again"() {
    const p = load();
    const b = p.btn(1, "turndown");
    p.click(b);
    p.reply(200, { releases: [{ id: 5, state: "refused", name: "bad", reasons: [{ code: "match.album", effect: "fail", text: "x" }] }, { id: 7, state: "refused", name: "Lab.Lanterns-Small.Hours-WEB-FLAC", reasons: [{ code: "hard.turned_down", effect: "fail", text: "this Release was turned down for this Slot before" }] }], total: 2 });
    await flush();
    const t = p.st(1).textContent;
    check(p.posted.length === 1 && /already turned down/.test(t) && /Lab\.Lanterns-Small\.Hours-WEB-FLAC/.test(t) && !/Lidarr/.test(t) && /delete the bad files/.test(t) && /Rescan and re-check/.test(t), "text " + t);
    check(b.disabled && b.classList.contains("done") && !/^Confirm/.test(b.textContent), "offered again");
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
  async "keyboard: a button that comes back after its call keeps the focus"() {
    const p = load();
    const focused = () => p.root.querySelectorAll("button").includes(p.doc.activeElement) ? p.doc.activeElement : null;
    // Turn down and search: the lookup disables it, the confirm press needs it back
    const b = p.btn(1, "turndown");
    b.focus();
    p.click(b);
    check(b.disabled && focused() === null, "busy while looking up");
    p.reply(200, { releases: [{ id: 8, state: "chosen", name: "rel" }], total: 1 });
    await flush();
    check(/^Confirm/.test(b.textContent) && p.doc.activeElement === b, "armed but focus lost: " + (focused() && focused().dataset.act));
    // the confirm press fails: back again, focused
    p.click(b);
    p.reply(500, { error: "boom" });
    await flush();
    check(!b.disabled && p.doc.activeElement === b, "after a failed confirm press");
    // the lookup finds nothing to turn down: back, focused
    const p2 = load();
    const b2 = p2.btn(1, "turndown");
    b2.focus();
    p2.click(b2);
    p2.reply(200, { releases: [], total: 0 });
    await flush();
    check(!b2.disabled && p2.doc.activeElement === b2, "after no grabbed release");
    // a refused one-press button (rescan): back, focused
    const r = p2.btn(1, "rescan");
    r.focus();
    p2.click(r);
    p2.reply(429, null);
    await flush();
    check(!r.disabled && p2.doc.activeElement === r, "after a refused rescan");
    // focus moved elsewhere while the call ran: not taken back
    const p3 = load();
    const b3 = p3.btn(1, "turndown");
    b3.focus();
    p3.click(b3);
    p3.q.focus();
    p3.reply(200, { releases: [{ id: 8, state: "chosen", name: "rel" }], total: 1 });
    await flush();
    check(p3.doc.activeElement === p3.q, "focus taken from the search box");
    // pressed by mouse with no focus on it: none given
    const p4 = load();
    const b4 = p4.btn(1, "turndown");
    p4.click(b4);
    p4.reply(200, { releases: [{ id: 8, state: "chosen", name: "rel" }], total: 1 });
    await flush();
    check(p4.doc.activeElement === p4.root, "focus given to an unfocused button");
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
    const b2 = p.btn(2, "recheck");
    p.click(b2);
    p.images[1].onerror();
    await flush();
    check(/re-check sent/.test(p.st(2).textContent) && /open this page again/.test(p.st(2).textContent), "sent " + p.st(2).textContent);
    check(!p.st(2).classList.contains("err") && b2.disabled, "sent state");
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
  async "filters: all rows at first, result tiles and segments, counts follow"() {
    const p = load();
    check(same(p.visible().sort(), [1, 2, 3, 4]), "start " + p.visible());
    p.click(p.chip("result", "unsure").querySelector(".n") || p.chip("result", "unsure"));
    check(same(p.visible().sort(), [3, 4]), "unsure " + p.visible());
    check(p.chip("result", "unsure").getAttribute("aria-checked") === "true", "segment checked");
    // problem counts follow the result filter
    check(p.count("tag", "damaged") === 0 && p.count("tag", "pressing") === 1, "tag counts " + p.count("tag", "damaged") + " " + p.count("tag", "pressing"));
    check(p.chip("tag", "damaged").classList.contains("zero"), "zero chip faded");
    const tile = p.root.querySelectorAll("button").find((b) => b.matches(".stat") && b.dataset.value === "fail");
    p.click(tile);
    check(same(p.visible().sort(), [1, 2]) && tile.getAttribute("aria-pressed") === "true", "fail tile " + p.visible());
    p.click(tile); // pressing the shown tile again: back to all
    check(p.visible().length === 4 && tile.getAttribute("aria-pressed") === "false", "tile toggles back");
    check(p.posted.length === 0 && p.images.length === 0, "a filter sent something");
  },
  async "filters: problem chips OR together, steps AND with them, clear resets"() {
    const p = load();
    const clear = p.root.querySelector(".clear");
    check(clear.hidden, "clear shown with no filter");
    p.click(p.chip("tag", "damaged"));
    check(same(p.visible(), [1]) && !clear.hidden, "damaged " + p.visible());
    check(p.chip("tag", "damaged").getAttribute("aria-pressed") === "true", "chip pressed");
    p.click(p.chip("tag", "length"));
    check(same(p.visible().sort(), [1, 2]), "damaged or length " + p.visible());
    check(p.count("step", "source") === 1 && p.count("step", "replace") === 1, "step counts under tags");
    p.click(p.chip("step", "source"));
    check(same(p.visible(), [2]), "and step " + p.visible());
    p.type("nothing like it");
    check(p.visible().length === 0 && !p.root.querySelector(".empty").hidden, "empty state");
    check(p.root.querySelector(".shown").textContent === "0", "shown count");
    p.click(clear);
    check(p.visible().length === 4 && p.q.value === "" && clear.hidden && p.root.querySelector(".empty").hidden, "cleared");
    check(p.chip("tag", "damaged").getAttribute("aria-pressed") === "false", "chip released");
  },
  async "filters: search by artist or album, case-insensitive; Escape clears"() {
    const p = load();
    p.type("  LOOK only ");
    check(same(p.visible(), [2]), "search " + p.visible());
    p.type("<script>");
    check(same(p.visible(), [1]), "markup in a name is just text " + p.visible());
    p.fire("keydown", p.q, { key: "Escape" });
    check(p.visible().length === 4 && p.q.value === "", "escape");
  },
  async "order: quick fixes first, then newest or artist"() {
    const p = load();
    const first = p.order();
    check(first[0] === 3, "pressing fix first " + first);
    const sort = p.root.querySelector(".sort");
    sort.value = "artist";
    p.fire("change", sort);
    const names = p.order().map((id) => p.root.querySelectorAll(".row").find((r) => r.dataset.album === String(id)).dataset.name);
    check(same(names, names.slice().sort((a, b) => a.localeCompare(b))), "artist order " + names);
    sort.value = "suggested";
    p.fire("change", sort);
    check(same(p.order(), first), "back to suggested " + p.order());
    // buttons still work after a re-order
    p.click(p.btn(1, "rescan"));
    check(p.posted.length === 1 && p.posted[0].path === "/api/v1/titles/42/rescan", "rescan after sort");
  },
  async "order: worst first by album score, most damaged first by files; no score last"() {
    const p = load();
    const sort = p.root.querySelector(".sort");
    sort.value = "worst";
    p.fire("change", sort);
    check(same(p.order(), [1, 2, 3, 4]), "worst " + p.order());
    sort.value = "damaged";
    p.fire("change", sort);
    check(same(p.order(), [2, 1, 3, 4]), "damaged " + p.order());
    // with a filter on, the order holds for what is shown
    p.click(p.chip("result", "fail"));
    const shown = p.visible();
    check(same(p.order().filter((id) => shown.indexOf(id) >= 0), [2, 1]), "fail, damaged order " + p.order() + " / " + shown);
  },
  async "pending: a card waiting for its re-check offers no fix and sorts last"() {
    const p = load();
    check(p.cell(4).querySelectorAll("button").length === 0, "buttons on a pending card");
    check(/Re-check queued/.test(p.cell(4).textContent), "text " + p.cell(4).textContent);
    check(p.article(4).dataset.pending === "1", "not marked");
    const o = p.order();
    check(o[o.length - 1] === 4, "order " + o);
  },
  async "refresh: reloads every 30 s while a re-check is pending, keeping filters, order and open time"() {
    const p = load();
    p.click(p.chip("result", "unsure"));
    const sort = p.root.querySelector(".sort");
    sort.value = "artist";
    p.fire("change", sort);
    p.type("lab");
    p.advance(29000);
    check(p.reloads.length === 0, "too early");
    p.advance(1000);
    check(p.reloads.length === 1, "reloads " + p.reloads.length);
    const st = p.state(p.reloads[0]);
    check(st.t === 1_000_000 && st.r === "unsure" && st.s === "artist" && st.q === "lab" && same(st.w, [4]), "state " + JSON.stringify(st));
  },
  async "refresh: nothing pending, no reload"() {
    const p = load("#mc=" + encodeURIComponent(JSON.stringify({ t: 1_000_000, w: [] })));
    // 4 is still pending in the page: it is watched even if the hash had none.
    p.advance(30000);
    check(p.reloads.length === 1, "pending card not watched");
  },
  async "refresh: never while a button waits for its second press or an answer"() {
    const p = load();
    p.click(p.btn(3, "pressing")); // armed for 15 s
    p.advance(30000);
    check(p.reloads.length === 0, "reloaded with a press armed? " + p.reloads.length);
    p.advance(30000); // disarmed at 15 s; next tick reloads
    check(p.reloads.length === 1, "after disarm " + p.reloads.length);
    const q = load();
    q.click(q.btn(1, "rescan")); // waits for the bridge
    q.advance(30000);
    check(q.reloads.length === 0, "reloaded mid-call");
  },
  async "refresh: a pressed fix is watched too"() {
    const p = load();
    p.click(p.btn(1, "rescan"));
    p.reply(202, { job_id: 7 });
    await flush();
    p.images[0].onerror();
    await flush();
    p.advance(30000);
    check(p.reloads.length === 1 && same(p.state(p.reloads[0]).w.sort(), [1, 4]), "w " + (p.reloads[0] && JSON.stringify(p.state(p.reloads[0]))));
  },
  async "refresh: stops before the page's address expires, and says so"() {
    const opened = 1_000_000 - (8 * 60 + 50) * 1000; // 8 min 50 s ago
    const p = load("#mc=" + encodeURIComponent(JSON.stringify({ t: opened, w: [4] })));
    p.advance(30000);
    check(p.reloads.length === 0, "reloaded an expiring page");
    check(!p.since().hidden && /open it again/.test(p.since().textContent), "since " + p.since().textContent);
    // and the buttons know the page is old
    p.click(p.btn(1, "recheck"));
    await flush();
    check(p.images.length === 0 && /open it again/.test(p.st(1).textContent), "stale " + p.st(1).textContent);
  },
  async "after a reload: filters back, and what finished is told"() {
    const h = "#mc=" + encodeURIComponent(JSON.stringify({ t: 1_000_000 - 60000, r: "unsure", tag: [], step: [], q: "", s: "artist", y: 340, w: [3, 4, 99] }));
    const p = load(h);
    check(same(p.visible().sort(), [3, 4]), "filter " + p.visible());
    check(p.root.querySelector(".sort").value === "artist", "order");
    check(p.scrolled === 340, "scroll " + p.scrolled);
    const t = p.since().textContent;
    // 99 is gone (passed), 3 was re-checked and is still unsure, 4 still waits
    check(!p.since().hidden && /1 fixed/.test(t) && /1 still to look at/.test(t) && /1 still waiting/.test(t), "since " + t);
    check(p.article(3).classList.contains("rechecked") && /re-checked: still unsure/.test(p.st(3).textContent), "row 3 " + p.st(3).textContent);
  },
  async "a broken hash is ignored"() {
    for (const h of ["#mc=%7Bnot json", "#mc=" + encodeURIComponent(JSON.stringify({ t: "x", w: "y", tag: 5, r: "<b>" })), "#other"]) {
      const p = load(h);
      check(p.visible().length === 4, h + " visible " + p.visible());
      check(p.since().hidden || !/fixed/.test(p.since().textContent), h + " since");
    }
    // an open time from the future is not believed
    const f = load("#mc=" + encodeURIComponent(JSON.stringify({ t: 9_000_000_000, w: [] })));
    f.advance(30000);
    check(f.reloads.length === 1 && f.state(f.reloads[0]).t === 1_000_000, "future t " + (f.reloads[0] && f.state(f.reloads[0]).t));
  },
  async "a click outside the buttons does nothing"() {
    const p = load();
    p.click(p.cell(1));
    p.click(p.row(1));
    p.click(p.root);
    check(p.posted.length === 0 && p.images.length === 0, "something was sent");
  },
  async "held: only review rows get buttons, pressing one first"() {
    const p = load();
    check(!p.hcell(73), "a passed download has buttons");
    const ids = (dl) => p.hcell(dl).querySelectorAll("button").map((b) => b.dataset.act);
    check(same(ids(70), ["heldpressing", "heldimport"]), "70 " + ids(70));
    check(same(ids(71), ["heldimport"]), "71 " + ids(71));
    check(p.hbtn(70, "heldpressing").textContent === "Use pressing and import", "label");
    check(/2017 remix/.test(p.hbtn(70, "heldpressing").attrs.title || ""), "title " + p.hbtn(70, "heldpressing").attrs.title);
  },
  async "held: Use pressing and import checks it still waits, chooses the pressing, then imports"() {
    const p = load();
    const b = p.hbtn(70, "heldpressing");
    p.click(b);
    check(p.posted.length === 0 && /^Confirm/.test(b.textContent), "first press " + b.textContent);
    check(/without another check/.test(p.hst(70).textContent), "hint " + p.hst(70).textContent);
    p.click(b);
    const g = p.posted[0];
    check(g && g.method === "GET" && g.path === "/api/v1/albums/9/tracks" && !("body" in g), "still-held check " + JSON.stringify(g));
    p.reply(200, { album_id: 9, tracks: [{ id: 1, slots: [{ file_id: 5, state: "in_library" }] }, { id: 2, slots: [{ state: "needs_a_decision" }] }] });
    await flush();
    const m = p.posted[1];
    check(m && m.method === "PUT" && m.path === "/api/v1/albums/9" && same(m.body, { pressing_id: 19005 }), "pressing " + JSON.stringify(m));
    p.reply(200, { album: { id: 9 } });
    await flush();
    const i = p.posted[2];
    check(i && i.method === "POST" && i.path === "/api/v1/downloads/70/import" && !("body" in i), "import " + JSON.stringify(i));
    p.reply(202, null);
    await flush();
    const t = p.hst(70).textContent;
    check(/pressing chosen/.test(t) && /import asked/.test(t) && p.hst(70).classList.contains("ok"), "ok " + t);
    check(p.hbtn(70, "heldpressing").disabled && p.hbtn(70, "heldimport").disabled, "a second import is still offered");
    check(p.hcell(70).closest(".gi").classList.contains("actioned"), "row not marked");
    // not a finding: the page doesn't start watching album 9
    p.advance(30000);
    check(p.reloads.length === 1 && same(p.state(p.reloads[0]).w, [4]), "watched " + (p.reloads[0] && JSON.stringify(p.state(p.reloads[0]).w)));
  },
  async "held: Use pressing and import leaves the pressing alone when nothing waits any more"() {
    const p = load();
    const b = p.hbtn(70, "heldpressing");
    p.click(b);
    p.click(b);
    p.reply(200, { album_id: 9, tracks: [{ id: 1, slots: [{ state: "in_library" }] }, { id: 2, slots: [] }, null] });
    await flush();
    check(p.posted.length === 1, "pressing changed anyway: " + p.posted.length);
    check(/nothing of this album waits/.test(p.hst(70).textContent) && b.disabled, "text " + p.hst(70).textContent);
  },
  async "held: pressing chosen but the download no longer waits (409)"() {
    const p = load();
    const b = p.hbtn(70, "heldpressing");
    p.click(b);
    p.click(b);
    p.reply(200, { tracks: [{ slots: [{ state: "needs_a_decision" }] }] });
    await flush();
    p.reply(200, {});
    await flush();
    p.reply(409, { error: "this download does not wait for an import" });
    await flush();
    const t = p.hst(70).textContent;
    check(/pressing chosen/.test(t) && /doesn't wait for an import any more/.test(t) && b.disabled, "409 " + t);
  },
  async "held: pressing refused, nothing imported, button back"() {
    const p = load();
    const b = p.hbtn(70, "heldpressing");
    p.click(b);
    p.click(b);
    p.reply(200, { tracks: [{ slots: [{ state: "needs_a_decision" }] }] });
    await flush();
    p.reply(409, { error: "this album's edition is pinned" });
    await flush();
    check(p.posted.length === 2 && /edition is pinned/.test(p.hst(70).textContent) && !b.disabled, "refused " + p.hst(70).textContent);
  },
  async "held: Import anyway imports after a second press"() {
    const p = load();
    const b = p.hbtn(71, "heldimport");
    p.click(b);
    check(p.posted.length === 0 && /^Confirm: Import anyway/.test(b.textContent), "armed " + b.textContent);
    p.advance(16000);
    check(b.textContent === "Import anyway", "disarmed " + b.textContent);
    p.click(b);
    p.click(b);
    const m = p.posted[0];
    check(m && m.method === "POST" && m.path === "/api/v1/downloads/71/import", "call " + JSON.stringify(m));
    p.reply(202, null);
    await flush();
    check(/import asked/.test(p.hst(71).textContent) && !/pressing/.test(p.hst(71).textContent) && b.disabled, "ok " + p.hst(71).textContent);
  },
  async "held: Import anyway on a settled download says so; a refusal can be retried"() {
    const p = load();
    const b = p.hbtn(71, "heldimport");
    p.click(b);
    p.click(b);
    p.reply(404, { error: "no such download" });
    await flush();
    check(/doesn't wait for an import any more/.test(p.hst(71).textContent) && b.disabled, "404 " + p.hst(71).textContent);
    const q = load();
    const c = q.hbtn(71, "heldimport");
    q.click(c);
    q.click(c);
    q.reply(403, null);
    await flush();
    check(/not allowed/.test(q.hst(71).textContent) && q.hst(71).classList.contains("err") && !c.disabled, "403 " + q.hst(71).textContent);
  },
};

// A second page (optional argument): scores read from an older Why (≈),
// and the no-score wordings.
const extra = process.argv[3] ? fs.readFileSync(process.argv[3], "utf8") : null;
const extraScenarios = {
  async "extra: an estimate is marked ≈, a recorded empty score says so"() {
    const p = load("", 1_000_000, extra);
    const sv = p.article(1).querySelectorAll(".sv");
    check(sv.length === 2 && sv[0].textContent === "≈95" && sv[0].querySelector(".ap").textContent === "≈" && sv[1].textContent === "≈100", "estimate " + sv.map((s) => s.textContent));
    check(p.article(1).dataset.score === "95", "figure " + p.article(1).dataset.score);
    check(p.article(2).querySelector(".scores").textContent === "none: nothing could be checked", "empty " + p.article(2).querySelector(".scores").textContent);
    check(p.article(3).querySelector(".scores").textContent === "none yet: Re-check for one", "old " + p.article(3).querySelector(".scores").textContent);
  },
  async "extra: score bands from 90 ok and from 60 wait; no files figure when no file was read"() {
    const p = load("", 1_000_000, extra);
    const sc = p.article(4).querySelectorAll(".sc");
    check(sc.length === 2 && sc[0].className === "sc b-ok" && sc[0].querySelector(".sv").textContent === "90" && sc[1].className === "sc b-wait" && sc[1].querySelector(".sv").textContent === "60", "edges " + sc.map((x) => x.className + ":" + x.textContent));
    const one = p.article(5).querySelectorAll(".sc");
    check(one.length === 1 && one[0].querySelector(".sl").textContent === "Album" && one[0].querySelector(".sv").textContent === "50" && one[0].className === "sc b-fail", "album only " + one.map((x) => x.textContent));
    check(p.article(5).dataset.files === "-1" && p.article(5).dataset.score === "50", "figures " + JSON.stringify(p.article(5).dataset));
  },
};
if (extra) Object.assign(scenarios, extraScenarios);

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
