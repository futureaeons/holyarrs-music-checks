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
// The filters (result, problem, next step, name, order) only show and hide
// the cards the plugin wrote; they keep no state between openings (the
// frame's origin is opaque, so it has no storage).
//
// The frame can't show alert/confirm (no allow-modals), so a button that
// changes HolyArrs' choices asks for a second press instead. It must hold no
// "</": it is written inside <script>. Tested under node by
// testdata/page_bridge.js against the real page.
const pageScript = `(function () {
"use strict";
var opened = Date.now(), seq = 0, waiting = {};
var STALE = 9 * 60 * 1000, ARMED = 15000, NOANSWER = 30000;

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

var run = {
  recheck: function (d) {
    if (Date.now() - opened > STALE) return Promise.resolve(result(false, "this page is over 10 minutes old: open it again, then press Re-check"));
    return new Promise(function (resolve) {
      var img = new Image();
      img.onload = function () { resolve(result(true, "re-check queued: open this page again in a few minutes for the result")); };
      // HolyArrs answers page files with Cross-Origin-Resource-Policy:
      // same-origin and this frame's origin is opaque, so the browser hides
      // even a good answer: onerror can't tell queued from refused. The
      // page shows "Re-check queued." once it's opened again.
      img.onerror = function () { resolve(result(true, "re-check sent: open this page again in a minute or two to see it")); };
      img.src = "recheck/" + d.album + ".svg?t=" + Date.now();
    });
  },
  rescan: function (d) {
    return call("POST", "/api/v1/titles/" + d.artist + "/rescan").then(function (r) {
      return answer(r, "rescan queued in HolyArrs" + (r.body && r.body.job_id ? " (job " + r.body.job_id + ")" : "") + "; Re-check once it has run");
    });
  },
  search: function (d) {
    return call("POST", "/api/v1/titles/" + d.artist + "/search", {choose: false, album_id: Number(d.album)}).then(function (r) {
      return answer(r, "search queued; nothing is grabbed. Pick a release on the album's page in HolyArrs");
    });
  },
  pressing: function (d) {
    return call("PUT", "/api/v1/albums/" + d.album, {pressing_id: Number(d.pressing)}).then(function (r) {
      return answer(r, "pressing chosen; now Rescan so the files link to it");
    });
  },
  turndown: function (d, b) {
    var reason = ("Music Checks: " + (d.why || "")).slice(0, 480);
    return call("POST", "/api/v1/releases/" + b.dataset.release + "/turn-down", {reason: reason}).then(function (r) {
      return answer(r, "release turned down; Search to look for another");
    });
  }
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
    if (!best) return result(false, "HolyArrs has no grabbed release for this album (it may have come from Lidarr or a by-hand import)");
    return {ok: true, id: best.id, name: String(best.name || "release " + best.id)};
  });
}

function show(st, x) { st.textContent = x.text; st.className = "st " + (x.ok ? "ok" : "err"); }
function busy(b, st, text) { b.disabled = true; st.textContent = text; st.className = "st"; }
function disarm(b) {
  if (b.dataset.armed !== "1") return;
  b.dataset.armed = "";
  b.textContent = b.dataset.label;
}
function arm(b, st, label) {
  if (b.dataset.armed !== "1") b.dataset.label = b.textContent;
  b.dataset.armed = "1";
  b.dataset.until = String(Date.now() + ARMED);
  b.textContent = label;
  st.textContent = "press again to confirm";
  st.className = "st";
  setTimeout(function () {
    if (b.dataset.armed === "1" && Date.now() >= Number(b.dataset.until)) { disarm(b); st.textContent = ""; }
  }, ARMED);
}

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
  newest: function (a, b) { return newest(a, b); },
  artist: function (a, b) { return String(a.dataset.name).localeCompare(String(b.dataset.name)) || newest(a, b); }
};
function rank(r) { return r.dataset.step === "pressing" ? 0 : r.dataset.result === "unsure" ? 1 : 2; }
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
  if (b.dataset.confirm === "1" && !armed) {
    if (act !== "turndown") { arm(b, st, "Confirm: " + b.textContent); return; }
    busy(b, st, "looking up the release HolyArrs grabbed");
    grabbed(d).then(function (x) {
      b.disabled = false;
      if (!x.ok) { show(st, x); return; }
      b.dataset.release = String(x.id);
      arm(b, st, "Confirm: turn down " + x.name);
    });
    return;
  }
  disarm(b);
  busy(b, st, "working");
  run[act](d, b).then(function (x) {
    show(st, x);
    if (!x.ok) { b.disabled = false; return; }
    b.classList.add("done");
    var row = b.closest(".row");
    if (row) row.classList.add("actioned");
  });
});
apply();
})();`
