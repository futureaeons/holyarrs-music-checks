package report

// pageScript runs the findings page's buttons. The page sits in a sandboxed
// frame with no network (connect-src 'none'); it reaches HolyArrs only by
// postMessage to the app around it ({id, method, path, body}), which runs
// the call as the plugin, held to the plugin's permissions and the signed-in
// person's own, and answers {id, status, body} (plugins/hooks/pages.go
// bridge, routes/plugins/[plugin]/[page]/+page.svelte at 1.3.13). Re-check
// is a file request to the plugin itself (recheck/<album>.svg): the page's
// address carries a token that lasts 10 minutes.
//
// The fixes are chained (0.11.2): Use this pressing chooses it, rescans and
// asks for a Re-check that waits for the files' links (rescanned/<album>.svg);
// Turn down and search turns the grabbed release down, then searches (no
// grab, no file touched: HolyArrs only fills tracks that have no file, so
// replacing files means deleting them first, then Rescan and re-check, then
// picking a release); Rescan and re-check is the second half alone.
//
// Downloads held for review (0.14.0) get Import anyway (POST
// /downloads/{id}/import: HolyArrs lets a held download past the check) and,
// when the files fit another pressing, Use pressing and import (checks the
// album still has a slot waiting for a decision, chooses the pressing, then
// the same import). Held rows aren't findings: the page doesn't watch them.
//
// The cards (0.17.0) are built here from the data the plugin passes in (D,
// see pageModel in page.go), with createElement and textContent only: no
// library string ever goes through an HTML parser. Then the filters
// (result, problem, next step, name, order) show, hide and reorder them. The frame's origin is opaque, so it has no
// storage: while a re-check is pending (or a fix was pressed here) the page
// reloads itself every 30 s and carries its filters, order, scroll, the
// time it was first opened (its address dies 10 minutes after that) and
// the albums it watches in its own address hash (#mc=...). After a reload
// it says what finished. It never reloads while a press is armed or a call
// is out, and stops before the address dies.
//
// The frame can't show alert/confirm (no allow-modals), so a button that
// changes HolyArrs' choices asks for a second press instead. It must hold no
// "</": it is written inside <script>. It is a function expression, called
// with the data where the page writes it (writeScript). Tested under node
// by testdata/page_bridge.js against the real page.
const pageScript = `(function (D) {
"use strict";
var seq = 0, waiting = {}, inflight = 0, pressed = {};
var STALE = 9 * 60 * 1000, ARMED = 15000, NOANSWER = 30000, REFRESH = 30000;
var saved = readHash();
var opened = saved.t > 0 && saved.t <= Date.now() ? saved.t : Date.now();

// readHash is the state the page left in its address before reloading;
// anything malformed is dropped.
function readHash() {
  var out = {};
  try {
    var h = String(window.location && window.location.hash || "");
    if (h.indexOf("#mc=") !== 0) return out;
    var v = JSON.parse(decodeURIComponent(h.slice(4)));
    if (!v || typeof v !== "object") return out;
    if (typeof v.t === "number" && isFinite(v.t)) out.t = v.t;
    if (v.r === "all" || v.r === "unsure" || v.r === "fail") out.r = v.r;
    ["tag", "step"].forEach(function (k) {
      if (Array.isArray(v[k])) out[k] = v[k].filter(function (x) { return typeof x === "string" && /^[a-z]{1,20}$/.test(x); });
    });
    if (typeof v.q === "string") out.q = v.q.slice(0, 200);
    if (typeof v.s === "string") out.s = v.s;
    if (typeof v.y === "number" && isFinite(v.y) && v.y >= 0) out.y = v.y;
    if (Array.isArray(v.w)) out.w = v.w.filter(function (x) { return typeof x === "number" && x > 0 && x === Math.floor(x); }).slice(0, 500);
  } catch (e) { return {}; }
  return out;
}

window.addEventListener("message", function (e) {
  if (e.source !== window.parent) return;
  var d = e.data;
  if (!d || typeof d !== "object" || typeof d.id !== "string" || !Object.prototype.hasOwnProperty.call(waiting, d.id)) return;
  var resolve = waiting[d.id];
  delete waiting[d.id];
  resolve({status: typeof d.status === "number" ? d.status : 0, body: d.body === undefined ? null : d.body});
});

function call(method, path, body) {
  return new Promise(function (resolve) {
    var id = "mc" + (++seq);
    waiting[id] = resolve;
    var msg = {id: id, method: method, path: path};
    if (body !== undefined) msg.body = body;
    window.parent.postMessage(msg, "*");
    setTimeout(function () {
      if (waiting[id]) { delete waiting[id]; resolve({status: 0, body: null}); }
    }, NOANSWER);
  });
}

function good(r) { return r.status >= 200 && r.status < 300; }
function problem(r) {
  if (r.body && typeof r.body === "object" && typeof r.body.error === "string" && r.body.error) return r.body.error;
  if (r.status === 403) return "not allowed: the plugin or your account is missing the permission";
  if (r.status === 429) return "HolyArrs is busy: try again in a minute";
  if (r.status === 0) return "no answer from HolyArrs";
  return "HolyArrs answered " + r.status;
}
function result(ok, text) { return {ok: ok, text: text}; }
function answer(r, text) { return good(r) ? result(true, text) : result(false, problem(r)); }

// fileRecheck asks the plugin for a Re-check through its own page file:
// recheck/<album>.svg, or rescanned/<album>.svg straight after a rescan
// (the plugin waits for HolyArrs to link the files). The page's address
// carries a token that lasts 10 minutes: null when it is too old.
function fileRecheck(album, afterRescan) {
  if (Date.now() - opened > STALE) return Promise.resolve(null);
  return new Promise(function (resolve) {
    var img = new Image();
    img.onload = function () { resolve(true); };
    // HolyArrs answers page files with Cross-Origin-Resource-Policy:
    // same-origin and this frame's origin is opaque, so the browser hides
    // even a good answer: onerror can't tell queued from refused. The
    // page shows "Re-check queued." once it's opened again.
    img.onerror = function () { resolve(false); };
    img.src = (afterRescan ? "rescanned/" : "recheck/") + album + ".svg?t=" + Date.now();
  });
}

// rescanThenRecheck: the second half of the chained buttons. done is what
// already happened ("" or "pressing chosen; "), said first.
function rescanThenRecheck(d, st, done) {
  step(st, done + "rescanning the artist");
  return call("POST", "/api/v1/titles/" + d.artist + "/rescan").then(function (r) {
    if (!good(r)) return result(false, done + "but the rescan failed: " + problem(r) + ". Press Rescan and re-check");
    var job = r.body && r.body.job_id ? " (job " + r.body.job_id + ")" : "";
    return fileRecheck(d.album, true).then(function (sent) {
      if (sent === null) return result(true, done + "rescan queued" + job + "; this page is over 10 minutes old, so open it again and press Re-check");
      return result(true, done + "rescan queued" + job + "; the re-check runs once HolyArrs has linked the files: open this page again in a few minutes");
    });
  });
}

var run = {
  recheck: function (d) {
    return fileRecheck(d.album, false).then(function (sent) {
      if (sent === null) return result(false, "this page is over 10 minutes old: open it again, then press Re-check");
      return result(true, sent ? "re-check queued: open this page again in a few minutes for the result" : "re-check sent: open this page again in a minute or two to see it");
    });
  },
  rescan: function (d, b, st) {
    return rescanThenRecheck(d, st, "");
  },
  pressing: function (d, b, st) {
    step(st, "choosing the pressing");
    return call("PUT", "/api/v1/albums/" + d.album, {pressing_id: Number(d.pressing)}).then(function (r) {
      if (!good(r)) return result(false, problem(r));
      return rescanThenRecheck(d, st, "pressing chosen; ");
    });
  },
  turndown: function (d, b, st) {
    var reason = ("Music Checks: " + (d.why || "")).slice(0, 480);
    step(st, "turning the release down");
    return call("POST", "/api/v1/releases/" + b.dataset.release + "/turn-down", {reason: reason}).then(function (r) {
      if (!good(r)) return result(false, problem(r));
      step(st, "release turned down; searching for another");
      return call("POST", "/api/v1/titles/" + d.artist + "/search", {choose: false, album_id: Number(d.album)}).then(function (r) {
        // The release is turned down either way: don't offer it again.
        if (!good(r)) return {ok: false, done: true, text: "release turned down, but the search failed: " + problem(r) + ". Search on the album's page in HolyArrs"};
        return result(true, "release turned down; search queued, nothing is grabbed and your files are untouched. HolyArrs only fills tracks that have no file: delete the bad files, Rescan and re-check, then pick a release on the album's page (or choose the pressing the files fit)");
      });
    });
  },
  heldimport: function (d, b, st) {
    return importHeld(d, st, "");
  },
  heldpressing: function (d, b, st) {
    // Still held? Choosing the pressing of a download that was imported or
    // turned down meanwhile would change the album for nothing.
    step(st, "checking the download still waits in Review");
    return call("GET", "/api/v1/albums/" + d.album + "/tracks").then(function (r) {
      if (!good(r)) return result(false, problem(r));
      var tracks = r.body && Array.isArray(r.body.tracks) ? r.body.tracks : [];
      var held = tracks.some(function (t) {
        return t && Array.isArray(t.slots) && t.slots.some(function (s) { return s && s.state === "needs_a_decision"; });
      });
      if (!held) return {ok: false, done: true, text: "nothing of this album waits in Review any more (imported, turned down or searched again already), so the pressing was left as it is"};
      step(st, "choosing the pressing");
      return call("PUT", "/api/v1/albums/" + d.album, {pressing_id: Number(d.pressing)}).then(function (r) {
        if (!good(r)) return result(false, problem(r));
        return importHeld(d, st, "pressing chosen; ");
      });
    });
  }
};

// importHeld is Import again on a held download: HolyArrs lets it past the
// check (a person decided). done is what already happened, said first.
function importHeld(d, st, done) {
  step(st, done + "asking HolyArrs to import the download");
  return call("POST", "/api/v1/downloads/" + d.download + "/import").then(function (r) {
    if (r.status === 409 || r.status === 404) return {ok: false, done: true, text: done + "HolyArrs says this download doesn't wait for an import any more (imported, turned down or searched again already)"};
    if (!good(r)) return result(false, done + (done ? "but the import failed: " : "") + problem(r) + (done ? ". Press Import anyway" : ""));
    return result(true, done + "import asked: the files go in without another check before import, and Music Checks checks them in the library. See it in Manage › Downloads");
  });
}

// hints: what the second press of a confirmed button does.
var hints = {
  heldimport: "press again: imports the files as they are, without another check",
  heldpressing: "press again: chooses the pressing, then imports the files without another check"
};

// grabbed finds the release HolyArrs grabbed for the album: the newest
// "chosen" one in the album's latest search.
function grabbed(d) {
  return call("GET", "/api/v1/titles/" + d.artist + "/releases?album_id=" + d.album).then(function (r) {
    if (!good(r)) return result(false, problem(r));
    var list = r.body && Array.isArray(r.body.releases) ? r.body.releases : [];
    var best = null;
    list.forEach(function (x) {
      if (x && x.state === "chosen" && typeof x.id === "number" && (!best || x.id > best.id)) best = x;
    });
    if (!best) {
      // Turned down already (by this button or by hand): the album's latest
      // search flags the same release as turned down before.
      var down = null;
      list.forEach(function (x) {
        if (x && Array.isArray(x.reasons) && x.reasons.some(function (q) { return q && q.code === "hard.turned_down"; })) down = x;
      });
      if (down) return {ok: false, done: true, text: "HolyArrs already turned down " + String(down.name || "release " + down.id) + " and grabbed nothing since, and your files are untouched. To replace them: delete the bad files, Rescan and re-check, then pick another release on the album's page in HolyArrs (or choose the pressing the files fit)"};
      return result(false, "HolyArrs has no grabbed release for this album (it may have come from Lidarr or a by-hand import), so there is nothing to turn down. To replace the files: delete the bad ones, Rescan and re-check, then search on the album's page");
    }
    return {ok: true, id: best.id, name: String(best.name || "release " + best.id)};
  });
}

function show(st, x) { st.textContent = x.text; st.className = "st " + (x.ok ? "ok" : "err"); }
function step(st, text) { st.textContent = text; st.className = "st"; }
function busy(b, st, text) { b.disabled = true; st.textContent = text; st.className = "st"; }
// back re-enables a button after its call. A disabled button loses the
// keyboard focus to the body, so had (it was focused when pressed) gives it
// back, unless the focus has moved somewhere else meanwhile.
function back(b, had) {
  b.disabled = false;
  if (!had || !b.focus) return;
  var a = document.activeElement;
  if (!a || a === document.body) b.focus();
}
function disarm(b) {
  if (b.dataset.armed !== "1") return;
  b.dataset.armed = "";
  b.textContent = b.dataset.label;
}
function arm(b, st, label, hint) {
  if (b.dataset.armed !== "1") b.dataset.label = b.textContent;
  b.dataset.armed = "1";
  b.dataset.until = String(Date.now() + ARMED);
  b.textContent = label;
  st.textContent = hint || "press again to confirm";
  st.className = "st";
  setTimeout(function () {
    if (b.dataset.armed === "1" && Date.now() >= Number(b.dataset.until)) { disarm(b); st.textContent = ""; }
  }, ARMED);
}

// ---- the cards, from the data (pageModel in page.go) ----
function S(i) { return typeof i === "number" && D && Array.isArray(D.s) && typeof D.s[i] === "string" ? D.s[i] : ""; }
function el(tag, cls, text) {
  var e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text) e.textContent = text;
  return e;
}
function add(parent) {
  for (var i = 1; i < arguments.length; i++) {
    var c = arguments[i];
    if (c) parent.appendChild(typeof c === "string" ? document.createTextNode(c) : c);
  }
  return parent;
}
// band is a figure's tone: ok from 90, wait from 60, fail below.
function band(n) { return n >= 90 ? "ok" : n >= 60 ? "wait" : "fail"; }
// figure: one of the score row's two figures, with its bar.
function figure(label, n, exact, note) {
  var bar = el("i");
  bar.style.width = n + "%";
  return add(el("span", "sc b-" + band(n)), el("span", "sl", label), add(el("span", "meter"), bar),
    add(el("span", "sv"), exact ? null : el("span", "ap", "\u2248"), String(n)), note ? el("span", "sd", note) : null);
}
function scoreRow(sc) {
  var dd;
  if (Array.isArray(sc) && sc.length === 5) {
    dd = add(el("dd", "scores"), figure("Album", sc[0], sc[4] === 1));
    if (sc[1] >= 0) dd.appendChild(figure("Files", sc[1], sc[4] === 1, sc[2] > 0 ? sc[2] + " of " + sc[3] + " damaged" : "none damaged"));
  } else {
    dd = el("dd", "scores na", S(sc));
  }
  return add(el("div"), el("dt", "", "Score"), dd);
}
function data(e, o) { for (var k in o) e.setAttribute("data-" + k, String(o[k])); return e; }
function card(c) {
  var res = S(c[2]), name = String(c[3]), artist = S(c[4]), tone = res === "fail" ? "fail" : res === "pass" ? "ok" : "wait";
  var sc = c[11], scored = Array.isArray(sc) && sc.length === 5, pend = S(c[15]);
  var a = data(el("article", "row " + tone + (pend ? " pending" : "")), {album: c[0], result: res, tags: S(c[5]), step: S(c[6]), when: c[7],
    name: (artist + " \u2013 " + name).toLowerCase(), score: scored ? sc[0] : -1, files: scored ? sc[1] : -1, damaged: scored ? sc[2] : 0});
  if (pend) a.setAttribute("data-pending", "1");
  var words = D && D.w || {}, labels = D && D.t || {};
  var head = add(el("div", "head"), add(el("span", "pill " + tone), el("span", "dot"), String(words[res] || res)),
    add(el("h3"), el("span", "album", name), " ", el("span", "by", artist)));
  var tags = el("ul", "tags");
  S(c[5]).split(" ").filter(Boolean).forEach(function (t) { tags.appendChild(el("li", "tag t-" + t, String(labels[t] || t))); });
  var why = add(el("dl", "why"), scoreRow(sc));
  var parts = Array.isArray(c[12]) ? c[12] : [];
  for (var i = 0; i + 1 < parts.length; i += 2) why.appendChild(add(el("div"), el("dt", "", S(parts[i])), el("dd", "", String(parts[i + 1]))));
  var meta = [S(c[8]), "checked " + String(c[9]), S(c[10])].filter(Boolean).join(" \u00b7 ");
  var body = add(el("div", "body"), head, tags, why, el("p", "meta", meta));
  var act = data(el("div", "act"), {album: c[0], artist: c[1]});
  if (c[16] > 0) act.setAttribute("data-pressing", String(c[16]));
  if (c[17]) act.setAttribute("data-why", String(c[17]));
  var list = D && Array.isArray(D.a) && Array.isArray(D.a[c[13]]) ? D.a[c[13]] : [];
  if (list.length) {
    var btns = el("div", "btns");
    list.forEach(function (x) {
      var b = data(el("button", String(x[1]), String(x[2])), {act: x[0]});
      b.setAttribute("type", "button");
      if (x[4] === 1) b.setAttribute("data-confirm", "1");
      if (x[3]) b.setAttribute("title", String(x[3]));
      btns.appendChild(b);
    });
    act.appendChild(btns);
  }
  if (S(c[14])) act.appendChild(el("p", "advice", S(c[14])));
  if (pend) act.appendChild(el("p", "queued", pend));
  var st = el("span", "st");
  st.setAttribute("role", "status");
  act.appendChild(st);
  return add(a, body, act);
}
(function () {
  var l = document.querySelector(".list");
  if (l && D && Array.isArray(D.c)) D.c.forEach(function (c) { if (Array.isArray(c)) l.appendChild(card(c)); });
})();

// ---- filters: result, problem tags, next step, name search, order ----
var rows = Array.prototype.slice.call(document.querySelectorAll(".row"));
var list = document.querySelector(".list"), q = document.querySelector(".q"), sorter = document.querySelector(".sort");
var shownEl = document.querySelector(".shown"), emptyEl = document.querySelector(".empty");
var f = {result: "all", tag: {}, step: {}, q: ""};

function any(o) { for (var k in o) if (o[k]) return true; return false; }
function words(s) { return String(s || "").split(" ").filter(Boolean); }
function has(r, k, v) {
  var d = r.dataset;
  if (k === "result") return v === "all" || d.result === v;
  if (k === "tag") return words(d.tags).indexOf(v) >= 0;
  if (k === "step") return d.step === v;
  return false;
}
// fits: the row passes every filter but skip's (so a control can count
// what pressing it would show).
function fits(r, skip) {
  if (skip !== "result" && !has(r, "result", f.result)) return false;
  if (skip !== "tag" && any(f.tag) && !words(r.dataset.tags).some(function (t) { return f.tag[t]; })) return false;
  if (skip !== "step" && any(f.step) && !f.step[r.dataset.step]) return false;
  if (f.q && String(r.dataset.name || "").indexOf(f.q) < 0) return false;
  return true;
}
function apply() {
  var shown = 0;
  rows.forEach(function (r) { var ok = fits(r); r.hidden = !ok; if (ok) shown++; });
  Array.prototype.forEach.call(document.querySelectorAll("[data-filter]"), function (b) {
    var k = b.dataset.filter, v = b.dataset.value;
    if (k === "clear") { b.hidden = !(f.result !== "all" || any(f.tag) || any(f.step) || f.q); return; }
    var on = k === "result" ? f.result === v : !!f[k][v];
    b.setAttribute(b.getAttribute("role") === "radio" ? "aria-checked" : "aria-pressed", String(on));
    var n = b.querySelector(".n");
    if (!n) return;
    var c = 0;
    rows.forEach(function (r) { if (fits(r, k) && has(r, k, v)) c++; });
    n.textContent = String(c);
    if (k !== "result") b.classList.toggle("zero", c === 0 && !on);
  });
  if (shownEl) shownEl.textContent = String(shown);
  if (emptyEl) emptyEl.hidden = shown > 0 || rows.length === 0;
}
var orders = {
  suggested: function (a, b) { return rank(a) - rank(b) || newest(a, b); },
  // lowest album score first (no score last), then fewest intact files, fails before unsure
  worst: function (a, b) { return fig(a, "score") - fig(b, "score") || fig(a, "files") - fig(b, "files") || sev(a) - sev(b) || newest(a, b); },
  damaged: function (a, b) { return fig(a, "files") - fig(b, "files") || Number(b.dataset.damaged || 0) - Number(a.dataset.damaged || 0) || fig(a, "score") - fig(b, "score") || newest(a, b); },
  newest: function (a, b) { return newest(a, b); },
  artist: function (a, b) { return String(a.dataset.name).localeCompare(String(b.dataset.name)) || newest(a, b); }
};
function rank(r) { return (r.dataset.pending === "1" ? 4 : 0) + (r.dataset.step === "pressing" ? 0 : r.dataset.result === "unsure" ? 1 : r.dataset.result === "pass" ? 3 : 2); }
// fig is a card's score (0-100); none (-1 or missing) sorts after every score.
function fig(r, k) { var v = r.dataset[k]; return v === undefined || v === "" || Number(v) < 0 ? 101 : Number(v); }
function sev(r) { return r.dataset.result === "fail" ? 0 : r.dataset.result === "pass" ? 2 : 1; }
function newest(a, b) { return Number(b.dataset.when) - Number(a.dataset.when) || Number(a.dataset.album) - Number(b.dataset.album); }
function sortBy(how) {
  if (!list || !orders[how]) return;
  rows.slice().sort(orders[how]).forEach(function (r) { list.appendChild(r); });
}
function filter(b) {
  var k = b.dataset.filter, v = b.dataset.value;
  if (k === "clear") {
    f = {result: "all", tag: {}, step: {}, q: ""};
    if (q) q.value = "";
  } else if (k === "result") {
    // A totals tile toggles: pressing the one already shown goes back to all.
    f.result = f.result === v && b.getAttribute("role") !== "radio" ? "all" : v;
  } else if (k === "tag" || k === "step") {
    f[k][v] = !f[k][v];
  }
  apply();
}
document.addEventListener("input", function (e) {
  if (e.target !== q) return;
  f.q = String(q.value || "").trim().toLowerCase();
  apply();
});
document.addEventListener("change", function (e) {
  if (e.target === sorter) sortBy(sorter.value);
});
document.addEventListener("keydown", function (e) {
  if (!q) return;
  if (e.key === "/" && e.target !== q && q.focus) { e.preventDefault(); q.focus(); }
  else if (e.key === "Escape" && e.target === q && q.value) { q.value = ""; f.q = ""; apply(); }
});

// ---- the action buttons ----
document.addEventListener("click", function (e) {
  var t = e.target && e.target.closest ? e.target : null;
  var fb = t ? t.closest("[data-filter]") : null;
  if (fb) { filter(fb); return; }
  var b = t ? t.closest("button[data-act]") : null;
  if (!b || b.disabled || !run[b.dataset.act]) return;
  var cell = b.closest(".act"), st = cell.querySelector(".st"), d = cell.dataset, act = b.dataset.act;
  var armed = b.dataset.armed === "1" && Date.now() < Number(b.dataset.until);
  var had = document.activeElement === b;
  if (b.dataset.confirm === "1" && !armed) {
    if (act !== "turndown") { arm(b, st, "Confirm: " + b.textContent, hints[act]); return; }
    busy(b, st, "looking up the release HolyArrs grabbed");
    grabbed(d).then(function (x) {
      if (!x.ok) {
        show(st, x);
        if (x.done) b.classList.add("done"); else back(b, had);
        return;
      }
      back(b, had);
      b.dataset.release = String(x.id);
      arm(b, st, "Confirm: turn down " + x.name, "press again: turns it down and searches, nothing is grabbed, your files stay");
    });
    return;
  }
  disarm(b);
  busy(b, st, "working");
  inflight++;
  run[act](d, b, st).then(function (x) {
    inflight--;
    show(st, x);
    if (!x.ok && !x.done) { back(b, had); return; }
    b.classList.add("done");
    var row = b.closest(".row"), held = b.closest(".gi");
    if (row) row.classList.add("actioned");
    if (held) {
      held.classList.add("actioned");
      // one way or another the download is settled: no second import
      Array.prototype.forEach.call(cell.querySelectorAll("button"), function (o) { o.disabled = true; });
    }
    // held downloads aren't findings: the page doesn't watch them
    if (x.ok && row && Number(d.album) > 0) pressed[Number(d.album)] = true;
  });
});

// ---- keeping up with pending re-checks ----
var since = document.querySelector(".since");
function say(text) {
  if (!since) return;
  since.textContent = since.textContent ? since.textContent + " " + text : text;
  since.hidden = false;
}
// watched: albums whose result is on its way (pending cards, fixes pressed here).
function watched() {
  var w = {};
  rows.forEach(function (r) { if (r.dataset.pending === "1") w[Number(r.dataset.album)] = true; });
  for (var k in pressed) w[Number(k)] = true;
  return Object.keys(w).map(Number).sort(function (a, b) { return a - b; });
}
function settling() {
  if (inflight > 0 || any(waiting)) return true;
  return Array.prototype.some.call(document.querySelectorAll("button"), function (b) { return b.dataset.armed === "1"; });
}
function tick() {
  var w = watched();
  if (!w.length) { setTimeout(tick, REFRESH); return; }
  if (Date.now() - opened >= STALE) {
    say("This page stops updating 9 minutes after it was opened: open it again to see newer results.");
    return;
  }
  if (settling()) { setTimeout(tick, REFRESH); return; }
  var st = {t: opened, r: f.result, tag: Object.keys(f.tag).filter(function (k) { return f.tag[k]; }),
    step: Object.keys(f.step).filter(function (k) { return f.step[k]; }), q: f.q, s: sorter ? sorter.value : "suggested",
    y: Number(window.scrollY) || 0, w: w};
  var h = "#mc=" + encodeURIComponent(JSON.stringify(st));
  try { window.history.replaceState(null, "", h); } catch (e) { window.location.hash = h; }
  window.location.reload();
}

// Put back what the page had before it reloaded itself.
if (saved.r) f.result = saved.r;
(saved.tag || []).forEach(function (k) { f.tag[k] = true; });
(saved.step || []).forEach(function (k) { f.step[k] = true; });
if (saved.q) { f.q = saved.q; if (q) q.value = saved.q; }
if (saved.s && orders[saved.s] && sorter) { sorter.value = saved.s; sortBy(saved.s); }
apply();
if (saved.y && window.scrollTo) window.scrollTo(0, saved.y);
if (saved.w && saved.w.length) {
  var fixed = 0, still = 0, wait = 0;
  saved.w.forEach(function (id) {
    var r = rows.filter(function (x) { return Number(x.dataset.album) === id; })[0];
    if (!r) { fixed++; return; }
    if (r.dataset.pending === "1") { wait++; return; }
    still++;
    r.classList.add("rechecked");
    var s2 = r.querySelector(".st");
    if (s2) { s2.textContent = "re-checked: still " + (r.dataset.result === "fail" ? "failed" : "unsure"); s2.className = "st"; }
  });
  var parts = [];
  if (fixed) parts.push(fixed + " fixed");
  if (still) parts.push(still + " still to look at");
  if (wait) parts.push(wait + " still waiting");
  if (parts.length) say("Since you pressed: " + parts.join(", ") + ".");
}
setTimeout(tick, REFRESH);
})`
