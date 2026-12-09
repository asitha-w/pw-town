// The Trends tab's chart: one figure at a time, picked from a list grouped by aspect, by day or by
// week. It is drawn from the cells of the figure's own table (the server renders every figure and
// its numbers; nothing is fetched here), so the chart and the table cannot disagree. Bars for a
// figure whose columns add up, lines for one whose columns do not. Names and numbers come from
// records: they are put on the page as text, never as HTML.
"use strict";
(() => {
  const NS = "http://www.w3.org/2000/svg";
  const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
  const MAX = 8; // series a chart holds; past it bars fold the smallest into Other, lines leave them to the table
  const keep = (k, v) => { try { if (v !== undefined) sessionStorage.setItem(k, v); return sessionStorage.getItem(k); } catch (e) { return null; } };
  let picked = keep("pw-trend") || "", by = keep("pw-trend-by") === "weeks" ? "weeks" : "days";

  function css(name) { return getComputedStyle(document.body).getPropertyValue(name).trim() || "#888"; }
  function el(tag, attrs, text) {
    const svg = ["svg", "g", "path", "rect", "circle", "line", "text"].includes(tag);
    const e = svg ? document.createElementNS(NS, tag) : document.createElement(tag);
    Object.entries(attrs || {}).forEach(([k, v]) => e.setAttribute(k, v));
    if (text !== undefined) e.textContent = text;
    return e;
  }

  function write(form, v) {
    if (form === "usd") return "$" + v.toFixed(2);
    if (form === "pct") return Math.round(v) + "%";
    if (form === "int") return String(Math.round(v));
    if (form !== "ms") return String(+v.toFixed(2));
    if (v < 1000) return Math.round(v) + "ms";
    const s = Math.round(v / 1000), h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60);
    if (h > 0) return h + "h" + (m ? m + "m" : "");
    if (m > 0) return m + "m" + (s % 60 ? (s % 60) + "s" : "");
    return (v < 10000 ? +(v / 1000).toFixed(1) : s) + "s";
  }

  // the axis: a round step that gives at most five lines up to the largest number
  function axis(form, max) {
    if (form === "pct") return { step: 25, top: 100 };
    let steps = [];
    if (form === "ms") {
      steps = [1, 2, 5, 10, 20, 50, 100, 200, 500, 1e3, 2e3, 5e3, 1e4, 15e3, 3e4, 6e4, 12e4, 3e5, 6e5, 9e5, 18e5, 36e5, 72e5, 144e5, 432e5, 864e5, 1728e5, 6048e5];
    } else {
      for (let e = form === "int" ? 0 : -2; e < 12; e++) [1, 2, 5].forEach((m) => steps.push(m * Math.pow(10, e)));
    }
    const step = steps.find((s) => max / s <= 5) || max / 5;
    return { step, top: Math.max(1, Math.ceil(max / step - 1e-9)) * step };
  }

  function when(from, long) {
    const p = from.split("-");
    const d = MONTHS[parseInt(p[1], 10) - 1] + " " + parseInt(p[2], 10);
    return long ? (by === "weeks" ? "Week from " + d : d) + ", " + p[0] : d;
  }

  // read a figure's table: its columns, and its days and weeks oldest first
  function read(fig) {
    const out = { cols: [], days: [], weeks: [] };
    let into = null;
    fig.querySelectorAll("table tr").forEach((tr) => {
      const c = [...tr.children];
      if (c[0].tagName === "TH") {
        if (!into) { out.cols = c.slice(1).map((x) => x.textContent); into = out.days; } else into = out.weeks;
        return;
      }
      into.push({
        from: c[0].textContent,
        v: c.slice(1).map((td) => (td.dataset.v === undefined ? null : parseFloat(td.dataset.v))),
        t: c.slice(1).map((td) => td.textContent),
      });
    });
    out.days.reverse();
    out.weeks.reverse();
    return out;
  }

  // the series drawn: every column up to MAX; past it the largest over the whole reading (days and
  // weeks, so a change of period repaints none), the rest added up as Other where they add
  function series(d, bars) {
    let s = d.cols.map((name, i) => ({ name, i }));
    let rest = [];
    if (s.length > MAX) {
      const size = (c) => d.days.concat(d.weeks).reduce((a, r) => a + Math.abs(r.v[c.i] || 0), 0);
      const top = s.slice().sort((a, b) => size(b) - size(a)).slice(0, MAX - 1);
      rest = s.filter((c) => !top.includes(c));
      s = s.filter((c) => top.includes(c));
    }
    s.forEach((c, n) => { c.hue = css("--s" + (n + 1)); c.at = (r) => r.v[c.i]; c.text = (r) => r.t[c.i]; });
    if (rest.length > 0 && bars) {
      const at = (r) => { const v = rest.map((c) => r.v[c.i]).filter((x) => x !== null); return v.length ? v.reduce((a, b) => a + b, 0) : null; };
      s.push({ name: "Other (" + rest.length + ")", hue: css("--muted"), at, text: null });
    }
    return { s, left: bars ? 0 : rest.length };
  }

  function chart(fig) {
    const d = read(fig), form = fig.dataset.form, bars = fig.dataset.chart === "bars";
    const rows = d[by], { s, left } = series(d, bars);
    const box = el("div", { class: "tchart" });
    const one = s.length === 1;
    if (!one) {
      const lg = el("p", { class: "tlegend" });
      s.forEach((c) => {
        const k = el("span", { class: "tkey" });
        const sw = el("i", { class: bars ? "box" : "stroke" });
        sw.style.background = c.hue;
        k.append(sw, document.createTextNode(c.name));
        lg.append(k);
      });
      if (left > 0) lg.append(el("span", { class: "muted" }, "and " + left + " smaller, in the numbers below"));
      box.append(lg);
    }
    const tot = (r) => s.reduce((a, c) => a + (c.at(r) || 0), 0);
    const max = Math.max(0, ...rows.map((r) => (bars ? tot(r) : Math.max(0, ...s.map((c) => c.at(r) || 0)))));
    if (!rows.some((r) => s.some((c) => c.at(r) !== null))) {
      box.append(el("p", { class: "muted tnone" }, "No record gives this figure " + (by === "weeks" ? "in the last 12 weeks." : "in the last 14 days. By week looks further back.")));
      return box;
    }
    const W = Math.max(420, fig.clientWidth || 900), H = 300, L = 64, R = 14, T = 12, B = 30;
    const pw = W - L - R, ph = H - T - B, band = pw / rows.length;
    const ax = axis(form, max), y = (v) => T + ph - (v / ax.top) * ph, x = (i) => L + band * (i + 0.5);
    const svg = el("svg", { viewBox: "0 0 " + W + " " + H, width: W, height: H, role: "img", "aria-label": fig.querySelector("h3").textContent + ", " + (by === "weeks" ? "by week" : "by day") });
    const hi = el("rect", { class: "thi", y: T, width: band, height: ph, visibility: "hidden" });
    svg.append(hi);
    for (let v = 0; v <= ax.top + ax.step / 2; v += ax.step) {
      svg.append(el("line", { class: v === 0 ? "tbase" : "tgrid", x1: L, x2: W - R, y1: y(v), y2: y(v) }));
      svg.append(el("text", { class: "ttick", x: L - 8, y: y(v) + 4, "text-anchor": "end" }, write(form, v)));
    }
    const every = Math.ceil(46 / band);
    rows.forEach((r, i) => {
      if ((rows.length - 1 - i) % every === 0) svg.append(el("text", { class: "ttick", x: x(i), y: H - 9, "text-anchor": "middle" }, when(r.from)));
    });
    const surface = css("--card");
    if (bars) {
      const bw = Math.min(24, band - 6);
      rows.forEach((r, i) => {
        let base = 0;
        const live = s.filter((c) => (c.at(r) || 0) > 0);
        live.forEach((c, n) => {
          const y0 = y(base), y1 = y(base += c.at(r)), h = Math.max(1, y0 - y1 - (n < live.length - 1 ? 2 : 0)); // a 2px gap between segments
          const x0 = x(i) - bw / 2, k = n === live.length - 1 ? Math.min(4, h) : 0; // the top one is rounded
          svg.append(el("path", { fill: c.hue, d: "M" + x0 + " " + y0 + "v" + -(h - k) + "q0 " + -k + " " + k + " " + -k + "h" + (bw - 2 * k) + "q" + k + " 0 " + k + " " + k + "v" + (h - k) + "z" }));
        });
      });
    } else {
      s.forEach((c) => {
        let path = "", pen = false;
        rows.forEach((r, i) => {
          const v = c.at(r);
          if (v === null) { pen = false; return; }
          path += (pen ? "L" : "M") + x(i) + " " + y(v);
          pen = true;
        });
        svg.append(el("path", { class: "tline", stroke: c.hue, d: path }));
        rows.forEach((r, i) => { if (c.at(r) !== null) svg.append(el("circle", { cx: x(i), cy: y(c.at(r)), r: 4, fill: c.hue, stroke: surface, "stroke-width": 2 })); });
      });
    }
    // one hit area a period, as wide as its band: the pointer aims at a date, not at a mark
    const tip = el("div", { class: "ttip", hidden: "" });
    const show = (r, i) => {
      hi.setAttribute("x", L + band * i);
      hi.setAttribute("visibility", "visible");
      tip.replaceChildren(el("b", {}, when(r.from, true)));
      const live = s.filter((c) => c.at(r) !== null);
      (bars ? live.slice().reverse() : live.slice().sort((p, q) => q.at(r) - p.at(r))).forEach((c) => { // as stacked, or largest first
        const row = el("span", { class: "trow" }), sw = el("i", { class: "stroke" });
        sw.style.background = c.hue;
        row.append(sw, el("b", {}, c.text ? c.text(r) : write(form, c.at(r))));
        if (!one) row.append(document.createTextNode(" " + c.name));
        tip.append(row);
      });
      if (live.length === 0) tip.append(el("span", { class: "trow muted" }, "no number"));
      if (bars && live.length > 1 && form !== "pct") tip.append(el("span", { class: "trow ttotal" }, "total " + write(form, tot(r))));
      tip.hidden = false;
      const left = x(i) + 14 + tip.offsetWidth > W ? x(i) - 14 - tip.offsetWidth : x(i) + 14;
      tip.style.left = Math.max(0, left) + "px";
      tip.style.top = T + 4 + "px";
    };
    const hide = () => { tip.hidden = true; hi.setAttribute("visibility", "hidden"); };
    rows.forEach((r, i) => {
      const hit = el("rect", { class: "thit", x: L + band * i, y: T, width: band, height: ph + B, tabindex: 0, "aria-label": when(r.from, true) + ": " + (s.filter((c) => c.at(r) !== null).map((c) => (one ? "" : c.name + " ") + (c.text ? c.text(r) : write(form, c.at(r)))).join(", ") || "no number") });
      hit.addEventListener("pointerenter", () => show(r, i));
      hit.addEventListener("focus", () => show(r, i));
      hit.addEventListener("blur", hide);
      svg.append(hit);
    });
    svg.addEventListener("pointerleave", hide);
    const plot = el("div", { class: "tplot" });
    plot.append(svg, tip);
    box.append(plot);
    return box;
  }

  function render() {
    const root = document.getElementById("p-trends"), pick = document.getElementById("trend-pick");
    const figs = root ? [...root.querySelectorAll(".trend")] : [];
    if (!pick || figs.length === 0 || !root.closest(".tab").classList.contains("on")) return;
    if (!figs.some((f) => f.dataset.key === picked)) picked = figs[0].dataset.key;
    if (!pick.firstChild) {
      const what = el("select", { id: "trend-what", "aria-label": "Figure" });
      let group = null;
      figs.forEach((f) => {
        if (!group || group.label !== f.dataset.aspect) what.append(group = el("optgroup", { label: f.dataset.aspect }));
        group.append(el("option", { value: f.dataset.key }, f.querySelector("h3").textContent));
      });
      const span = el("select", { id: "trend-by", "aria-label": "Period" });
      span.append(el("option", { value: "days" }, "By day, last 14 days"), el("option", { value: "weeks" }, "By week, last 12 weeks"));
      what.value = picked;
      span.value = by;
      what.addEventListener("change", () => { picked = keep("pw-trend", what.value); render(); });
      span.addEventListener("change", () => { by = keep("pw-trend-by", span.value) === "weeks" ? "weeks" : "days"; render(); });
      pick.append(what, span);
    }
    root.classList.add("charted");
    root.querySelectorAll(".tchart").forEach((c) => c.remove());
    figs.forEach((f) => {
      f.classList.toggle("on", f.dataset.key === picked);
      if (f.dataset.key === picked) f.querySelector("p").after(chart(f));
    });
  }

  document.addEventListener("pw:part", (e) => { if (e.detail === "trends") render(); });
  document.addEventListener("pw:tab", (e) => { if (e.detail === "trends") render(); });
  let wait = 0;
  window.addEventListener("resize", () => { clearTimeout(wait); wait = setTimeout(render, 150); });
})();
