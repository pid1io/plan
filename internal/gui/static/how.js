// how.js: the animated "how it works" diagram on the start page (and the
// project's demo page). Two simulations, each started by a button:
//   - deploy to the cloud: only pid1 Plan at first; each part it
//     contacts (the cloud account, the secret manager, the server, DNS,
//     Let's Encrypt) forms as the request reaches it;
//   - a user request: DNS lookup, certificate check, the encrypted
//     connection, the request and the response.
// All text is set with text nodes; nothing here comes from the user.
"use strict";

window.HowItWorks = (function () {
  const NS = "http://www.w3.org/2000/svg";
  const DOMAIN = "app.example.com";
  const IP = "203.0.113.7";

  function svg(tag, attrs, ...kids) {
    const n = document.createElementNS(NS, tag);
    for (const [k, v] of Object.entries(attrs || {})) if (v !== null && v !== undefined) n.setAttribute(k, v);
    for (const c of kids.flat()) if (c !== null && c !== undefined) n.append(c instanceof Node ? c : document.createTextNode(String(c)));
    return n;
  }
  function html(tag, attrs, ...kids) {
    const n = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v === null || v === undefined || v === false) continue;
      if (k === "class") n.className = v;
      else if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
      else n.setAttribute(k, v === true ? "" : v);
    }
    for (const c of kids.flat()) if (c !== null && c !== undefined) n.append(c instanceof Node ? c : document.createTextNode(String(c)));
    return n;
  }

  // ---------- layouts ----------
  // Boxes are [x, y, w, h]. Points are where packets start, stop and turn.
  // Edges are the faint lines between parts: the parts they join, and the
  // points along them. The cloud account and the visitor share a place:
  // only one of them is in each simulation.
  const LAYOUTS = {
    wide: {
      view: [800, 360],
      nodes: {
        dr: [30, 25, 175, 78], vault: [312, 25, 176, 78], ca: [595, 25, 175, 78],
        dns: [312, 168, 176, 64], cloud: [30, 255, 175, 78], visitor: [30, 255, 175, 78],
        server: [555, 145, 215, 175], caddy: [570, 198, 90, 100], app: [666, 198, 90, 100],
      },
      pts: {
        drOut: [205, 92], serverIn: [555, 172], drVault: [205, 56], vaultIn: [312, 56],
        drCloud: [117, 103], cloudIn: [117, 255], cloudOut: [205, 295], serverCloud: [555, 295],
        drDns: [190, 103], dnsIn: [312, 200],
        vaultOut: [445, 103], serverVault: [600, 145], caOut: [690, 103], serverCa: [690, 145],
        caddy: [615, 224], app: [711, 224], caddyIn: [570, 266], serverMid: [662, 222],
        visitorDns: [205, 278], visitorOut: [205, 306],
      },
      edges: {
        ssh: [["dr", "server"], ["drOut", "serverIn"]],
        put: [["dr", "vault"], ["drVault", "vaultIn"]],
        drcloud: [["dr", "cloud"], ["drCloud", "cloudIn"]],
        cs: [["cloud", "server"], ["cloudOut", "serverCloud"]],
        drdns: [["dr", "dns"], ["drDns", "dnsIn"]],
        sv: [["vault", "server"], ["vaultOut", "serverVault"]],
        ca: [["ca", "server"], ["caOut", "serverCa"]],
        vd: [["visitor", "dns"], ["visitorDns", "dnsIn"]],
        vs: [["visitor", "server"], ["visitorOut", "caddyIn"]],
      },
      lock: [388, 287],
      pad: [12, 42], // icon and text, from a box's left edge
    },
    narrow: {
      view: [360, 462],
      nodes: {
        dr: [15, 15, 155, 62], vault: [190, 15, 155, 62],
        cloud: [15, 100, 140, 58], ca: [210, 100, 135, 58],
        server: [15, 190, 330, 160], caddy: [30, 258, 145, 76], app: [190, 258, 140, 76],
        visitor: [15, 385, 160, 62], dns: [190, 385, 155, 62],
      },
      pts: {
        drOut: [165, 77], serverIn: [165, 190], drVault: [170, 46], vaultIn: [190, 46],
        drCloud: [85, 77], cloudIn: [85, 100], cloudOut: [85, 158], serverCloud: [85, 190],
        drDns: [15, 40], g1: [7, 40], g2: [7, 368], g3: [267, 368], dnsTop: [267, 385],
        vaultOut: [200, 77], serverVault: [200, 190], caOut: [277, 158], serverCa: [277, 190],
        caddy: [102, 282], app: [260, 282], caddyIn: [95, 350], serverMid: [200, 240],
        visitorDns: [175, 416], dnsIn: [190, 416], visitorOut: [95, 385],
      },
      edges: {
        ssh: [["dr", "server"], ["drOut", "serverIn"]],
        put: [["dr", "vault"], ["drVault", "vaultIn"]],
        drcloud: [["dr", "cloud"], ["drCloud", "cloudIn"]],
        cs: [["cloud", "server"], ["cloudOut", "serverCloud"]],
        drdns: [["dr", "dns"], ["drDns", "g1", "g2", "g3", "dnsTop"]],
        sv: [["vault", "server"], ["vaultOut", "serverVault"]],
        ca: [["ca", "server"], ["caOut", "serverCa"]],
        vd: [["visitor", "dns"], ["visitorDns", "dnsIn"]],
        vs: [["visitor", "server"], ["visitorOut", "caddyIn"]],
      },
      lock: [95, 367],
      pad: [8, 32],
    },
  };

  const PARTS = {
    dr: ["pid1plan", "on your computer", "laptop"],
    cloud: ["Cloud account", "makes servers", "cloud"],
    vault: ["Secret manager", "AWS, Google or Azure", "vault"],
    ca: ["Let's Encrypt", "certificates", "cert"],
    dns: ["DNS", "names → addresses", "globe"],
    visitor: ["A visitor", "browser or phone", "browser"],
    server: ["Your server", "", "server"],
    caddy: ["Caddy", "HTTPS · 443"],
    app: ["Your app", "your code"],
  };
  const ORDER = ["server", "dr", "cloud", "visitor", "vault", "ca", "dns", "caddy", "app"];

  // ---------- the simulations ----------
  // A step: t title, d text, on parts to highlight, edge the line in use,
  // legs the packet's moves, form parts that appear with the step (a leg's
  // own form appear as it sets off), secure the visitor's connection is
  // encrypted. A leg moves along an edge (e; back to go the other way) or
  // through points (p), with a label.
  const SCENES = {
    deploy: {
      button: "Simulate deploy to the cloud",
      base: ["dr"],
      steps: [
        { t: "pid1plan", d: "You run pid1plan on your computer and answer a few questions: where to host, the server's size, the domain and the names of the secrets. Nothing exists in the cloud yet.", on: ["dr"] },
        { t: "Sign in and set a budget", d: "It checks your sign-in to the cloud account, and sets up a monthly budget alert before it creates anything that costs money.", on: ["dr", "cloud"], edge: "drcloud",
          legs: [{ e: "drcloud", label: "sign in", form: ["cloud"] }, { e: "drcloud", back: true, label: "OK" }] },
        { t: "Store the secrets", d: "You type or generate each password and key. They go into the cloud's secret manager, never into your project's files.", on: ["dr", "vault"], edge: "put",
          legs: [{ e: "put", label: "secrets", form: ["vault"] }] },
        { t: "Create the server", d: "The cloud creates a Linux server with a fixed IP address and a firewall that lets in only web traffic and SSH. The server gets its own identity, which can read only this app's secrets.", on: ["dr", "cloud", "server"], edge: "cs",
          legs: [{ e: "drcloud", label: "create server" }, { e: "cs", label: "boot", form: ["server"] }] },
        { t: "Point the domain at it", d: "It adds a DNS record, so " + DOMAIN + " leads to the server's address, " + IP + ".", on: ["dr", "dns"], edge: "drdns",
          legs: [{ e: "drdns", label: "DNS record", form: ["dns"] }] },
        { t: "Install the app", d: "Over SSH, it uploads your app and installs Caddy for HTTPS, plus a service that starts the app at boot and restarts it if it crashes.", on: ["dr", "server", "caddy", "app"], edge: "ssh",
          legs: [{ p: ["drOut", "serverIn", "serverMid"], label: "SSH: app + Caddy", form: ["caddy", "app"] }] },
        { t: "Get a certificate", d: "Caddy asks Let's Encrypt for a certificate, which proves this server really is " + DOMAIN + ".", on: ["caddy", "ca"], edge: "ca",
          legs: [{ p: ["caddy", "caOut"], label: "request", form: ["ca"] }, { p: ["caOut", "caddy"], label: "certificate" }] },
        { t: "The app reads its secrets", d: "As the app starts, the server reads its secrets from the secret manager with its own identity and hands them to the app. They're never written to its disk, and a replaced server reads the same values.", on: ["app", "vault"], edge: "sv",
          legs: [{ p: ["app", "vaultOut"], label: "read" }, { p: ["vaultOut", "app"], label: "secrets" }] },
        { t: "Deployed", d: "pid1 Plan checks that https://" + DOMAIN + " answers, and shows you the address. The app is live.", on: ["dr", "server", "caddy", "app"], edge: "ssh",
          legs: [{ p: ["drOut", "serverIn", "caddy"], label: "https check" }, { p: ["caddy", "serverIn", "drOut"], label: "200 OK" }] },
      ],
    },
    request: {
      button: "Simulate a user request",
      base: ["vault", "ca", "dns", "server", "caddy", "app"],
      steps: [
        { t: "A visitor opens the site", d: "Someone types https://" + DOMAIN + " into their browser.", on: ["visitor"], form: ["visitor"] },
        { t: "DNS lookup", d: "The browser asks DNS where " + DOMAIN + " is, and gets back the server's address.", on: ["visitor", "dns"], edge: "vd",
          legs: [{ e: "vd", label: DOMAIN + "?" }, { e: "vd", back: true, label: IP }] },
        { t: "Certificate check", d: "The browser connects to the server on port 443. Caddy sends its certificate, and the browser checks that it's for " + DOMAIN + " and signed by Let's Encrypt, which it trusts.", on: ["visitor", "caddy"], edge: "vs",
          legs: [{ p: ["visitorOut", "caddy"], label: "hello" }, { p: ["caddy", "visitorOut"], label: "certificate" }] },
        { t: "A secure connection", d: "The browser and Caddy agree on encryption keys. From now on everything between them is encrypted: nobody in between can read or change it.", on: ["visitor", "caddy"], edge: "vs", secure: true },
        { t: "The request", d: "The browser sends its request through the encrypted connection. Caddy decrypts it and passes it to your app.", on: ["visitor", "caddy", "app"], edge: "vs", secure: true,
          legs: [{ p: ["visitorOut", "caddy"], label: "GET /" }, { p: ["caddy", "app"], label: "GET /" }] },
        { t: "The response", d: "Your app answers. Caddy encrypts the response and sends it back, and the page appears.", on: ["visitor", "caddy", "app"], edge: "vs", secure: true,
          legs: [{ p: ["app", "caddy"], label: "200 OK" }, { p: ["caddy", "visitorOut"], label: "200 OK" }] },
      ],
    },
  };

  const LEG_MS = 1100;
  const PAUSE_MS = 250;
  const READ_MS = 3600;
  const reduced = window.matchMedia("(prefers-reduced-motion: reduce)");

  // formsOf lists the parts that appear at a step.
  function formsOf(s) { return [...(s.form || []), ...(s.legs || []).flatMap((l) => l.form || [])]; }

  // shownAfter is the set of parts present once steps 0..i have run.
  function shownAfter(sc, i) {
    const set = new Set(sc.base);
    sc.steps.slice(0, i + 1).forEach((s) => formsOf(s).forEach((n) => set.add(n)));
    return set;
  }

  // ---------- drawing ----------

  function icon(kind, x, y) {
    const g = svg("g", { class: "how-icon", transform: `translate(${x} ${y})` });
    switch (kind) {
      case "laptop": g.append(svg("rect", { x: 2, y: 3, width: 16, height: 11, rx: 1.5 }), svg("path", { d: "M0 17h20" })); break;
      case "cloud": g.append(svg("path", { d: "M5.5 16h9.5a4 4 0 0 0 .4-8 5.5 5.5 0 0 0-10.6 1.4A3.3 3.3 0 0 0 5.5 16z" })); break;
      case "vault": g.append(svg("rect", { x: 1, y: 2, width: 18, height: 16, rx: 2 }), svg("circle", { cx: 10, cy: 10, r: 4 }), svg("path", { d: "M10 6v1.5M10 12.5V14M6 10h1.5M12.5 10H14" })); break;
      case "cert": g.append(svg("circle", { cx: 10, cy: 8, r: 6 }), svg("path", { d: "M6.5 13l-2 6 3.5-1.5 2 2.5M13.5 13l2 6-3.5-1.5-2 2.5" })); break;
      case "globe": g.append(svg("circle", { cx: 10, cy: 10, r: 8 }), svg("ellipse", { cx: 10, cy: 10, rx: 3.5, ry: 8 }), svg("path", { d: "M2 10h16" })); break;
      case "browser": g.append(svg("rect", { x: 1, y: 2, width: 18, height: 16, rx: 2 }), svg("path", { d: "M1 6.5h18" }), svg("circle", { cx: 4, cy: 4.3, r: .6 }), svg("circle", { cx: 6.2, cy: 4.3, r: .6 })); break;
      case "server": g.append(svg("rect", { x: 2, y: 1, width: 16, height: 8, rx: 1.5 }), svg("rect", { x: 2, y: 11, width: 16, height: 8, rx: 1.5 }), svg("circle", { cx: 5.5, cy: 5, r: .8 }), svg("circle", { cx: 5.5, cy: 15, r: .8 })); break;
    }
    return g;
  }

  function lockIcon(x, y) {
    return svg("g", { class: "how-lock", transform: `translate(${x - 11} ${y - 12})` },
      svg("rect", { x: 0, y: 9, width: 22, height: 15, rx: 3 }),
      svg("path", { d: "M5 9V6.5a6 6 0 0 1 12 0V9", fill: "none" }));
  }

  function drawNode(id, box, pad) {
    const [x, y, w, h] = box;
    const [ix, tx] = pad;
    const [title, sub, ic] = PARTS[id];
    const g = svg("g", { class: "how-node gone" + (id === "caddy" || id === "app" ? " how-part" : ""), "data-id": id });
    g.append(svg("rect", { x, y, width: w, height: h, rx: id === "server" ? 14 : 10 }));
    if (id === "server") {
      g.append(icon(ic, x + 14, y + 12), svg("text", { x: x + 42, y: y + 27, class: "how-title" }, title));
    } else if (!ic) { // caddy, app: centered
      // Text sits low, leaving room above it for the packet labels.
      g.append(svg("text", { x: x + w / 2, y: y + h - 30, class: "how-title", "text-anchor": "middle" }, title),
        svg("text", { x: x + w / 2, y: y + h - 13, class: "how-sub", "text-anchor": "middle" }, sub));
    } else {
      g.append(icon(ic, x + ix, y + h / 2 - 10),
        svg("text", { x: x + tx, y: y + h / 2 - 3, class: "how-title" }, title),
        svg("text", { x: x + tx, y: y + h / 2 + 14, class: "how-sub" }, sub));
    }
    return g;
  }

  // ---------- the widget ----------

  let root = null, stage = null, caption = null, controls = null, dotsBox = null, dots = [];
  const sceneButtons = {};
  let layoutName = "", L = null, sceneName = "deploy", step = 0, playing = false, visible = false, timer = 0, runId = 0;
  let packet = null, svgEl = null;
  const scene = () => SCENES[sceneName];

  function build(container) {
    stage = html("div", { class: "how-stage" });
    const title = html("p", { class: "how-step-title" });
    const text = html("p", { class: "how-step-text" });
    const count = html("span", { class: "how-count" });
    caption = { title, text, count, box: html("div", { class: "how-caption" }, html("div", { class: "how-caption-head" }, count, title), text) };
    for (const [name, s] of Object.entries(SCENES)) {
      sceneButtons[name] = html("button", { type: "button", class: "how-scene", onclick: () => run(name) },
        html("span", { class: "how-scene-icon", "aria-hidden": "true" }, "▶"), s.button);
    }
    const prev = html("button", { type: "button", class: "ghost how-btn", "aria-label": "Previous step", onclick: () => go(step - 1, true) }, "‹");
    const next = html("button", { type: "button", class: "ghost how-btn", "aria-label": "Next step", onclick: () => go(step + 1, true) }, "›");
    const play = html("button", { type: "button", class: "ghost how-btn how-play", onclick: () => togglePlay() });
    dotsBox = html("div", { class: "how-dots" });
    controls = { prev, next, play, box: html("div", { class: "how-controls" }, prev, play, next, dotsBox) };
    const det = html("details", { class: "how", id: "how" },
      html("summary", {}, "How pid1 Plan works"),
      html("div", { class: "how-body" },
        html("div", { class: "how-scenes" }, Object.values(sceneButtons)),
        stage, caption.box, controls.box));
    det.open = localStorage.getItem("dr-how-closed") !== "1";
    det.addEventListener("toggle", () => {
      localStorage.setItem("dr-how-closed", det.open ? "0" : "1");
      if (!det.open) setPlaying(false);
    });
    container.append(det);
    root = det;
    new ResizeObserver(() => layout()).observe(stage);
    document.addEventListener("visibilitychange", () => { if (document.hidden) setPlaying(false); });
    makeDots();
  }

  function makeDots() {
    dots = scene().steps.map((s, i) => html("button", { type: "button", class: "how-dot", "aria-label": `Step ${i + 1}: ${s.t}`, onclick: () => go(i, true) }));
    dotsBox.replaceChildren(...dots);
    for (const [name, b] of Object.entries(sceneButtons)) {
      b.setAttribute("aria-pressed", name === sceneName ? "true" : "false");
      b.classList.toggle("secondary", name !== sceneName);
    }
  }

  function layout() {
    if (!stage || !stage.clientWidth) return;
    const name = stage.clientWidth < 560 ? "narrow" : "wide";
    if (name === layoutName) return;
    layoutName = name;
    L = LAYOUTS[name];
    const [vw, vh] = L.view;
    svgEl = svg("svg", { viewBox: `0 0 ${vw} ${vh}`, role: "img", "aria-labelledby": "how-svg-title", class: name },
      svg("title", { id: "how-svg-title" }, "Diagram of pid1 Plan, a cloud account, a secret manager, Let's Encrypt, DNS, a visitor and your server running Caddy and your app"));
    const edges = svg("g", { class: "how-edges" });
    for (const [id, [ends, pts]] of Object.entries(L.edges)) {
      edges.append(svg("path", { d: "M" + pts.map((p) => L.pts[p].join(" ")).join(" L"), "data-edge": id, "data-ends": ends.join(" "), class: "gone" }));
    }
    const nodes = svg("g", {});
    for (const id of ORDER) nodes.append(drawNode(id, L.nodes[id], L.pad));
    svgEl.append(edges, nodes, lockIcon(...L.lock));
    packet = svg("g", { class: "how-packet" });
    packet.append(svg("rect", { rx: 9, height: 18, y: -9 }), svg("text", { y: 4, "text-anchor": "middle" }));
    svgEl.append(packet);
    stage.replaceChildren(svgEl);
    show(step, false);
  }

  // present shows exactly these parts, and the lines between them. With
  // instant, they change without the forming animation.
  function present(set, instant) {
    svgEl.classList.toggle("instant", !!instant);
    svgEl.querySelectorAll(".how-node").forEach((n) => n.classList.toggle("gone", !set.has(n.dataset.id)));
    svgEl.querySelectorAll("[data-edge]").forEach((e) => e.classList.toggle("gone", !e.dataset.ends.split(" ").every((n) => set.has(n))));
    if (instant) svgEl.getBoundingClientRect(); // apply it before transitions come back
  }

  function setLabel(text) {
    const t = packet.querySelector("text"), r = packet.querySelector("rect");
    t.textContent = text;
    const w = Math.max(28, text.length * 6.6 + 16);
    r.setAttribute("width", w); r.setAttribute("x", -w / 2);
  }

  function place(p) { packet.style.transform = `translate(${p[0]}px, ${p[1]}px)`; }

  // route turns a leg into the points the packet passes through.
  function route(leg) {
    const pts = (leg.e ? L.edges[leg.e][1] : leg.p).map((n) => L.pts[n]);
    return leg.back ? pts.reverse() : pts;
  }

  function length(pts) {
    let total = 0;
    for (let k = 1; k < pts.length; k++) total += Math.hypot(pts[k][0] - pts[k - 1][0], pts[k][1] - pts[k - 1][1]);
    return total;
  }

  // A long route takes a little longer, up to twice as long.
  function legMs(pts) { return LEG_MS * Math.max(1, Math.min(2, length(pts) / 300)); }

  // show draws one step; with animate, new parts form and packets move.
  function show(i, animate) {
    const sc = scene();
    const s = sc.steps[i];
    const id = ++runId;
    caption.count.textContent = `${i + 1} / ${sc.steps.length}`;
    caption.title.textContent = s.t;
    caption.text.textContent = s.d;
    dots.forEach((d, j) => { d.classList.toggle("on", j === i); if (j === i) d.setAttribute("aria-current", "step"); else d.removeAttribute("aria-current"); });
    controls.prev.disabled = i === 0;
    controls.next.disabled = i === sc.steps.length - 1;
    updatePlay();
    if (!svgEl) return;
    animate = animate && !reduced.matches;
    const shown = shownAfter(sc, animate ? i - 1 : i);
    present(shown, true);
    if (animate && s.form) { s.form.forEach((n) => shown.add(n)); present(shown, false); }
    svgEl.querySelectorAll(".how-node").forEach((n) => n.classList.toggle("on", s.on.includes(n.dataset.id)));
    svgEl.classList.toggle("focus", s.on.length > 0);
    svgEl.querySelectorAll("[data-edge]").forEach((e) => {
      e.classList.toggle("on", e.dataset.edge === s.edge);
      e.classList.toggle("secure", !!s.secure && e.dataset.edge === "vs");
    });
    svgEl.classList.toggle("secure", !!s.secure);
    packet.getAnimations().forEach((a) => a.cancel());
    if (!s.legs) { packet.classList.remove("on"); return; }
    packet.classList.add("on");
    if (!animate) {
      const last = s.legs[s.legs.length - 1];
      const r = route(last);
      setLabel(last.label); place(r[r.length - 1]);
      return;
    }
    (async () => {
      for (const leg of s.legs) {
        if (id !== runId) return;
        if (leg.form) { leg.form.forEach((n) => shown.add(n)); present(shown, false); }
        const pts = route(leg);
        // Keyframes spaced by distance, so the packet keeps one speed round corners.
        const total = length(pts) || 1;
        const frames = pts.map((p, k) => ({ transform: `translate(${p[0]}px, ${p[1]}px)`, offset: length(pts.slice(0, k + 1)) / total }));
        setLabel(leg.label); place(pts[0]);
        const a = packet.animate(frames, { duration: legMs(pts), easing: "ease-in-out", fill: "forwards" });
        try { await a.finished; } catch { return; }
        if (id !== runId) return;
        place(pts[pts.length - 1]);
        a.cancel();
        await new Promise((r) => setTimeout(r, PAUSE_MS));
      }
    })();
  }

  // run starts a simulation from its first step.
  function run(name) {
    if (name !== sceneName) { sceneName = name; makeDots(); }
    step = 0;
    playing = visible && root.open;
    show(0, true);
    schedule();
  }

  function go(i, byUser) {
    if (i < 0 || i >= scene().steps.length) return;
    step = i;
    if (byUser) playing = false;
    show(step, true);
    schedule();
  }

  function stepMs(s) {
    if (!s.legs || reduced.matches || !L) return READ_MS;
    return s.legs.reduce((sum, leg) => sum + legMs(route(leg)) + PAUSE_MS, READ_MS);
  }

  function schedule() {
    clearTimeout(timer);
    updatePlay();
    if (!playing || !visible) return;
    timer = setTimeout(() => {
      if (step >= scene().steps.length - 1) { setPlaying(false); return; }
      go(step + 1, false);
    }, stepMs(scene().steps[step]));
  }

  function togglePlay() {
    if (playing) return setPlaying(false);
    if (step >= scene().steps.length - 1) return run(sceneName); // Replay
    setPlaying(true);
  }

  function setPlaying(on) {
    playing = on && visible && root.open;
    schedule();
  }

  function updatePlay() {
    if (!controls) return;
    const atEnd = step >= scene().steps.length - 1;
    const label = playing ? "Pause" : atEnd ? "Replay" : "Play";
    controls.play.textContent = label;
    controls.play.setAttribute("aria-label", label + " the simulation");
    // Read changes out only when the user steps through, not while it plays.
    caption.box.setAttribute("aria-live", playing ? "off" : "polite");
  }

  return {
    // set shows or hides the diagram under the given container. Nothing
    // plays until the user picks a simulation.
    set(container, on) {
      if (on && !root) build(container);
      if (!root) return;
      if (on === visible) return;
      visible = on;
      root.hidden = !on;
      if (on) {
        layout();
        show(step, false);
      } else {
        setPlaying(false);
        runId++;
      }
    },
  };
})();
