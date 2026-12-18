// pid1 Plan browser interface. Everything the program prints arrives as
// events; questions arrive as "ask" and are answered with POST /api/answer.
// All text is inserted as text nodes, never as HTML.
"use strict";

const $ = (id) => document.getElementById(id);

const S = {
  project: null,
  roadmap: [],
  headers: [],        // section titles seen in this run
  pending: null,      // the question being asked
  consoleOn: false,
  state: "running",
  result: null,
  reveal: null,       // a secret to show once
  latest: "",         // last line of activity, for the "working" view
  recent: [],         // recent log lines, for links on pause and done screens
  error: "",
  closed: false,
};

// ---------- DOM helpers ----------

function el(tag, attrs, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === "class") n.className = v;
    else if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else if (k === "text") n.textContent = v;
    else n.setAttribute(k, v === true ? "" : v);
  }
  for (const c of kids.flat()) {
    if (c === null || c === undefined || c === false) continue;
    n.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return n;
}

const URL_RE = /\bhttps?:\/\/[^\s<>"'`)\]]+/g;

// linkify returns nodes with URLs turned into links.
function linkify(text) {
  const out = [];
  let last = 0;
  for (const m of text.matchAll(URL_RE)) {
    let url = m[0].replace(/[.,;:]+$/, "");
    if (m.index > last) out.push(document.createTextNode(text.slice(last, m.index)));
    out.push(el("a", { href: url, target: "_blank", rel: "noopener noreferrer" }, url));
    last = m.index + url.length;
  }
  if (last < text.length) out.push(document.createTextNode(text.slice(last)));
  return out;
}

function urlsIn(text) {
  return [...text.matchAll(URL_RE)].map((m) => m[0].replace(/[.,;:]+$/, ""));
}

async function post(path, body) {
  const r = await fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Deployablerepo": "1" },
    body: JSON.stringify(body || {}),
  });
  if (!r.ok && r.status !== 204) {
    const msg = (await r.text()).trim();
    const e = new Error(msg || r.statusText);
    e.status = r.status;
    throw e;
  }
}

// ---------- activity log ----------

const logBox = () => $("log");
const ANSI_RE = /\x1b\[[0-9;?]*[ -\/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[()][A-Z0-9]/g;
const ICONS = { ok: "✓", warn: "!", fail: "✗", step: "→", info: "", answer: "?", create: "+" };
let pre = null, preText = "", heldCR = false;

function nearBottom(box) { return box.scrollHeight - box.scrollTop - box.clientHeight < 60; }
function keepBottom(box, stick) { if (stick) box.scrollTop = box.scrollHeight; }

function addLog(l) {
  const box = logBox();
  const stick = nearBottom(box);
  pre = null;
  let row;
  if (l.kind === "header") {
    row = el("div", { class: "row header" }, l.text);
    S.headers.push(l.text);
    S.recent = [];
  } else if (l.kind === "cmd") {
    row = el("div", { class: "row cmd" }, el("span", { class: "ic" }), el("code", {}, l.text));
  } else if (l.kind === "answer") {
    row = el("div", { class: "row answer" }, el("span", { class: "ic" }, "?"),
      el("span", {}, l.text + " → ", el("b", {}, l.value)));
  } else {
    row = el("div", { class: "row " + l.kind }, el("span", { class: "ic" }, ICONS[l.kind] || ""),
      el("span", {}, linkify(l.text)));
  }
  box.append(row);
  if (l.kind !== "answer") {
    S.latest = l.text;
    S.recent.push(l.text);
    if (S.recent.length > 60) S.recent.shift();
  }
  keepBottom(box, stick);
}

function addRaw(chunk) {
  const box = logBox();
  const stick = nearBottom(box);
  if (!pre) {
    pre = el("pre", {});
    preText = "";
    box.append(pre);
  }
  let t = (heldCR ? "\r" : "") + chunk.replace(ANSI_RE, "");
  heldCR = t.endsWith("\r");
  if (heldCR) t = t.slice(0, -1);
  t = t.replace(/\r\n/g, "\n");
  const parts = t.split("\r");
  preText += parts[0];
  for (let i = 1; i < parts.length; i++) {
    preText = preText.slice(0, preText.lastIndexOf("\n") + 1) + parts[i];
  }
  preText = preText.replace(/\n[ \t]*\n([ \t]*\n)+/g, "\n\n");
  if (preText.length > 120000) preText = preText.slice(-100000);
  pre.replaceChildren(...linkify(preText));
  pre.scrollTop = pre.scrollHeight;
  const lines = preText.split("\n").filter((x) => x.trim());
  if (lines.length) S.latest = lines[lines.length - 1].trim();
  for (const u of urlsIn(chunk)) S.recent.push(u);
  keepBottom(box, stick);
  if (S.consoleOn) watchPrompt();
}

// When a command asks for a password, hide what is typed.
let lastPrompt = "";
function watchPrompt() {
  const line = preText.slice(preText.lastIndexOf("\n") + 1);
  if (!line.trim() || line === lastPrompt) return;
  lastPrompt = line;
  setHidden(/(password|passphrase|secret|token)[^\n]*[:?]\s*$/i.test(line));
}

function setHidden(on) {
  $("console-hide").checked = on;
  $("console-input").type = on ? "password" : "text";
}

// ---------- roadmap ----------

function renderRoadmap() {
  const nav = $("roadmap");
  const steps = S.roadmap.map((s) => {
    const i = s.indexOf("|");
    return i < 0 ? { label: s, match: s } : { label: s.slice(0, i), match: s.slice(i + 1) };
  });
  if (!steps.length) {
    nav.replaceChildren(el("div", { class: "hint" }, S.headers.length ? "" : "Choose what to do to get started."),
      el("ol", {}, S.headers.slice(-8).map((h, i, a) =>
        el("li", { class: i === a.length - 1 && S.state !== "done" ? "current" : "done" },
          el("span", { class: "dot" }, i === a.length - 1 && S.state !== "done" ? String(i + 1) : "✓"), h))));
    return;
  }
  // The current step is the one the latest section belongs to (going back moves it back too).
  let cur = 0;
  for (let h = S.headers.length - 1; h >= 0; h--) {
    const i = steps.findIndex((s) => S.headers[h].startsWith(s.match));
    if (i >= 0) { cur = i; break; }
  }
  const finished = S.state === "done" && S.result && S.result.ok;
  nav.replaceChildren(el("ol", {}, steps.map((s, i) => {
    const done = finished || i < cur;
    const failed = S.state === "done" && !finished && !(S.result && S.result.stopped) && i === cur;
    return el("li", { class: done ? "done" : i === cur ? "current" : "" },
      el("span", { class: "dot" }, done ? "✓" : failed ? "!" : String(i + 1)), s.label);
  })));
}

// ---------- the main card ----------

function section() {
  return S.headers.length ? el("p", { class: "section" }, S.headers[S.headers.length - 1]) : null;
}

// splitLabel turns "Local only: run it in the background" into a title and description.
function splitLabel(o) {
  const i = o.indexOf(": ");
  if (i > 0 && i <= 48) return [o.slice(0, i), o.slice(i + 2)];
  const j = o.indexOf("  ");
  if (j > 0) return [o.slice(0, j), o.slice(j).trim()];
  const k = o.indexOf(" (");
  if (k > 0 && o.endsWith(")")) return [o.slice(0, k), o.slice(k + 2, -1)];
  return [o, ""];
}

let keyHandler = null;
function setKeys(fn) {
  if (keyHandler) document.removeEventListener("keydown", keyHandler);
  keyHandler = fn;
  if (fn) document.addEventListener("keydown", fn);
}

function errorLine() { return el("p", { class: "error", id: "q-error", role: "alert" }, S.error); }

async function answer(value, back) {
  const p = S.pending;
  if (!p) return;
  S.error = "";
  try {
    await post("/api/answer", back ? { id: p.id, value: "", back: true } : { id: p.id, value: String(value) });
    if (S.pending && S.pending.id === p.id) { S.pending = null; render(); }
  } catch (e) {
    if (e.status === 409) { S.pending = null; render(); return; }
    S.error = e.message;
    const er = $("q-error");
    if (er) er.textContent = S.error; else render();
  }
}

function renderQuestion(p) {
  const card = $("card");
  const kids = [section()];
  let focus = null;
  setKeys(null);

  switch (p.kind) {
    case "choose": {
      const def = parseInt(p.default || "0", 10);
      let parts = p.options.map(splitLabel);
      // "Generate: Password ..." x9: drop the repeated word and split again.
      const count = {};
      for (const [t] of parts) count[t] = (count[t] || 0) + 1;
      parts = parts.map(([t, d]) => (count[t] > 2 && d ? splitLabel(d) : [t, d]));
      const list = p.options.length > 6 || !parts.some((x) => x[1]);
      const buttons = parts.map(([t, d], i) =>
        el("button", { type: "button", class: "choice" + (i === def ? " default" : ""), onclick: () => answer(i) },
          el("span", { class: "t" }, t, i === def ? el("span", { class: "badge" }, "Suggested") : null,
            i < 9 ? el("span", { class: "key", "aria-hidden": "true" }, String(i + 1)) : null),
          d ? el("span", { class: "d" }, d) : null));
      kids.push(el("h1", {}, p.question), p.question === START_QUESTION ? welcome() : null,
        el("div", { class: "choices" + (list ? " list" : "") }, buttons), errorLine());
      focus = buttons[def] || buttons[0];
      setKeys((e) => {
        if (e.target.tagName === "INPUT" || e.metaKey || e.ctrlKey || e.altKey) return;
        const n = parseInt(e.key, 10);
        if (n >= 1 && n <= Math.min(9, p.options.length)) { e.preventDefault(); answer(n - 1); }
      });
      break;
    }
    case "radio": {
      const def = parseInt(p.default || "0", 10);
      const name = "radio-" + p.id;
      const inputs = p.options.map((o, i) => el("input", { type: "radio", name, value: String(i), id: name + "-" + i }));
      inputs[def >= 0 && def < inputs.length ? def : 0].checked = true;
      const rows = p.options.map((o, i) =>
        el("label", { class: "radio", for: name + "-" + i }, inputs[i],
          el("span", { class: "radio-text" },
            el("span", { class: "t" }, o),
            p.details && p.details[i] ? el("span", { class: "path" }, p.details[i]) : null)));
      const submit = (e) => {
        e.preventDefault();
        const picked = inputs.findIndex((x) => x.checked);
        answer(picked < 0 ? def : picked);
      };
      kids.push(el("h1", {}, p.question),
        el("form", { onsubmit: submit },
          el("fieldset", { class: "radios" }, el("legend", { class: "visually-hidden" }, p.question), rows),
          errorLine(),
          el("div", { class: "actions" }, el("button", { type: "submit" }, "Continue"))));
      focus = inputs.find((x) => x.checked);
      break;
    }
    case "checklist": {
      const steps = el("ol", { class: "cl-steps" }, p.steps.map((t, i) => {
        const done = p.done && p.done[i];
        const cls = done ? "done" : i === p.current ? "current" : "";
        return el("li", { class: cls }, el("span", { class: "dot" }, done ? "✓" : String(i + 1)), el("span", {}, t));
      }));
      const buttons = p.options.map((o, i) =>
        el("button", { type: "button", class: i === 0 ? "" : /^Stop/.test(o) ? "ghost" : "secondary", onclick: () => answer(i) }, o));
      let host = "";
      try { host = p.link ? new URL(p.link).host : ""; } catch {}
      kids.push(
        el("p", { class: "section" }, p.question + " · step " + (p.current + 1) + " of " + p.steps.length),
        el("div", { class: "cl" }, steps,
          el("div", { class: "cl-body" },
            el("h1", {}, p.steps[p.current]),
            el("ul", { class: "cl-lines" }, (p.lines || []).map((l) => el("li", {}, linkify(l)))),
            p.link ? el("a", { class: "cl-link", href: p.link, target: "_blank", rel: "noopener noreferrer" },
              "Open " + host + " ↗") : null,
            p.code ? codeBlock(p.code) : null,
            p.note ? el("p", { class: "cl-note", role: "alert" }, p.note) : null,
            el("div", { class: "actions" }, buttons), errorLine())));
      focus = buttons[0];
      // The section label is already in the checklist header.
      kids[0] = null;
      break;
    }
    case "confirm": {
      const yesDefault = p.default === "yes";
      const yes = el("button", { type: "button", class: yesDefault ? "" : "secondary", onclick: () => answer("yes") }, "Yes");
      const no = el("button", { type: "button", class: yesDefault ? "secondary" : "", onclick: () => answer("no") }, "No");
      kids.push(el("h1", {}, p.question), el("div", { class: "actions" }, yes, no), errorLine());
      focus = yesDefault ? yes : no;
      setKeys((e) => {
        if (e.target.tagName === "INPUT" || e.metaKey || e.ctrlKey || e.altKey) return;
        if (e.key === "y" || e.key === "Y") answer("yes");
        if (e.key === "n" || e.key === "N") answer("no");
      });
      break;
    }
    case "secret": {
      const a = el("input", { type: "password", autocomplete: "new-password", "aria-label": p.question });
      const b = el("input", { type: "password", autocomplete: "new-password", "aria-label": "Confirm " + p.question });
      const submit = (e) => {
        e.preventDefault();
        if (!a.value) { S.error = "The value can't be empty."; $("q-error").textContent = S.error; return; }
        if (a.value !== b.value) { S.error = "The two entries don't match."; $("q-error").textContent = S.error; b.select(); return; }
        const v = a.value;
        a.value = b.value = "";
        answer(v);
      };
      kids.push(el("h1", {}, "Enter " + p.question),
        el("p", { class: "sub" }, "It isn't shown, logged or saved in your project."),
        el("form", { onsubmit: submit },
          el("div", { class: "field-label" }, "Value"), a,
          el("div", { class: "field-label" }, "Type it again"), b,
          errorLine(),
          el("div", { class: "actions" }, el("button", { type: "submit" }, "Save secret"))));
      focus = a;
      break;
    }
    case "pause": {
      const links = [...new Set(S.recent.flatMap(urlsIn))].slice(-3);
      const btn = el("button", { type: "button", onclick: () => answer("") }, "Continue");
      kids.push(el("h1", {}, p.question),
        links.length ? el("div", { class: "links" }, links.map((u) =>
          el("a", { href: u, target: "_blank", rel: "noopener noreferrer" }, u, el("span", {}, "Open ↗")))) : null,
        el("div", { class: "actions" }, btn), errorLine());
      focus = btn;
      break;
    }
    default: { // text, required, int
      const input = el("input", {
        type: "text", value: p.default || "", spellcheck: "false", "aria-label": p.question,
        inputmode: p.kind === "int" ? "numeric" : null,
      });
      const submit = (e) => {
        e.preventDefault();
        const v = input.value.trim();
        if (p.kind === "required" && !v && !p.default) { S.error = "An answer is needed."; $("q-error").textContent = S.error; return; }
        if (p.kind === "int" && v && !/^-?\d+$/.test(v)) { S.error = "Enter a whole number."; $("q-error").textContent = S.error; return; }
        answer(v);
      };
      const optional = p.kind === "text" && !p.default;
      kids.push(el("h1", {}, p.question),
        el("form", { onsubmit: submit }, input, errorLine(),
          el("div", { class: "actions" },
            el("button", { type: "submit" }, "Continue"),
            optional ? el("span", { class: "sub", style: null }, "Leave blank to skip.") : null)));
      focus = input;
    }
  }
  if (p.back) {
    // Back to the previous question (or the previous step) with its answer kept as the suggestion.
    kids.unshift(el("button", { type: "button", class: "ghost back", onclick: () => answer("", true) }, "← Back"));
  }
  card.replaceChildren(...kids.filter(Boolean));
  if (focus) {
    focus.focus({ preventScroll: true });
    if (focus.select && focus.type === "text") focus.select();
  }
}

// codeBlock shows text to copy, with a Copy button.
function codeBlock(text) {
  const btn = el("button", { type: "button", class: "secondary copy", onclick: async () => {
    try { await navigator.clipboard.writeText(text); btn.textContent = "Copied"; } catch { btn.textContent = "Select and copy"; }
  } }, "Copy");
  return el("div", { class: "code-box" }, el("pre", {}, text), btn);
}

function renderWorking() {
  setKeys(null);
  $("card").replaceChildren(...[section(),
    el("div", { class: "working" }, el("div", { class: "spinner", "aria-hidden": "true" }),
      el("div", {}, el("strong", {}, S.consoleOn ? "Waiting for the command below" : "Working…"),
        el("div", { class: "latest" }, S.latest || "Starting")))].filter(Boolean));
}

// welcome introduces pid1 Plan above the start menu (the terminal prints
// the same promise: internal/wizard Welcome).
function welcome() {
  return el("div", { class: "welcome" },
    el("p", {}, "Built something with an AI assistant and want it online? You don't need to be an infrastructure engineer: this walks you through it, one question at a time."),
    el("ul", {},
      el("li", {}, "Every step says what it's for, and suggests a choice when you're not sure."),
      el("li", {}, "Changed your mind? Go back at any time."),
      el("li", {}, "Nothing that costs money is created until you've seen the plan and said yes."),
      el("li", {}, "Whenever anything is about to be created, even something free, you're told first, along with whether it can cost money."),
      el("li", {}, "Passwords and keys are never written into files or your code.")));
}

// assistantReport is what "Copy for your AI assistant" copies: the error and
// the end of the activity log, which never contains secret values.
function assistantReport(r) {
  const log = $("log").innerText.split("\n").filter((l) => l.trim()).slice(-80).join("\n");
  const step = S.headers.length ? S.headers[S.headers.length - 1] : "";
  return [
    "I'm deploying my app with pid1 Plan (https://plan.pid1.io) and it stopped with an error.",
    "Please explain what went wrong in plain words and what I should do next. If the fix is in my app's code, show me the change.",
    "",
    "Project: " + ($("project").innerText || "unknown"),
    step ? "Step: " + step : null,
    "Error: " + (r.error || "unknown"),
    "",
    "The end of the activity log:",
    log,
  ].filter((l) => l !== null).join("\n");
}

function renderDone() {
  setKeys(null);
  const r = S.result || { ok: true };
  const seen = new Set();
  const links = [];
  for (const line of S.recent) {
    for (const u of urlsIn(line)) {
      if (seen.has(u) || /console\.|portal\.azure|docs\.|github\.com|go\.dev/.test(u)) continue;
      seen.add(u);
      const label = line.slice(0, line.indexOf(u)).replace(/[:\s]+$/, "").trim();
      links.push({ u, label });
    }
  }
  const again = el("button", { type: "button", class: r.ok || r.stopped ? null : "secondary", onclick: () => post("/api/restart").catch(() => {}) }, "Start over");
  const quit = el("button", { type: "button", class: "secondary", onclick: quitApp }, "Quit");
  if (r.stopped) {
    $("card").replaceChildren(
      el("div", { class: "done-icon paused" }, "❚❚"),
      el("h1", {}, "Paused"),
      el("p", { class: "sub" }, "Take your time. Steps you've finished are remembered: when you come back, Start over skips straight past them."),
      el("div", { class: "actions" }, again, quit));
    return;
  }
  $("card").replaceChildren(...[
    el("div", { class: "done-icon " + (r.ok ? "ok" : "bad") }, r.ok ? "✓" : "!"),
    el("h1", {}, r.ok ? "It's running 🎉" : "Something got stuck. That's normal, and fixable"),
    r.ok ? null : el("pre", { class: "errtext" }, r.error || "Unknown error"),
    r.ok && links.length ? el("div", { class: "links" }, links.slice(0, 6).map(({ u, label }) =>
      el("a", { href: u, target: "_blank", rel: "noopener noreferrer" },
        el("strong", {}, u), el("span", {}, (label ? label + " · " : "") + "Open ↗")))) : null,
    r.ok ? null : el("p", { class: "sub" }, "The activity log below has the details. Once it's fixed, start over: everything already set up is found and reused, so you won't pay for anything twice."),
    r.ok ? null : el("p", { class: "tip" }, "Not sure what it means? Copy it for your AI assistant: it gets the error and the end of the log (secrets are never in the log), with a request to explain it and suggest a fix. Skim it before you paste."),
    el("div", { class: "actions" }, r.ok ? null : assistantButton(r), again, quit)].filter(Boolean));
}

function assistantButton(r) {
  const btn = el("button", { type: "button", onclick: async () => {
    try { await navigator.clipboard.writeText(assistantReport(r)); btn.textContent = "Copied: paste it into your assistant"; }
    catch { btn.textContent = "Couldn't copy: select the log below instead"; }
  } }, "Copy for your AI assistant");
  return btn;
}

function renderReveal() {
  const r = S.reveal;
  const code = el("code", {}, r.value);
  const copy = el("button", { type: "button", class: "secondary", onclick: async () => {
    try { await navigator.clipboard.writeText(r.value); copy.textContent = "Copied"; } catch { copy.textContent = "Select and copy"; }
  } }, "Copy");
  $("card").replaceChildren(
    el("p", { class: "section" }, "Secret"),
    el("h1", {}, r.name),
    el("div", { class: "secret-box" }, code, copy),
    el("p", { class: "notice" }, "Shown once. It isn't kept in the activity log and won't be shown again."),
    el("div", { class: "actions" }, el("button", { type: "button", onclick: () => { S.reveal = null; render(); } }, "I've saved it")));
}

function renderClosed() {
  setKeys(null);
  $("console").hidden = true;
  $("card").replaceChildren(el("h1", {}, "pid1 Plan has closed"),
    el("p", { class: "sub" }, "You can close this tab. Run pid1plan again to come back."));
}

let shownQuestion = null; // don't redraw a question the user may be typing into

// The start menu's question. The "how pid1 Plan works" simulations are shown
// only while it's asked (internal/wizard Menu asks it).
const START_QUESTION = "What would you like to do?";

function render() {
  HowItWorks.set($("how-slot"), !S.closed && !S.reveal && !!S.pending && S.pending.question === START_QUESTION);
  if (S.closed) return renderClosed();
  renderRoadmap();
  $("console").hidden = !S.consoleOn;
  if (S.pending && !S.reveal) {
    if (shownQuestion === S.pending.id) return;
    shownQuestion = S.pending.id;
    return renderQuestion(S.pending);
  }
  shownQuestion = null;
  if (S.reveal) renderReveal();
  else if (S.state === "done") renderDone();
  else renderWorking();
}

function renderProject() {
  const p = S.project;
  if (!p) return;
  $("project").replaceChildren(el("b", {}, p.name), " · ", p.kind + " project in ", el("span", { class: "mono" }, p.dir));
}

// ---------- events ----------

function resetView() {
  logBox().replaceChildren();
  pre = null; preText = ""; heldCR = false; lastPrompt = "";
  S.headers = []; S.recent = []; S.latest = ""; S.roadmap = []; S.pending = null; S.result = null; S.error = "";
}

function handle(e, live) {
  switch (e.type) {
    case "snapshot": {
      const d = e.data;
      resetView();
      S.project = d.project;
      renderProject();
      for (const h of d.history || []) handle(h, false);
      S.roadmap = d.roadmap || [];
      S.pending = d.pending;
      S.consoleOn = d.console;
      S.state = d.state;
      S.result = d.result;
      shownQuestion = null;
      render();
      return;
    }
    case "log": addLog(e.data); break;
    case "raw": addRaw(e.data); break;
    case "roadmap": S.roadmap = e.data || []; break;
    case "ask": S.pending = e.data; S.error = ""; break;
    case "answered": if (S.pending && S.pending.id === e.data) S.pending = null; break;
    case "console":
      S.consoleOn = e.data;
      lastPrompt = "";
      if (e.data) { setHidden(false); setTimeout(() => $("console-input").focus(), 0); }
      break;
    case "state": S.state = e.data.state; S.result = e.data.result; break;
    case "reveal": S.reveal = e.data; break;
    case "reset": resetView(); break;
  }
  if (live) render();
}

function connect() {
  const es = new EventSource("/api/events");
  es.onopen = () => { $("conn").hidden = true; };
  es.onmessage = (m) => handle(JSON.parse(m.data), true);
  es.onerror = () => {
    if (S.closed) { es.close(); return; }
    $("conn").hidden = false;
  };
}

async function quitApp() {
  const busy = !S.pending && S.state !== "done";
  if (!confirm(busy ? "A step is still running. Quit anyway? It will stop partway; running it again picks up where it left off." : "Quit pid1 Plan?")) return;
  try { await post("/api/quit"); } catch {}
  S.closed = true;
  render();
}

document.addEventListener("DOMContentLoaded", () => {
  $("quit").addEventListener("click", quitApp);
  $("console-cancel").addEventListener("click", () => post("/api/input", { eof: true }).catch(() => {}));
  $("console-hide").addEventListener("change", (e) => setHidden(e.target.checked));
  $("console-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const input = $("console-input");
    const hidden = input.type === "password";
    const text = input.value;
    input.value = "";
    try { await post("/api/input", { text, hidden }); } catch (err) { S.latest = err.message; render(); }
    if (hidden) setHidden(false);
    lastPrompt = "";
  });
  render();
  connect();
});
