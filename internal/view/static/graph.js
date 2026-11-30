// The Knowledge tab's graph, drawn on a canvas from GET /v1/know/graph: a small force
// layout (after the overseer's Cairn viewer), nodes coloured by type with a text legend, each edge
// named by its relation, a click on a node picks it. Titles and ids are drawn as canvas text, never
// as HTML. The same edges are listed as text under the canvas by the server.
"use strict";
(() => {
  const palette = ["#4e79a7", "#f28e2b", "#59a14f", "#e15759", "#76b7b2", "#edc948", "#b07aa1", "#ff9da7", "#9c755f", "#8cd17d"];
  const pos = new Map(); // node id → {x, y}: kept across redraws, so a refresh does not reshuffle
  let run = 0; // the current layout; a newer one stops the older

  function css(name) { return getComputedStyle(document.body).getPropertyValue(name).trim() || "#888"; }
  function cut(s, n) { return s.length > n ? s.slice(0, n - 1) + "…" : s; }

  async function load() {
    const cv = document.getElementById("graph");
    if (!cv || (document.body.classList.contains("tabbed") && !cv.closest(".tab.on"))) return;
    const q = "?node=" + encodeURIComponent(cv.dataset.node || "") + "&depth=" + encodeURIComponent(cv.dataset.depth || "1") + (cv.dataset.filter || "");
    try {
      const res = await fetch("/v1/know/graph" + q, { credentials: "same-origin", cache: "no-store" });
      if (res.ok) draw(cv, await res.json());
    } catch (e) { /* the text list below still holds the edges */ }
  }

  function draw(cv, g) {
    const me = ++run;
    const W = cv.width = cv.clientWidth || 900, H = cv.height;
    const ctx = cv.getContext("2d");
    const picked = cv.dataset.node || "";
    const types = [...new Set(g.nodes.map((n) => n.type))].sort();
    const colour = (t) => palette[types.indexOf(t) % palette.length];
    const nodes = g.nodes.map((n, i) => {
      const p = pos.get(n.id) || { x: Math.cos(i * 2.4) * (40 + 6 * i), y: Math.sin(i * 2.4) * (40 + 6 * i) };
      return Object.assign({}, n, { x: p.x, y: p.y, vx: 0, vy: 0 });
    });
    const byId = new Map(nodes.map((n) => [n.id, n]));
    const edges = g.edges.filter((e) => byId.has(e.src) && byId.has(e.dst));
    let scale = 1, tx = 0, ty = 0;

    function step() {
      for (const n of nodes) { n.vx -= n.x * 0.004; n.vy -= n.y * 0.004; } // towards the centre
      for (let i = 0; i < nodes.length; i++) for (let j = i + 1; j < nodes.length; j++) {
        const a = nodes[i], b = nodes[j];
        let dx = b.x - a.x, dy = b.y - a.y;
        const d2 = dx * dx + dy * dy + 0.01, d = Math.sqrt(d2), f = d < 24 ? (24 - d) * 0.2 : 2200 / d2;
        dx /= d; dy /= d; a.vx -= dx * f; a.vy -= dy * f; b.vx += dx * f; b.vy += dy * f;
      }
      for (const e of edges) { // springs
        const a = byId.get(e.src), b = byId.get(e.dst);
        const dx = b.x - a.x, dy = b.y - a.y, d = Math.sqrt(dx * dx + dy * dy) + 0.01, f = (d - 130) * 0.015;
        a.vx += dx / d * f; a.vy += dy / d * f; b.vx -= dx / d * f; b.vy -= dy / d * f;
      }
      for (const n of nodes) {
        if (n.id === picked) { n.x *= 0.9; n.y *= 0.9; n.vx = n.vy = 0; continue; } // the picked node holds the centre
        n.vx *= 0.82; n.vy *= 0.82; n.x += n.vx; n.y += n.vy;
      }
    }

    function fit() {
      if (!nodes.length) return;
      const xs = nodes.map((n) => n.x), ys = nodes.map((n) => n.y);
      const w = Math.max(...xs) - Math.min(...xs), h = Math.max(...ys) - Math.min(...ys);
      scale = Math.max(0.2, Math.min(1.6, Math.min((W - 160) / Math.max(w, 1), (H - 60) / Math.max(h, 1))));
      tx = -((Math.max(...xs) + Math.min(...xs)) / 2) * scale; ty = -((Math.max(...ys) + Math.min(...ys)) / 2) * scale;
    }

    function paint() {
      ctx.setTransform(1, 0, 0, 1, 0, 0);
      ctx.clearRect(0, 0, W, H);
      ctx.translate(W / 2 + tx, H / 2 + ty);
      ctx.scale(scale, scale);
      const fg = css("--fg"), muted = css("--muted"), line = css("--line");
      ctx.lineWidth = 1 / scale;
      ctx.font = 10 / scale + "px system-ui, sans-serif";
      for (const e of edges) {
        const a = byId.get(e.src), b = byId.get(e.dst), hot = a.id === picked || b.id === picked;
        ctx.strokeStyle = hot ? fg : line;
        ctx.beginPath(); ctx.moveTo(a.x, a.y); ctx.lineTo(b.x, b.y); ctx.stroke();
        const ang = Math.atan2(b.y - a.y, b.x - a.x), hx = b.x - Math.cos(ang) * 8, hy = b.y - Math.sin(ang) * 8;
        ctx.fillStyle = hot ? fg : muted; // an arrow head at dst: src rel dst
        ctx.beginPath(); ctx.moveTo(hx, hy);
        ctx.lineTo(hx - Math.cos(ang - 0.4) * 7 / scale, hy - Math.sin(ang - 0.4) * 7 / scale);
        ctx.lineTo(hx - Math.cos(ang + 0.4) * 7 / scale, hy - Math.sin(ang + 0.4) * 7 / scale); ctx.fill();
        ctx.textAlign = "center";
        ctx.fillText(e.rel, (a.x + b.x) / 2, (a.y + b.y) / 2 - 3 / scale);
      }
      ctx.textAlign = "left";
      for (const n of nodes) {
        const r = n.id === picked ? 9 : 6;
        ctx.beginPath(); ctx.arc(n.x, n.y, r, 0, Math.PI * 2);
        ctx.fillStyle = colour(n.type); ctx.fill();
        if (n.id === picked) { ctx.strokeStyle = fg; ctx.lineWidth = 2 / scale; ctx.stroke(); ctx.lineWidth = 1 / scale; }
        ctx.fillStyle = n.id === picked ? fg : muted;
        ctx.font = (n.id === picked ? "bold " : "") + 11 / scale + "px system-ui, sans-serif";
        ctx.fillText(cut(n.title || n.id, 40), n.x + r + 3, n.y + 4 / scale);
      }
    }

    let ticks = 0;
    function loop() {
      if (me !== run || !cv.isConnected) return; // replaced by a newer graph or a fragment swap
      step();
      if (ticks % 20 === 0) fit();
      paint();
      if (++ticks < 300) requestAnimationFrame(loop);
      else nodes.forEach((n) => pos.set(n.id, { x: n.x, y: n.y }));
    }
    loop();

    cv.onclick = (ev) => { // pick: the page shows that node and the graph around it
      const b = cv.getBoundingClientRect();
      const x = ((ev.clientX - b.left) * (W / b.width) - W / 2 - tx) / scale, y = ((ev.clientY - b.top) * (H / b.height) - H / 2 - ty) / scale;
      let best = null, bd = 12 / scale;
      for (const n of nodes) { const d = Math.hypot(n.x - x, n.y - y); if (d < bd) { best = n; bd = d; } }
      if (best) location.href = "?node=" + encodeURIComponent(best.id) + "&depth=" + encodeURIComponent(cv.dataset.depth || "1") + (cv.dataset.filter || "") + "#knowledge";
    };

    const legend = document.getElementById("legend");
    if (legend) {
      legend.querySelectorAll(".key").forEach((k) => k.remove());
      types.slice().reverse().forEach((t) => {
        const k = document.createElement("span");
        k.className = "key";
        const dot = document.createElement("i");
        dot.style.background = colour(t); // a style property, not an attribute: allowed by the CSP
        k.append(dot, document.createTextNode(t + " (" + nodes.filter((n) => n.type === t).length + ")"));
        legend.prepend(k);
      });
    }
  }

  document.addEventListener("pw:part", (e) => { if (e.detail === "knowledge") load(); });
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", load);
  else load();
})();
