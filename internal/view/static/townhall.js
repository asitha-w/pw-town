// The page's script: tabs, the stream, fragment swaps, elapsed times,
// copy, the tab title, a notification when something new needs you, the reconnecting state and
// the core-down bar. The server renders every
// fragment; this script only puts them in place, shows one tab and counts seconds. Without it every
// section shows, one under another.
"use strict";
(() => {
  // each tab and the parts it shows; header and tabs are on every tab
  const tabs = {
    needs: ["inbox"], running: ["activity"], calls: ["calls"], finished: ["finished"], trends: ["trends"], knowledge: ["knowledge"], roles: ["roles"],
    playbooks: ["playbooks"], definitions: ["definitions"], connections: ["connections"], health: ["health"], config: ["config"], docs: ["docs"],
  };
  const still = ["knowledge", "roles", "playbooks", "definitions", "connections", "health", "trends", "config", "docs"]; // fetched when their tab is shown, not on every tick
  // the change stream names what changed (town_changed: work, waits, defs, record); these are the parts each changes
  const feeds = {
    work: ["header", "activity", "finished"], waits: ["header", "inbox", "activity", "definitions"],
    defs: ["header", "activity", "definitions"], record: ["header", "activity", "calls", "finished", "health"],
  };
  const always = ["header", "tabs"];
  const down = document.getElementById("down");
  const base = document.title.replace(/^\(\d+\) /, "");
  let lostAt = 0;
  let current = "needs";

  function span(s) {
    const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), sec = s % 60;
    if (h > 0) return h + "h" + m + "m";
    if (m > 0) return m + "m" + sec + "s";
    return sec + "s";
  }

  function elapsed() {
    const now = Date.now();
    document.querySelectorAll("time[data-since]").forEach((t) => {
      const at = Date.parse(t.getAttribute("datetime"));
      if (!isNaN(at)) t.textContent = span(Math.max(0, Math.round((now - at) / 1000)));
    });
  }

  function title() {
    const need = document.getElementById("need");
    const n = need ? parseInt(need.dataset.need, 10) : 0;
    document.title = (n > 0 ? "(" + n + ") " : "") + base;
  }

  // show the tab the hash names (Inbox by default) and mark its link
  function show() {
    const h = location.hash.slice(1);
    current = h in tabs ? h : "needs";
    document.body.classList.add("tabbed");
    Object.keys(tabs).forEach((t) => {
      const s = document.getElementById(t);
      if (s) s.classList.toggle("on", t === current);
    });
    document.querySelectorAll("#p-tabs a[data-tab]").forEach((a) => a.classList.toggle("on", a.dataset.tab === current));
    document.dispatchEvent(new CustomEvent("pw:tab", { detail: current }));
  }

  const pending = new Set();
  let busy = false;
  // refresh fetches the named parts that are on screen: the header, the tabs and the current tab's
  async function refresh(names) {
    names.forEach((n) => { if (always.includes(n) || tabs[current].includes(n)) pending.add(n); });
    if (names.length > 0) pending.add("tabs"); // its counts follow every other part
    if (busy) return; // the loop below picks these up
    busy = true;
    try {
      while (pending.size > 0) {
        const name = pending.values().next().value;
        pending.delete(name);
        const el = document.getElementById("p-" + name);
        if (!el) continue;
        const res = await fetch("/townhall/part/" + name + location.search, { credentials: "same-origin", cache: "no-store" });
        if (!res.ok) continue; // the next event fetches it again
        // keep what the reader opened or closed: by key where a block has one, else all or none
        const was = {};
        el.querySelectorAll("details[data-k]").forEach((d) => { was[d.dataset.k] = d.open; });
        const open = el.querySelector("details[open]:not([data-k])") !== null;
        el.innerHTML = await res.text();
        el.querySelectorAll("details").forEach((d) => {
          if (d.dataset.k) { if (d.dataset.k in was) d.open = was[d.dataset.k]; } else if (open) d.open = true;
        });
        if (name === "tabs") { show(); news(); }
        document.dispatchEvent(new CustomEvent("pw:part", { detail: name }));
      }
    } catch (e) {
      pending.clear(); // the stream's error handler shows the state
    } finally {
      busy = false;
    }
    title();
    elapsed();
  }
  const all = () => always.concat(...Object.values(tabs));

  // A browser notification when the count of things that need you, or of live Works, goes up.
  // Its words are built here from the two counts: no text an agent wrote is in it.
  const bell = document.getElementById("bell");
  const seen = { needs: null, running: null };
  function count(tab) {
    const a = document.querySelector('#p-tabs a[data-tab="' + tab + '"]');
    return a ? parseInt(a.dataset.n, 10) || 0 : 0;
  }
  function news() {
    const now = { needs: count("needs"), running: count("running") };
    const say = [];
    if (seen.needs !== null && now.needs > seen.needs) say.push(now.needs + " need you");
    if (seen.running !== null && now.running > seen.running) say.push((now.running - seen.running) + " new Work(s), " + now.running + " live");
    seen.needs = now.needs;
    seen.running = now.running;
    if (say.length > 0 && "Notification" in window && Notification.permission === "granted") {
      new Notification(base, { body: say.join(" · "), tag: "pw-town" });
    }
  }
  function bellState() {
    if (!bell || !("Notification" in window)) return;
    bell.hidden = Notification.permission === "granted";
    if (Notification.permission === "denied") bell.textContent = "notifications are blocked in this browser";
  }

  function ok() {
    lostAt = 0;
    down.hidden = true;
  }

  function connect() {
    const es = new EventSource("/v1/townhall/stream");
    es.addEventListener("hello", () => { ok(); refresh(all()); });
    // the Knowledge tab is not refreshed by the tick: nothing notifies its changes, and its graph
    // would restart its layout every 5 s; it is fetched when its tab is shown
    es.addEventListener("tick", () => { ok(); refresh(all().filter((n) => !still.includes(n))); });
    es.addEventListener("changed", (e) => {
      ok();
      let p = all();
      try {
        const named = JSON.parse(e.data).parts;
        if (named) p = [].concat(...named.map((n) => feeds[n] || []));
      } catch (err) { /* all parts */ }
      refresh(p);
    });
    es.onerror = () => {
      if (!lostAt) lostAt = Date.now();
      if (es.readyState === EventSource.CLOSED) setTimeout(connect, 3000);
    };
  }

  document.addEventListener("click", (e) => {
    const tab = e.target.closest("#p-tabs a[data-tab]");
    if (tab) { // switch without the jump to the section's anchor
      e.preventDefault();
      history.pushState(null, "", tab.getAttribute("href"));
      show();
      refresh(tabs[current]);
      return;
    }
    if (e.target.closest("#bell")) { // asking needs a click
      e.preventDefault();
      if ("Notification" in window) Notification.requestPermission().then(bellState);
      return;
    }
    const b = e.target.closest("button.copy");
    const code = b && b.parentElement.querySelector("code");
    if (!code || !navigator.clipboard) return;
    navigator.clipboard.writeText(code.textContent).then(() => {
      b.textContent = "copied";
      setTimeout(() => { b.textContent = "copy"; }, 1500);
    });
  });
  window.addEventListener("popstate", () => { show(); refresh(tabs[current]); });

  setInterval(() => {
    elapsed();
    if (lostAt && Date.now() - lostAt > 30000) down.hidden = false;
  }, 1000);
  show();
  title();
  bellState();
  connect();
})();
