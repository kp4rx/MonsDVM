"use strict";
// The digital modes: their switches, the settings of those other than DMR, and the
// reflector lists.
window.MonsModes = (() => {
  const $ = (id) => document.getElementById(id);
  const el = (tag, cls, text) => {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined) n.textContent = text;
    return n;
  };

  // One entry per mode. A field is [key, label, type, extra]; "more" fields are
  // folded away. "lists" are the reflector lists to choose from.
  const MODES = [
    {
      key: "dstar", name: "D-Star", lists: [["xlx", "XLX"], ["ref", "REF (DPlus)"], ["dcs", "DCS"], ["xrf", "XRF (DExtra)"]], module: true,
      note: "REF reflectors need a callsign registered with D-Star (regist.dstargateway.org).",
      fields: [["module", "Hotspot module", "select", { options: [["A", "A"], ["B", "B (70 cm)"], ["C", "C (2 m)"], ["D", "D"]] }]],
      more: [["urcall_links", "The radio may link and unlink", "check"], ["ack_reply", "Answer the radio's calls with a status", "check"], ["self_only", "Only my callsign", "check"], ["tx_level", "TX level (%)", "level"]],
    },
    {
      key: "ysf", name: "YSF (System Fusion)", lists: [["ysf", "YSF"], ["fcs", "FCS"]], fields: [],
      more: [["wires_x", "The radio may choose reflectors (Wires-X)", "check"], ["low_deviation", "Low deviation (half width)", "check"], ["self_only", "Only my callsign", "check"], ["tx_hang", "TX hang (s)", "number"], ["tx_level", "TX level (%)", "level"]],
    },
    {
      key: "p25", name: "P25", lists: [["p25", "P25"]], number: true,
      fields: [["nac", "NAC (hex)", "hex"]],
      more: [["self_only", "Only my P25 ID (see Station)", "check"], ["tx_hang", "TX hang (s)", "number"], ["tx_level", "TX level (%)", "level"]],
    },
    {
      key: "nxdn", name: "NXDN", lists: [["nxdn", "NXDN"]], number: true,
      fields: [["ran", "RAN (0–63)", "number", { min: 0, max: 63 }]],
      more: [["self_only", "Only my NXDN ID (see Station)", "check"], ["tx_hang", "TX hang (s)", "number"], ["tx_level", "TX level (%)", "level"]],
    },
    {
      key: "m17", name: "M17", lists: [["m17", "M17"]], module: true,
      fields: [["can", "CAN (0–15)", "number", { min: 0, max: 15 }], ["module", "Hotspot module", "text", { maxLength: 1 }]],
      more: [["self_only", "Only my callsign", "check"], ["tx_hang", "TX hang (s)", "number"], ["tx_level", "TX level (%)", "level"]],
    },
    {
      key: "pocsag", name: "POCSAG paging (DAPNET)",
      note: "Needs a DAPNET account and a registered transmitter; the AuthKey arrives by email (hampager.de). While a page is sent, the hotspot does not hear radios.",
      fields: [["server", "Server", "datalist", { options: ["dapnet.afu.rwth-aachen.de", "db0dbn.ig-funk-siebengebirge.de", "node1.dapnet-italia.it"] }], ["auth_key", "AuthKey", "password"], ["frequency", "Frequency (MHz)", "mhz"]],
      more: [["port", "Port", "number"], ["white_list", "Only these pagers (RIC)", "numbers"], ["black_list", "Never these pagers (RIC)", "numbers"], ["tx_level", "TX level (%)", "level"]],
    },
  ];
  // Modes with an ID of the station, which has its field under Station.
  const STATION_IDS = ["p25", "nxdn"];

  // ---- reflector lists ----
  const cache = {}; // list -> promise of {reflectors, status, message}
  let api = null;
  function getList(list, refresh = false) {
    if (refresh || !cache[list]) {
      cache[list] = api(`/api/reflectors/${list}${refresh ? "/refresh" : ""}`, refresh ? { method: "POST" } : {});
      cache[list].catch(() => { delete cache[list]; });
    }
    return cache[list];
  }

  // How long ago something was, given in seconds.
  function ago(sec) {
    const n = (v, unit) => `${v} ${unit}${v === 1 ? "" : "s"} ago`;
    if (sec < 90) return "just now";
    if (sec < 5400) return n(Math.round(sec / 60), "minute");
    if (sec < 172800) return n(Math.round(sec / 3600), "hour");
    return n(Math.round(sec / 86400), "day");
  }

  // Splits "REF030 C" into the list, the reflector and its module.
  function splitTarget(mode, value) {
    let id = String(value || "").trim().toUpperCase();
    let module = "";
    if (mode.module) {
      const m = /^(.*\S)\s+([A-Z])$/.exec(id);
      if (m) [, id, module] = m;
    }
    const list = (mode.lists.find(([k]) => id.startsWith(k.toUpperCase())) || mode.lists[0])[0];
    return { id: id === "0" ? "" : id, module, list };
  }

  // A reflector chooser: list, search, reflector, module.
  function picker(mode, value) {
    const box = el("div", "refl-picker");
    const cur = splitTarget(mode, value);
    const field = (label, input) => { const f = el("label", "field"); f.append(el("span", "", label), input); box.append(f); return f; };

    const listSel = el("select", "refl-list");
    listSel.append(...mode.lists.map(([k, t]) => new Option(t, k)));
    listSel.value = cur.list;
    field("Network", listSel).hidden = mode.lists.length < 2;
    const search = el("input", "refl-search");
    search.type = "search";
    search.placeholder = "Name, number or country";
    field("Search", search);
    const sel = el("select", "refl-select mono");
    field("Reflector", sel).classList.add("refl-main");
    const mod = el("select", "refl-module mono");
    mod.append(...Array.from("ABCDEFGHIJKLMNOPQRSTUVWXYZ", (c) => new Option(c, c)));
    mod.value = cur.module || "A";
    field("Reflector module", mod).hidden = !mode.module;

    const info = el("p", "hint refl-info");

    let entries = [];
    let chosen = cur.id;
    const fill = () => {
      const q = search.value.trim().toLowerCase();
      const label = (e) => [e.id, e.name, e.description && e.description !== e.name ? e.description : ""].filter(Boolean).join(" · ");
      const hits = entries.filter((e) => !q || label(e).toLowerCase().includes(q));
      const opts = [new Option("Not linked", "")];
      if (chosen && !hits.some((e) => e.id === chosen)) opts.push(new Option(entries.some((e) => e.id === chosen) ? chosen : `${chosen} (not in the list)`, chosen));
      for (const e of hits) opts.push(new Option(label(e), e.id));
      sel.replaceChildren(...opts);
      sel.value = chosen;
    };
    const load = async (refresh) => {
      const list = listSel.value;
      info.textContent = refresh ? "Downloading the list…" : "Loading the list…";
      try {
        const r = await getList(list, refresh);
        if (list !== listSel.value) return;
        entries = r.reflectors;
        const st = r.status;
        let t = `${entries.length.toLocaleString()} entries.`;
        const err = r.message || st.error;
        if (err) t += ` Not updated: ${err}.`;
        else if (st.age_sec) t += ` Updated ${ago(st.age_sec)}.`;
        info.textContent = t;
      } catch (err) {
        entries = [];
        info.textContent = `The list could not be loaded: ${err.message}`;
      }
      fill();
    };
    listSel.addEventListener("change", () => { chosen = ""; search.value = ""; load(false); });
    search.addEventListener("input", fill);
    sel.addEventListener("change", () => { chosen = sel.value; });
    fill();

    const wrap = el("div");
    wrap.append(box, info);
    return {
      node: wrap,
      load: () => load(false),
      isEmpty: () => entries.length === 0,
      update: () => load(true),
      value: () => (!chosen ? "" : mode.module ? `${chosen} ${mod.value}` : chosen),
    };
  }

  // ---- settings ----
  let editors = [];

  function control(f, value) {
    const [, label, type, extra = {}] = f;
    if (type === "check") {
      const l = el("label", "check-field");
      const c = el("input");
      c.type = "checkbox";
      c.checked = Boolean(value);
      l.append(c, el("span", "", label));
      return { node: l, get: () => c.checked };
    }
    const l = el("label", "field");
    const i = el(type === "select" ? "select" : "input", "mono");
    l.append(el("span", "", label), i);
    let get = () => i.value.trim();
    switch (type) {
      case "select":
        i.append(...extra.options.map(([v, t]) => new Option(t, v)));
        i.value = value;
        break;
      case "number":
      case "level":
        i.type = "number";
        i.min = extra.min ?? (type === "level" ? 1 : 0);
        i.max = extra.max ?? (type === "level" ? 100 : "");
        i.value = value ?? "";
        get = () => (type === "level" ? Number(i.value) || 0 : Math.max(0, Math.round(Number(i.value) || 0)));
        break;
      case "hex":
        i.maxLength = 3;
        i.value = Number(value || 0).toString(16).toUpperCase();
        get = () => parseInt(i.value, 16) || 0;
        break;
      case "mhz":
        i.type = "number";
        i.step = "0.0001";
        i.value = ((value || 0) / 1e6).toFixed(4);
        get = () => Math.round((Number(i.value) || 0) * 1e6);
        break;
      case "numbers":
        i.placeholder = "e.g. 1234567, 7654321";
        i.value = (value || []).join(", ");
        get = () => i.value.split(/[\s,;]+/).map(Number).filter((n) => Number.isInteger(n) && n > 0);
        break;
      case "datalist": {
        const dl = el("datalist");
        dl.id = `mode-dl-${f[0]}`;
        dl.append(...extra.options.map((o) => new Option(o, o)));
        i.setAttribute("list", dl.id);
        i.placeholder = extra.options[0];
        i.value = value || "";
        l.append(dl);
        break;
      }
      default:
        i.type = type;
        if (type === "password") i.autocomplete = "off";
        if (extra.maxLength) i.maxLength = extra.maxLength;
        i.value = value ?? "";
    }
    return { node: l, get };
  }

  function editor(mode, cfg) {
    const card = el("section", "card mode-card");
    card.dataset.mode = mode.key;
    card.setAttribute("aria-label", mode.name);
    const head = el("label", "mode-head");
    const sw = el("span", "switch");
    const on = el("input", "mode-f-enable");
    on.type = "checkbox";
    on.setAttribute("role", "switch");
    on.checked = Boolean(cfg.enable);
    sw.append(on);
    head.append(el("span", "mode-name", mode.name), sw);
    const body = el("div", "mode-body");
    if (mode.note) body.append(el("p", "card-sub", mode.note));

    const target = mode.number ? "talkgroup" : "reflector";
    const pick = mode.lists ? picker(mode, cfg[target]) : null;
    if (pick) {
      const part = el("div");
      part.append(el("h3", "cfg-sub", "Link at start"), pick.node);
      body.append(part);
    }
    const controls = [];
    const add = (fields, grid, checks) => {
      for (const f of fields) {
        const c = control(f, cfg[f[0]]);
        controls.push([f[0], c]);
        (f[2] === "check" ? checks : grid).append(c.node);
      }
    };
    const grid = el("div", "cfg-net-grid");
    add(mode.fields, grid, grid);
    const more = el("details", "cfg-more");
    const moreGrid = el("div", "cfg-net-grid");
    const checks = el("div", "check-row");
    add(mode.more, moreGrid, checks);
    more.append(el("summary", "", "More options"), moreGrid, checks);
    body.append(grid, more);
    card.append(head, body);

    let loaded = false;
    const show = async (byUser) => {
      body.hidden = !on.checked;
      if (!on.checked || !pick || loaded) return;
      loaded = true;
      await pick.load();
      if (byUser && pick.isEmpty()) pick.update();
    };
    on.addEventListener("change", () => show(true));
    return {
      card,
      show,
      close: () => { body.hidden = !on.checked; },
      collect: () => {
        const out = { ...cfg, enable: on.checked };
        for (const [k, c] of controls) out[k] = c.get();
        if (pick) out[target] = mode.number ? Number(pick.value()) || 0 : pick.value();
        return out;
      },
    };
  }

  function render(cfg, apiJSON) {
    api = apiJSON;
    const modes = cfg.modes || {};
    editors = MODES.map((m) => [m.key, editor(m, modes[m.key] || {})]);
    $("cfg-modes-editor").replaceChildren(...editors.map(([, e]) => e.card));
    const dmr = $("cfg-dmr-enable");
    dmr.onchange = () => { $("cfg-dmr-body").hidden = !dmr.checked; };
    dmr.onchange();
    editors.forEach(([, e]) => e.close());
    for (const k of STATION_IDS) $(`cfg-${k}-id`).value = (modes[k] || {}).id || "";
    $("cfg-modes-rfhang").value = modes.rf_hang ?? 20;
    $("cfg-modes-nethang").value = modes.net_hang ?? 20;
  }

  // Called when the section opens: the lists are only loaded when needed.
  function open() {
    editors.forEach(([, e]) => e.show(false));
  }

  function collect(base) {
    const out = { ...(base || {}) };
    for (const [k, e] of editors) out[k] = e.collect();
    for (const k of STATION_IDS) out[k].id = Math.max(0, Math.round(Number($(`cfg-${k}-id`).value) || 0));
    out.rf_hang = Number($("cfg-modes-rfhang").value) || 0;
    out.net_hang = Number($("cfg-modes-nethang").value) || 0;
    return out;
  }

  // ---- dashboard ----
  let shownKey = "";
  function renderStatus(list, apiJSON, toast) {
    api = apiJSON;
    const card = $("modes-card");
    card.hidden = !list || !list.length;
    if (card.hidden) return;
    const box = $("modes-list");
    const key = list.map((m) => m.key).join();
    if (key !== shownKey) { // keep an open chooser while only the state changes
      shownKey = key;
      box.replaceChildren(...list.map((m) => row(m, toast)));
    }
    list.forEach((m, i) => {
      const r = box.children[i];
      r.querySelector(".dot").className = `dot ${m.connected && m.supported ? "dot-ok" : m.target && m.supported ? "dot-warn" : "dot-muted"}`;
      const text = !m.supported ? "The modem's firmware does not support this mode"
        : [m.target || (m.key === "pocsag" ? "" : "Not linked"), m.name && m.name !== m.target ? m.name : "", m.connected ? "" : m.detail].filter(Boolean).join(" · ");
      r.querySelector(".mode-state").textContent = text || (m.connected ? "Connected" : "Not connected");
      const un = r.querySelector(".mode-unlink");
      if (un) un.hidden = !m.target || !m.supported;
      const ch = r.querySelector(".mode-choose");
      if (ch) ch.hidden = !m.supported;
    });
  }

  function row(m, toast) {
    const def = MODES.find((d) => d.key === m.key);
    const r = el("div", "mode-row");
    const top = el("div", "mode-row-top");
    top.append(el("span", "dot"), el("strong", "mono", m.mode), el("span", "mode-state"));
    r.append(top);
    const link = async (btn, target) => {
      btn.disabled = true;
      try {
        await api(`/api/modes/${m.key}/link`, { method: "POST", body: JSON.stringify({ target }) });
        toast(target ? `${m.mode}: linking to ${target}` : `${m.mode}: disconnected`, "ok");
      } catch (err) {
        toast(err.message, "error");
      }
      btn.disabled = false;
    };
    if (def.lists) {
      const change = el("button", "btn btn-secondary btn-sm mode-choose", "Change");
      change.type = "button";
      const un = el("button", "btn btn-secondary btn-sm mode-unlink", "Disconnect");
      un.type = "button";
      un.addEventListener("click", () => link(un, ""));
      top.append(change, un);
      let open = null;
      change.addEventListener("click", () => {
        if (open) { open.remove(); open = null; return; }
        const p = picker(def, m.target);
        const go = el("button", "btn btn-primary btn-sm", "Link");
        go.type = "button";
        go.addEventListener("click", async () => { await link(go, p.value()); if (open) { open.remove(); open = null; } });
        open = el("div", "mode-change");
        open.append(p.node, go);
        r.append(open);
        p.load();
      });
    } else {
      const d = el("details", "cfg-more");
      const ul = el("ul", "page-list");
      d.append(el("summary", "", "Pages sent"), ul);
      d.addEventListener("toggle", async () => {
        if (!d.open) return;
        const pages = await api("/api/modes/pages").catch(() => []);
        ul.replaceChildren(...(pages.length ? pages.map((p) => el("li", "", `${new Date(p.time).toLocaleTimeString()} · ${p.ric} · ${p.text || "(tone only)"}`)) : [el("li", "", "None yet")]));
      });
      r.append(d);
    }
    return r;
  }

  // What to show for a call: the mode or timeslot, and whom it is for.
  const label = (c) => c.mode || `TS${c.slot}`;
  function target(c) {
    if (c.dst_text) return c.dst_text;
    if (c.mode === "POCSAG") return c.dst_id ? `RIC ${c.dst_id}` : "—";
    return c.dst_id ? `${c.flco === "Private" ? "PC" : "TG"} ${c.dst_shown || c.dst_id}` : "—";
  }

  return { render, open, collect, renderStatus, label, target, ago };
})();
