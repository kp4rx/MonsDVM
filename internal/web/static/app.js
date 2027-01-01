(() => {
  "use strict";

  const state = {
    status: null,
    lastHeard: [],
    lhFilter: "ALL",
    lhSearch: "",
    logs: [],
    logLevel: "ALL",
    logSearch: "",
    logPaused: false,
    configLoaded: false,
    config: null,
    hwPresets: null,
    hwBoardMap: new Map(),
    hwDisplayMap: new Map(),
    wifiLoaded: false,
    flasherLoaded: false,
    flasherFormInitialized: false,
    flasherAvailable: true,
    flashing: false,
    activeTab: "dashboard",
    sections: {},
    cfgDirty: false,
    advConfig: null,
    advText: "",
    advSection: "networks", // "" shows the whole configuration
    netPresets: [],
    sse: null,
    sseRetryMs: 1000,
  };

  const $ = (id) => document.getElementById(id);

  // ==================== THEME ====================
  const THEME_CYCLE = ["dark", "light", "auto"];
  const THEME_ICONS = { dark: "☾", light: "☀", auto: "◐" };
  const THEME_LABELS = { dark: "Dark", light: "Light", auto: "Auto" };

  function applyTheme(theme) {
    if (!THEME_CYCLE.includes(theme)) theme = "dark";
    document.documentElement.setAttribute("data-theme", theme);
    const icon = $("theme-icon");
    const label = $("theme-label");
    if (icon) icon.textContent = THEME_ICONS[theme];
    if (label) label.textContent = THEME_LABELS[theme];
    try { localStorage.setItem("monsdvm_theme", theme); } catch (_) {}
  }

  function initTheme() {
    let saved = "dark";
    try { saved = localStorage.getItem("monsdvm_theme") || "dark"; } catch (_) {}
    applyTheme(saved);
    $("theme-toggle").addEventListener("click", () => {
      const cur = document.documentElement.getAttribute("data-theme") || "dark";
      const next = THEME_CYCLE[(THEME_CYCLE.indexOf(cur) + 1) % THEME_CYCLE.length];
      applyTheme(next);
    });
  }

  // ==================== TOASTS & DIALOG ====================
  function showToast(message, kind = "info") {
    const region = $("toast-region");
    const el = document.createElement("div");
    el.className = `toast ${kind === "ok" ? "toast-ok" : kind === "err" ? "toast-err" : ""}`;
    el.textContent = message;
    region.appendChild(el);
    setTimeout(() => el.remove(), 4200);
  }

  function confirmModal({ title, message, confirmLabel = "Confirm", danger = true }) {
    const dlg = $("confirm-dialog");
    $("confirm-title").textContent = title;
    $("confirm-message").textContent = message;
    const okBtn = $("confirm-ok-btn");
    okBtn.textContent = confirmLabel;
    okBtn.className = `btn ${danger ? "btn-danger" : "btn-primary"}`;

    return new Promise((resolve) => {
      const onClose = () => {
        dlg.removeEventListener("close", onClose);
        resolve(dlg.returnValue === "confirm");
      };
      dlg.addEventListener("close", onClose);
      dlg.returnValue = "cancel";
      dlg.showModal();
    });
  }

  function initDialogFallback() {
    const dlg = $("confirm-dialog");
    // Fallback light-dismiss for browsers without native closedby="any"
    dlg.addEventListener("click", (e) => {
      if (e.target === dlg) {
        dlg.close("cancel");
      }
    });
  }

  // ==================== TABS ====================
  // A location is "tab" or "tab/section". The first section is the default.
  const SECTIONS = {
    settings: ["station", "radio", "modes", "wifi", "general", "profiles"],
    system: ["logs", "maintenance", "firmware", "updates", "remote"],
  };
  // Addresses used by earlier versions.
  const OLD_LOCATIONS = {
    wifi: "settings/wifi",
    config: "settings/station",
    flasher: "system/firmware",
    logs: "system/logs",
    "settings/networks": "settings/modes",
    "settings/display": "settings/radio",
    "settings/remote": "system/remote",
    "settings/advanced": "settings/general", // and opens the editor
  };

  function goTo(location, updateHash = true) {
    if (OLD_LOCATIONS[location]) updateHash = true;
    let [tab, section] = (OLD_LOCATIONS[location] || location).split("/");
    const tabs = Array.from(document.querySelectorAll('[role="tab"]'));
    if (!tabs.some((t) => t.dataset.tab === tab)) tab = "dashboard";
    const sections = SECTIONS[tab];
    if (sections && !sections.includes(section)) section = state.sections[tab] || sections[0];

    state.activeTab = tab;
    for (const btn of tabs) {
      const active = btn.dataset.tab === tab;
      btn.setAttribute("aria-selected", active ? "true" : "false");
      btn.tabIndex = active ? 0 : -1;
      $(btn.getAttribute("aria-controls")).hidden = !active;
    }
    if (sections) {
      state.sections[tab] = section;
      const panel = $(`panel-${tab}`);
      panel.querySelectorAll("[data-sec]").forEach((el) => {
        el.hidden = !el.dataset.sec.split(" ").includes(section);
      });
      panel.querySelectorAll("[data-goto]").forEach((btn) => {
        if (btn.dataset.goto === `${tab}/${section}`) {
          btn.setAttribute("aria-current", "page");
          btn.scrollIntoView({ block: "nearest", inline: "nearest" });
          if (tab === "settings") $("cfg-title").textContent = btn.textContent;
        } else {
          btn.removeAttribute("aria-current");
        }
      });
    }

    const hash = sections ? `#${tab}/${section}` : `#${tab}`;
    if (updateHash && window.location.hash !== hash) history.replaceState(null, "", hash);

    if (tab === "selfcare") {
      loadBMProfile();
      loadTGIFSession();
      loadTGIFStatic();
    }
    if (tab === "settings") {
      if (section === "wifi") {
        if (!state.wifiLoaded) {
          state.wifiLoaded = true;
          loadWiFiStatus();
          loadWiFiSaved();
          loadWiFiAPStatus();
        }
      } else if (section === "profiles") {
        MonsProfiles.load();
      } else if (!state.configLoaded) {
        loadConfig();
      } else if (section === "modes") {
        MonsModes.open();
      }
      if (location === "settings/advanced" && !isHome) showAdvanced();
    }
    if (tab === "system") {
      if (section === "firmware") loadFlasherStatus();
      if (section === "updates") MonsUpdates.open();
      if (section === "remote") MonsRemote.open();
      if (section === "maintenance") MonsLists.open();
      if (section === "logs" && state.logs.length === 0) loadLogs();
    }
  }

  function initTabs() {
    const tabs = Array.from(document.querySelectorAll('[role="tab"]'));
    tabs.forEach((btn, idx) => {
      btn.addEventListener("click", () => goTo(btn.dataset.tab));
      btn.addEventListener("keydown", (e) => {
        let nextIdx = -1;
        if (e.key === "ArrowRight") nextIdx = (idx + 1) % tabs.length;
        else if (e.key === "ArrowLeft") nextIdx = (idx - 1 + tabs.length) % tabs.length;
        else if (e.key === "Home") nextIdx = 0;
        else if (e.key === "End") nextIdx = tabs.length - 1;
        if (nextIdx >= 0) {
          e.preventDefault();
          tabs[nextIdx].focus();
          goTo(tabs[nextIdx].dataset.tab);
        }
      });
    });
    document.addEventListener("click", (e) => {
      const link = e.target.closest("[data-goto]");
      if (link) goTo(link.dataset.goto);
    });
    const fromHash = () => goTo(window.location.hash.slice(1) || "dashboard", false);
    window.addEventListener("hashchange", fromHash);
    if (window.location.hash) fromHash();
  }

  function fmtFreqMHz(hz) {
    if (!hz || hz <= 0) return "—";
    return (hz / 1e6).toFixed(4);
  }

  function fmtUptime(sec) {
    if (!sec || sec < 0) return "0m";
    const d = Math.floor(sec / 86400);
    const h = Math.floor((sec % 86400) / 3600);
    const m = Math.floor((sec % 3600) / 60);
    if (d > 0) return `${d}d ${String(h).padStart(2, "0")}h ${String(m).padStart(2, "0")}m`;
    if (h > 0) return `${h}h ${String(m).padStart(2, "0")}m`;
    return `${m}m ${sec % 60}s`;
  }

  function fmtDuration(sec) {
    if (!sec || sec < 0) return "00:00.0";
    const m = Math.floor(sec / 60);
    const s = sec % 60;
    return `${String(m).padStart(2, "0")}:${s.toFixed(1).padStart(4, "0")}`;
  }

  function fmtShortDuration(sec) {
    if (sec == null || Number.isNaN(sec)) return "—";
    return `${sec.toFixed(1)}s`;
  }

  function fmtClock(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return "—";
    return d.toLocaleTimeString([], { hour12: false, hour: "2-digit", minute: "2-digit", second: "2-digit" });
  }

  function berClass(ber) {
    if (ber == null || Number.isNaN(ber)) return "";
    if (ber <= 1.0) return "ber-good";
    if (ber <= 3.0) return "ber-warn";
    return "ber-bad";
  }

  const regionNames = (() => {
    try {
      return typeof Intl !== "undefined" && Intl.DisplayNames
        ? new Intl.DisplayNames(["en"], { type: "region" })
        : null;
    } catch {
      return null;
    }
  })();

  function countryDisplayName(code) {
    if (!code || code.length !== 2) return "";
    const up = code.toUpperCase();
    if (regionNames) {
      try {
        const name = regionNames.of(up);
        if (name) return name;
      } catch {
        // ignore unknown region codes
      }
    }
    return up;
  }

  function countryFlagEmoji(code) {
    if (!code || !/^[A-Za-z]{2}$/.test(code)) return "";
    const up = code.toUpperCase();
    return String.fromCodePoint(
      0x1F1E6 + (up.charCodeAt(0) - 65),
      0x1F1E6 + (up.charCodeAt(1) - 65)
    );
  }

  function makeFlagNode(code) {
    const flag = countryFlagEmoji(code);
    if (!flag) return null;
    const up = code.toUpperCase();
    const label = countryDisplayName(up);
    const span = document.createElement("span");
    span.className = "flag-icon";
    span.textContent = flag;
    span.setAttribute("role", "img");
    span.setAttribute("aria-label", label || up);
    span.title = label && label !== up ? `${label} (${up})` : up;
    return span;
  }

  function validCallsignLink(cs) {
    return cs && /^[A-Z0-9/-]{3,16}$/i.test(cs) && cs !== "N0CALL";
  }

  function makeCallsignNode(callsign, srcId) {
    const label = callsign || (srcId ? String(srcId) : "—");
    if (validCallsignLink(callsign)) {
      const a = document.createElement("a");
      a.href = `https://www.qrz.com/db/${encodeURIComponent(callsign)}`;
      a.target = "_blank";
      a.rel = "noopener noreferrer";
      a.textContent = callsign;
      return a;
    }
    const span = document.createElement("span");
    span.textContent = label;
    return span;
  }

  function activeSimplexSlot(mod) {
    if (!mod || mod.duplex !== false) return 0; // 0 = duplex (both TS1 & TS2)
    return mod.slot1 && !mod.slot2 ? 1 : 2;
  }

  let lastSlotAdaptKey = "";

  function adaptSimplexUI(mod) {
    const simplexSlot = activeSimplexSlot(mod);
    const key = simplexSlot === 0 ? "duplex" : `simplex-${simplexSlot}`;
    if (key === lastSlotAdaptKey) return;
    lastSlotAdaptKey = key;

    const showTS1 = simplexSlot === 0 || simplexSlot === 1;
    const showTS2 = simplexSlot === 0 || simplexSlot === 2;
    const isDuplex = simplexSlot === 0;

    // Dashboard live slot cards
    const c1 = $("slot-card-1");
    const c2 = $("slot-card-2");
    if (c1) c1.hidden = !showTS1;
    if (c2) c2.hidden = !showTS2;

    // BrandMeister Self-Care quick buttons & default slot
    const toggle = (id, show) => {
      const el = $(id);
      if (el) el.hidden = !show;
    };
    toggle("btn-bm-drop-dyn-1", showTS1);
    toggle("btn-bm-drop-dyn-2", showTS2);
    toggle("btn-bm-drop-dyn-0", isDuplex);
    toggle("btn-bm-drop-qso-1", showTS1);
    toggle("btn-bm-drop-qso-2", showTS2);

    // TGIF Self-Care slot boxes
    const tgifBoxes = document.querySelectorAll(".tgif-slot-box");
    if (tgifBoxes.length >= 2) {
      tgifBoxes[0].hidden = !showTS1;
      tgifBoxes[1].hidden = !showTS2;
    }

    // Auto-select configured simplex slot in Self-Care dropdowns
    if (!isDuplex) {
      const val = String(simplexSlot);
      const bmSel = $("bm-slot");
      const tgifSel = $("tgif-slot");
      if (bmSel) bmSel.value = val;
      if (tgifSel) tgifSel.value = val;
    }
  }

  // ==================== HEADER & SLOTS RENDERING ====================

  function renderHeader(st) {
    const sys = st.system || {};
    const mod = st.modem || {};

    $("hdr-callsign").textContent = sys.callsign || "N0CALL";
    $("hdr-dmrid").textContent = sys.dmr_id ? String(sys.dmr_id) : "—";
    const others = (sys.modes || []).filter((m) => m !== "DMR");
    const dmr = !sys.modes || sys.modes.includes("DMR");
    $("hdr-mode").textContent = `${dmr ? "DMR " : ""}${mod.duplex ? "DUPLEX" : "SIMPLEX"}`;
    $("hdr-cc").textContent = `CC ${mod.color_code ?? 1}`;
    for (const el of document.querySelectorAll(".hdr-cc")) el.hidden = !dmr;
    $("hdr-modes").textContent = others.join(" · ");
    $("hdr-modes").hidden = others.length === 0;
    $("hdr-freqs").textContent = `RX ${fmtFreqMHz(mod.rx_freq_hz)} / TX ${fmtFreqMHz(mod.tx_freq_hz)} MHz`;
    adaptSimplexUI(mod);

    const modemDot = $("hdr-modem-dot");
    const modemTxt = $("hdr-modem-text");
    const modemDd = $("hdr-modem");
    if (mod.connected) {
      modemDot.className = "dot dot-ok";
      const shortFw = (mod.firmware || "Connected").split(" ").slice(0, 2).join(" ");
      modemTxt.textContent = shortFw;
      modemDd.title = `${mod.firmware || "Modem connected"} (${mod.port || "uart"})`;
    } else {
      modemDot.className = "dot dot-err";
      modemTxt.textContent = "Offline";
      modemDd.title = mod.port ? `Disconnected (${mod.port})` : "Modem disconnected";
    }

    $("hdr-ip").textContent = sys.ip_address || "—";

    const tempEl = $("hdr-temp");
    if (sys.cpu_temp_c > 0) {
      tempEl.textContent = `${sys.cpu_temp_c.toFixed(1)}°C`;
      tempEl.className = sys.cpu_temp_c >= 75 ? "ber-bad" : sys.cpu_temp_c >= 65 ? "ber-warn" : "";
    } else {
      tempEl.textContent = "—";
      tempEl.className = "";
    }

    const procMB = sys.proc_mem_mb ? sys.proc_mem_mb.toFixed(1) : "—";
    const sysMem = sys.mem_total_mb > 0 ? ` (${Math.round(sys.mem_used_mb)}/${Math.round(sys.mem_total_mb)}M)` : "";
    $("hdr-ram").textContent = `${procMB} MB${sysMem}`;
    $("hdr-uptime").textContent = fmtUptime(sys.uptime_sec);

    if (sys.version) { // the page came with this title, but the names can change
      const title = ["MonsDVM", sys.callsign, sys.hostname].filter(Boolean).join(" | ");
      if (document.title !== title) document.title = title;
    }
    const ver = sys.version ? `MonsDVM ${sys.version}` : "MonsDVM";
    const hostInput = $("host-name");
    if (sys.hostname && document.activeElement !== hostInput && hostInput.value === (hostInput.dataset.now || "")) {
      hostInput.value = hostInput.dataset.now = sys.hostname;
    }
    $("hdr-version").textContent = sys.hostname ? `${ver} · ${sys.hostname}` : ver;

    const dmrCount = sys.dmr_id_count != null ? sys.dmr_id_count.toLocaleString() : "—";
    $("dmrid-count-badge").textContent = `DMR IDs: ${dmrCount}`;
    MonsLists.onStatus(sys);

    $("screen-state").textContent = sys.screen ? `Now: ${sys.screen}` : "";

    const fsBadge = $("fs-badge");
    if (fsBadge) {
      if (sys.fs_read_only === true) {
        fsBadge.dataset.ro = "true";
        fsBadge.textContent = "SD RO";
        fsBadge.title = sys.fs_mode
          ? `${sys.fs_mode} — SD card protected, logs in RAM`
          : "Read-Only root — SD card protected, logs in RAM";
      } else {
        fsBadge.dataset.ro = "false";
        fsBadge.textContent = "RW";
        fsBadge.title = sys.fs_mode
          ? `Filesystem mode: ${sys.fs_mode}`
          : "Read-Write filesystem";
      }
    }
  }

  // The hotspot says for how many more seconds a card shows a finished call as its last
  // talker. From then on the browser counts itself, since its clock can differ. A later
  // answer about the same call does not bring it back.
  function noteEnd(entry, old) {
    const until = entry.show_sec ? performance.now() + entry.show_sec * 1000 : 0;
    const same = old && old.timestamp === entry.timestamp && old.shownUntil;
    entry.shownUntil = same ? Math.min(old.shownUntil, until) : until;
  }

  function lastTalker(num) {
    const e = state.lastHeard.find((x) => x.slot === num && !x.active);
    return e && e.shownUntil > performance.now() ? e : null;
  }

  function renderSlot(slotIdx, slot) {
    const num = slotIdx + 1;
    const card = $(`slot-card-${num}`);
    const stateEl = $(`slot${num}-state`);
    const netEl = $(`slot${num}-network`);
    const callEl = $(`slot${num}-callsign`);
    const nameEl = $(`slot${num}-name`);
    const targetEl = $(`slot${num}-target`);
    const flcoEl = $(`slot${num}-flco`);
    const aliasEl = $(`slot${num}-alias`);
    const placeEl = $(`slot${num}-place`);
    const berEl = $(`slot${num}-ber`);
    const lossEl = $(`slot${num}-loss`);
    const rssiEl = $(`slot${num}-rssi`);
    const durEl = $(`slot${num}-dur`);

    // An idle timeslot shows its last talker for a moment, dimmed.
    const live = Boolean(slot && slot.active);
    const last = live ? null : lastTalker(num);
    card.classList.toggle("slot-last", Boolean(last));
    if (last) {
      slot = { ...last, ber: last.ber_percent, loss: last.loss_percent, rssi: last.rssi_dbm };
    }

    $(`slot${num}-label`).textContent = (live || last) && slot.mode ? slot.mode.toUpperCase() : `TIMESLOT ${num}`;

    if (!live && !last) {
      // A long place or talkgroup name can have made the card higher. It stays so, because
      // the rest of the page would move otherwise.
      if (card.offsetHeight) card.style.minHeight = `${card.offsetHeight}px`;
      card.dataset.state = "idle";
      stateEl.textContent = "LISTENING";
      placeEl.textContent = "\u00A0";
      netEl.hidden = true;
      callEl.textContent = "Idle";
      nameEl.textContent = "Waiting for RF or network traffic";
      targetEl.textContent = "—";
      flcoEl.textContent = "Standby";
      aliasEl.textContent = "\u00A0";
      berEl.textContent = "—";
      berEl.className = "";
      lossEl.textContent = "—";
      rssiEl.textContent = "—";
      durEl.textContent = "00:00.0";
      return;
    }

    const isRF = slot.direction === "RF";
    card.dataset.state = last ? "idle" : isRF ? "rf" : "net";
    stateEl.textContent = last ? "LAST TALKER" : isRF ? "RF RX" : "NET TX";

    if (slot.network) {
      netEl.textContent = slot.network;
      netEl.hidden = false;
    } else {
      netEl.hidden = true;
    }

    const flagNode = makeFlagNode(slot.src_country);
    const csNode = makeCallsignNode(slot.src_callsign, slot.src_id);
    if (flagNode) {
      callEl.replaceChildren(flagNode, csNode);
    } else {
      callEl.replaceChildren(csNode);
    }
    const opNode = document.createElement("span");
    if (slot.src_name) opNode.className = "slot-operator";
    opNode.textContent = slot.src_name || "Name not listed";
    nameEl.replaceChildren(opNode, slot.src_id ? ` · #${slot.src_id}` : "");
    placeEl.textContent = slot.src_place || "\u00A0";

    targetEl.textContent = MonsModes.target(slot);
    flcoEl.textContent = slot.dst_name
      ? `${slot.dst_name} · ${slot.flco || "Group"}`
      : (slot.flco || "Group");
    aliasEl.textContent = slot.talker_alias ? (slot.mode ? slot.talker_alias : `TA: ${slot.talker_alias}`) : "\u00A0";

    berEl.textContent = `${(slot.ber ?? 0).toFixed(1)}%`;
    berEl.className = berClass(slot.ber ?? 0);
    lossEl.textContent = `${(slot.loss ?? 0).toFixed(1)}%`;
    rssiEl.textContent = slot.rssi ? `${slot.rssi} dBm` : "—";

    const dur = last ? last.duration_sec || 0 : computeLiveDuration(slot);
    durEl.textContent = fmtDuration(dur);
  }

  function computeLiveDuration(slot) {
    if (!slot || !slot.active) return 0;
    if (slot.started_at) {
      const startMs = Date.parse(slot.started_at);
      if (!Number.isNaN(startMs)) {
        const elapsed = (Date.now() - startMs) / 1000;
        if (elapsed >= 0 && elapsed < 7200) {
          return Math.max(elapsed, slot.duration_sec || 0);
        }
      }
    }
    return slot.duration_sec || 0;
  }

  function startSlotDurationTicker() {
    let width = window.innerWidth;
    window.addEventListener("resize", () => {
      if (width === window.innerWidth) return; // only the address bar of a phone
      width = window.innerWidth;
      for (const n of [1, 2]) $(`slot-card-${n}`).style.minHeight = "";
    });
    setInterval(() => {
      if (!state.status || !state.status.slots) return;
      for (let i = 0; i < 2; i++) {
        const slot = state.status.slots[i];
        if (slot && slot.active) {
          $(`slot${i + 1}-dur`).textContent = fmtDuration(computeLiveDuration(slot));
        } else if ($(`slot-card-${i + 1}`).classList.contains("slot-last") && !lastTalker(i + 1)) {
          renderSlot(i, slot);
        }
      }
    }, 200);
  }

  // ==================== DMR NETWORKS ====================
  function renderNetworks(networks) {
    const list = $("networks-list");
    const summary = $("networks-summary");
    const items = Array.isArray(networks) ? networks : [];

    const connectedCount = items.filter((n) => n.connected).length;
    const enabledCount = items.filter((n) => n.enabled).length;
    summary.textContent = items.length === 0
      ? "No networks configured"
      : `${connectedCount}/${enabledCount} enabled masters connected (${items.length} total)`;

    if (items.length === 0) {
      const empty = document.createElement("div");
      empty.className = "empty-state";
      empty.textContent = "No DMR networks configured. Add one in Settings → Modes.";
      list.replaceChildren(empty);
      return;
    }

    const frag = document.createDocumentFragment();
    for (const net of items) {
      const row = document.createElement("div");
      row.className = "net-row";

      const info = document.createElement("div");
      info.className = "net-info";

      const titleLine = document.createElement("div");
      titleLine.className = "net-title-line";

      const nameEl = document.createElement("span");
      nameEl.className = "net-name";
      nameEl.textContent = net.name;
      titleLine.appendChild(nameEl);

      const pill = document.createElement("span");
      let pillCls = "state-down";
      let pillLabel = net.state || "disconnected";
      if (!net.enabled) {
        pillCls = "state-disabled";
        pillLabel = "disabled";
      } else if (net.connected || net.state === "connected") {
        pillCls = "state-connected";
        pillLabel = "connected";
      } else if (net.state === "authenticating" || net.state === "configuring") {
        pillCls = "state-pending";
      }
      pill.className = `state-pill ${pillCls}`;
      pill.textContent = pillLabel;
      if (net.last_error) pill.title = net.last_error;
      titleLine.appendChild(pill);

      if (net.slot1_tg) {
        const tg1 = document.createElement("span");
        tg1.className = "pill pill-cc mono";
        tg1.textContent = net.slot1_tg_name
          ? `TS1 TG ${net.slot1_tg} · ${net.slot1_tg_name}`
          : `TS1 TG ${net.slot1_tg}`;
        if (net.slot1_tg_name) tg1.title = net.slot1_tg_name;
        titleLine.appendChild(tg1);
      }
      if (net.slot2_tg) {
        const tg2 = document.createElement("span");
        tg2.className = "pill pill-cc mono";
        tg2.textContent = net.slot2_tg_name
          ? `TS2 TG ${net.slot2_tg} · ${net.slot2_tg_name}`
          : `TS2 TG ${net.slot2_tg}`;
        if (net.slot2_tg_name) tg2.title = net.slot2_tg_name;
        titleLine.appendChild(tg2);
      }

      const hostEl = document.createElement("div");
      hostEl.className = "net-host mono";
      hostEl.textContent = `${net.address}:${net.port}`;

      const statsEl = document.createElement("div");
      statsEl.className = "net-stats mono";
      const rttTxt = net.connected && net.rtt_ms > 0 ? `${net.rtt_ms.toFixed(1)} ms` : "—";
      statsEl.textContent = `Ping ${rttTxt} · TX ${(net.tx_frames || 0).toLocaleString()} · RX ${(net.rx_frames || 0).toLocaleString()}`;

      info.append(titleLine, hostEl, statsEl);
      if (net.enabled && !net.connected && net.last_error) {
        const why = document.createElement("div");
        why.className = "net-host";
        why.textContent = `Not connected: ${net.last_error}`;
        info.append(why);
      }

      const actions = document.createElement("div");
      actions.className = "net-actions";

      const simSlot = activeSimplexSlot(state.status && state.status.modem);
      if (simSlot === 0 || simSlot === 1) {
        const unlink1 = document.createElement("button");
        unlink1.type = "button";
        unlink1.className = "btn btn-secondary btn-sm mono";
        unlink1.textContent = "Unlink TS1";
        unlink1.title = "Send TG 4000 unlink on Timeslot 1";
        unlink1.disabled = !net.enabled;
        unlink1.addEventListener("click", () => unlinkNetwork(net.name, 1, unlink1));
        actions.appendChild(unlink1);
      }

      if (simSlot === 0 || simSlot === 2) {
        const unlink2 = document.createElement("button");
        unlink2.type = "button";
        unlink2.className = "btn btn-secondary btn-sm mono";
        unlink2.textContent = "Unlink TS2";
        unlink2.title = "Send TG 4000 unlink on Timeslot 2";
        unlink2.disabled = !net.enabled;
        unlink2.addEventListener("click", () => unlinkNetwork(net.name, 2, unlink2));
        actions.appendChild(unlink2);
      }

      const sw = document.createElement("label");
      sw.className = "switch";
      const chk = document.createElement("input");
      chk.type = "checkbox";
      chk.setAttribute("role", "switch");
      chk.checked = Boolean(net.enabled);
      chk.setAttribute("aria-label", `Enable ${net.name}`);
      chk.addEventListener("change", () => toggleNetwork(net.name, chk.checked, chk));
      sw.appendChild(chk);

      actions.appendChild(sw);
      row.append(info, actions);
      frag.appendChild(row);
    }
    list.replaceChildren(frag);
  }

  async function toggleNetwork(name, enabled, inputEl) {
    inputEl.disabled = true;
    try {
      await apiJSON(`/api/networks/${encodeURIComponent(name)}/toggle`, {
        method: "POST",
        body: JSON.stringify({ enabled }),
      });
      showToast(`${name} ${enabled ? "enabled" : "disabled"}`, "ok");
      refreshStatus();
    } catch (err) {
      inputEl.checked = !enabled;
      showToast(`Toggle ${name} failed: ${err.message}`, "err");
    } finally {
      inputEl.disabled = false;
    }
  }

  async function unlinkNetwork(name, slot, btn) {
    btn.disabled = true;
    try {
      await apiJSON(`/api/networks/${encodeURIComponent(name)}/unlink`, {
        method: "POST",
        body: JSON.stringify({ slot }),
      });
      showToast(`Sent TG 4000 unlink to ${name} (TS${slot})`, "ok");
    } catch (err) {
      showToast(`Unlink ${name} TS${slot} failed: ${err.message}`, "err");
    } finally {
      btn.disabled = false;
    }
  }

  // ==================== LAST HEARD TABLE ====================
  function renderLastHeard() {
    const tbody = $("lh-tbody");
    const isSimple = document.body.classList.contains("simple-home");
    const lhHead = $("lh-heading");
    if (lhHead) lhHead.textContent = isSimple ? "Last 10 Heard" : "Last Heard";

    const q = isSimple ? "" : state.lhSearch.trim().toLowerCase();
    let filtered = state.lastHeard.filter((row) => {
      if (!isSimple && state.lhFilter !== "ALL" && row.direction !== state.lhFilter) return false;
      if (!q) return true;
      const countryLabel = row.src_country ? `${row.src_country} ${countryDisplayName(row.src_country)}` : "";
      const hay = `${row.src_callsign || ""} ${row.src_id || ""} ${row.src_name || ""} ${row.src_place || ""} ${countryLabel} ${row.talker_alias || ""} ${row.dst_id || ""} ${row.dst_shown || ""} ${row.dst_name || ""} ${row.dst_text || ""} ${row.mode || ""} ${row.network || ""}`.toLowerCase();
      return hay.includes(q);
    });
    if (isSimple && filtered.length > 10) {
      filtered = filtered.slice(0, 10);
    }

    $("lh-count").textContent = String(filtered.length);

    if (filtered.length === 0) {
      const tr = document.createElement("tr");
      const td = document.createElement("td");
      td.colSpan = 11;
      td.className = "empty-cell";
      td.textContent = state.lastHeard.length === 0
        ? "No transmissions recorded yet."
        : "No transmissions match the current filter.";
      tr.appendChild(td);
      tbody.replaceChildren(tr);
      return;
    }

    const frag = document.createDocumentFragment();
    for (const row of filtered) {
      const tr = document.createElement("tr");
      if (row.active) tr.className = "row-active";

      const tdTime = document.createElement("td");
      tdTime.className = "mono";
      tdTime.textContent = fmtClock(row.timestamp);

      const tdSlot = document.createElement("td");
      tdSlot.className = "mono";
      tdSlot.textContent = MonsModes.label(row);

      const tdDir = document.createElement("td");
      const badge = document.createElement("span");
      badge.className = `dir-badge ${row.direction === "RF" ? "dir-rf" : "dir-net"}`;
      badge.textContent = row.direction || "—";
      tdDir.appendChild(badge);

      const tdCall = document.createElement("td");
      tdCall.className = "mono lh-call-cell";
      const rowFlag = makeFlagNode(row.src_country);
      if (rowFlag) tdCall.appendChild(rowFlag);
      tdCall.appendChild(makeCallsignNode(row.src_callsign, row.src_id));

      const tdName = document.createElement("td");
      const nameParts = [];
      if (row.src_name) nameParts.push(row.src_name);
      if (row.talker_alias && row.talker_alias !== row.src_name) nameParts.push(`"${row.talker_alias}"`);
      tdName.textContent = nameParts.join(" · ") || "—";

      const tdTarget = document.createElement("td");
      const tgIdSpan = document.createElement("div");
      tgIdSpan.className = "mono tg-cell-id";
      tgIdSpan.textContent = MonsModes.target(row);
      tdTarget.appendChild(tgIdSpan);
      if (row.dst_name) {
        const tgNameSpan = document.createElement("div");
        tgNameSpan.className = "tg-cell-name";
        tgNameSpan.textContent = row.dst_name;
        tdTarget.appendChild(tgNameSpan);
      }

      const tdNet = document.createElement("td");
      tdNet.textContent = row.network || (row.direction === "RF" ? "Local RF" : "—");

      const tdDur = document.createElement("td");
      tdDur.className = "mono num";
      tdDur.textContent = row.active ? "LIVE" : fmtShortDuration(row.duration_sec);

      const tdLoss = document.createElement("td");
      tdLoss.className = "mono num";
      tdLoss.textContent = `${(row.loss_percent ?? 0).toFixed(1)}%`;

      const tdBer = document.createElement("td");
      tdBer.className = `mono num ${berClass(row.ber_percent ?? 0)}`;
      tdBer.textContent = `${(row.ber_percent ?? 0).toFixed(1)}%`;

      const tdRssi = document.createElement("td");
      tdRssi.className = "mono num";
      tdRssi.textContent = row.rssi_dbm ? `${row.rssi_dbm} dBm` : "—";

      tr.append(tdTime, tdSlot, tdDir, tdCall, tdName, tdTarget, tdNet, tdDur, tdLoss, tdBer, tdRssi);
      frag.appendChild(tr);
    }
    tbody.replaceChildren(frag);
  }

  function upsertLastHeard(entry) {
    if (!entry) return;
    const idx = state.lastHeard.findIndex((e) => e.id === entry.id && entry.id !== 0);
    noteEnd(entry, state.lastHeard[idx]);
    if (idx >= 0) {
      state.lastHeard[idx] = entry;
    } else {
      state.lastHeard.unshift(entry);
      if (state.lastHeard.length > 100) state.lastHeard.length = 100;
    }
    renderLastHeard();
    const slot = state.status && state.status.slots && state.status.slots[entry.slot - 1];
    if (slot && !slot.active) renderSlot(entry.slot - 1, slot);
  }

  function initLastHeardControls() {
    document.querySelectorAll("[data-lh-filter]").forEach((btn) => {
      btn.addEventListener("click", () => {
        document.querySelectorAll("[data-lh-filter]").forEach((b) => b.classList.remove("active"));
        btn.classList.add("active");
        state.lhFilter = btn.dataset.lhFilter;
        renderLastHeard();
      });
    });
    $("lh-search").addEventListener("input", (e) => {
      state.lhSearch = e.target.value;
      renderLastHeard();
    });
  }

  // ==================== FULL STATUS APPLY ====================
  function applyStatus(st) {
    if (!st) return;
    state.status = st;
    if (Array.isArray(st.last_heard)) {
      const old = new Map(state.lastHeard.map((e) => [e.id, e]));
      st.last_heard.forEach((e) => noteEnd(e, old.get(e.id)));
      state.lastHeard = st.last_heard;
    }
    renderHeader(st);
    MonsProfiles.onStatus(st.system || {});
    MonsUpdates.onStatus(st.system || {});
    if (Array.isArray(st.slots)) {
      renderSlot(0, st.slots[0]);
      renderSlot(1, st.slots[1]);
    }
    renderNetworks(st.networks || []);
    MonsModes.renderStatus(st.modes, apiJSON, showToast);
    if (Array.isArray(st.last_heard)) renderLastHeard();
  }

  // ==================== CONFIGURATION EDITOR ====================
  async function loadConfig() {
    const fb = $("cfg-feedback");
    fb.textContent = "Loading…";
    fb.className = "save-feedback";
    try {
      const [cfg, hw, nets] = await Promise.all([
        apiJSON("/api/config?redact=1"),
        apiJSON("/api/hardware/presets").catch(() => null),
        apiJSON("/api/network-presets").catch(() => []),
      ]);
      state.netPresets = nets;
      state.config = cfg;
      state.configLoaded = true;
      MonsProfiles.renderFormName();
      if (hw) {
        populateHardwarePresets(hw);
      }
      populateConfigForm(cfg);
      if (hw) {
        const boardSel = $("cfg-hardware-select");
        const dispSel = $("cfg-display-select");
        if (boardSel && (cfg.modem?.hardware || hw.current_board)) {
          boardSel.value = cfg.modem?.hardware || hw.current_board;
        }
        if (dispSel && (cfg.oled?.preset || hw.current_display)) {
          dispSel.value = cfg.oled?.preset || hw.current_display;
        }
        updateHardwareSpecPreview();
      }
      setConfigDirty(false);
      fb.textContent = "";
    } catch (err) {
      fb.textContent = `Load failed: ${err.message}`;
      fb.className = "save-feedback err";
    }
  }

  function populateHardwarePresets(hw) {
    state.hwPresets = hw;
    state.hwBoardMap = new Map();
    state.hwDisplayMap = new Map();

    const boardSel = $("cfg-hardware-select");
    const dispSel = $("cfg-display-select");
    if (!boardSel || !dispSel) return;

    boardSel.replaceChildren();
    const byCat = new Map();
    (hw.categories || []).forEach((c) => byCat.set(c, []));
    (hw.boards || []).forEach((b) => {
      state.hwBoardMap.set(b.id, b);
      const list = byCat.get(b.category) || [];
      list.push(b);
      byCat.set(b.category, list);
    });
    byCat.forEach((boards, cat) => {
      if (!boards.length) return;
      const grp = document.createElement("optgroup");
      grp.label = cat;
      boards.forEach((b) => {
        const opt = document.createElement("option");
        opt.value = b.id;
        opt.textContent = b.name;
        grp.appendChild(opt);
      });
      boardSel.appendChild(grp);
    });

    dispSel.replaceChildren();
    (hw.displays || []).forEach((d) => {
      state.hwDisplayMap.set(d.id, d);
      const opt = document.createElement("option");
      opt.value = d.id;
      opt.textContent = d.name;
      dispSel.appendChild(opt);
    });
  }

  function updateHardwareSpecPreview() {
    const boardSel = $("cfg-hardware-select");
    const dispSel = $("cfg-display-select");
    if (!boardSel || !dispSel) return;
    const b = state.hwBoardMap.get(boardSel.value);
    const badge = $("hw-display-mode-badge");
    if (b) {
      $("hw-spec-mode").textContent = b.duplex ? "DUPLEX (TS1+TS2)" : "SIMPLEX (TS2)";
      $("hw-spec-port").textContent = `Port: ${b.port || "—"}`;
      $("hw-spec-baud").textContent = `Baud: ${b.speed || "—"}`;
      $("hw-spec-tcxo").textContent = `TCXO: ${b.tcxo || "N/A"}`;
      $("hw-spec-flash").textContent = `Flash: ${b.flash_method || "manual"}${b.firmware_target ? " (" + b.firmware_target + ")" : ""}`;
      $("hw-spec-desc").textContent = b.description || "";
      if (badge) {
        const isDefault = !b.default_display || dispSel.value === b.default_display;
        badge.textContent = isDefault ? "Board Default" : "Custom LCD";
      }
    }
  }

  function previewBoardIntoForm(board) {
    if (!board || board.id === "custom") return;
    $("cfg-modem-protocol").value = board.protocol || "uart";
    if (board.port) $("cfg-modem-port").value = board.port;
    if (board.speed) $("cfg-modem-speed").value = String(board.speed);
    $("cfg-modem-txinvert").checked = Boolean(board.tx_invert);
    $("cfg-modem-rxinvert").checked = Boolean(board.rx_invert);
    $("cfg-modem-pttinvert").checked = Boolean(board.ptt_invert);
    $("cfg-modem-txdelay").value = board.tx_delay ?? 100;
    $("cfg-modem-rxlevel").value = board.rx_level ?? 50;
    $("cfg-modem-txlevel").value = board.tx_level ?? 50;
    $("cfg-modem-dmrtxlevel").value = board.dmr_tx_level ?? 50;
    $("cfg-modem-rflevel").value = board.rf_level ?? 100;
    $("cfg-modem-dmrdelay").value = board.dmr_delay ?? 0;

    $("cfg-duplex").checked = Boolean(board.duplex);
    $("cfg-dmr-slot1").checked = Boolean(board.slot1);
    $("cfg-dmr-slot2").checked = Boolean(board.slot2);
    if (!board.duplex && $("cfg-rx-mhz").value) {
      $("cfg-tx-mhz").value = $("cfg-rx-mhz").value;
    }

    if (board.boot0_pin) $("cfg-flasher-boot0").value = board.boot0_pin;
    if (board.reset_pin) $("cfg-flasher-reset").value = board.reset_pin;
    if (board.boot0_pin || board.reset_pin) {
      $("cfg-flasher-autoswap").checked = Boolean(board.auto_swap_polarity);
    }

    if (board.default_display) {
      const dispSel = $("cfg-display-select");
      if (dispSel) {
        dispSel.value = board.default_display;
        previewDisplayIntoForm(state.hwDisplayMap.get(board.default_display));
      }
    }
  }

  function previewDisplayIntoForm(disp) {
    if (!disp || disp.id === "custom") return;
    $("cfg-oled-enable").checked = Boolean(disp.enable);
    if (disp.type) $("cfg-oled-type").value = String(disp.type);
    if (disp.i2c_bus) $("cfg-oled-bus").value = disp.i2c_bus;
    if (disp.i2c_address) $("cfg-oled-addr").value = "0x" + disp.i2c_address.toString(16).toUpperCase();
    $("cfg-oled-rotate").checked = Boolean(disp.rotate);
    $("cfg-oled-invert").checked = Boolean(disp.invert);
    $("cfg-oled-scroll").checked = Boolean(disp.scroll);
    $("cfg-oled-logo").checked = Boolean(disp.logo_screensaver);
  }

  async function runHardwareDetect() {
    const btn = $("btn-hw-detect");
    const banner = $("hw-detect-result");
    if (!btn || !banner) return;
    btn.disabled = true;
    banner.hidden = false;
    banner.textContent = "Probing serial ports (115200 / 460800 / 230400 baud)...";
    try {
      const data = await apiJSON("/api/hardware/detect", { method: "POST" });
      const list = Array.isArray(data.detected) ? data.detected : [];
      if (!list.length) {
        banner.textContent = "No MMDVM modem responded on detected serial ports.";
        return;
      }
      const first = list[0];
      const match = first.matched_board;
      if (match) {
        $("cfg-hardware-select").value = match.id;
        previewBoardIntoForm(match);
        updateHardwareSpecPreview();
        banner.textContent = `Detected on ${first.port} @ ${first.speed} baud: ${match.name} — FW: ${first.firmware}`;
      } else {
        banner.textContent = `Detected on ${first.port} @ ${first.speed} baud (v${first.protocol_version}): ${first.firmware}`;
      }
    } catch (err) {
      banner.textContent = `Detection failed: ${err.message}`;
    } finally {
      btn.disabled = false;
    }
  }

  async function applySelectedHardware() {
    const boardId = $("cfg-hardware-select")?.value || "";
    const displayId = $("cfg-display-select")?.value || "";
    const keepOffsets = Boolean($("cfg-hw-keep-offsets")?.checked);
    const btn = $("btn-hw-apply");
    const fb = $("cfg-feedback");
    if (!boardId && !displayId) return;
    btn.disabled = true;
    fb.textContent = "Applying hardware preset & restarting engine...";
    fb.className = "save-feedback";
    try {
      await apiJSON("/api/hardware/apply", {
        method: "POST",
        body: JSON.stringify({
          board_id: boardId,
          display_id: displayId,
          preserve_offsets: keepOffsets,
          preserve_display: false,
        }),
      });
      fb.textContent = "Hardware & LCD applied!";
      fb.className = "save-feedback ok";
      await loadConfig();
      refreshStatus();
    } catch (err) {
      fb.textContent = `Apply failed: ${err.message}`;
      fb.className = "save-feedback err";
    } finally {
      btn.disabled = false;
    }
  }

  function populateConfigForm(cfg) {
    const g = cfg.general || {};
    const info = cfg.info || {};
    const m = cfg.modem || {};
    const d = cfg.dmr || {};
    const o = cfg.oled || {};
    const w = cfg.web || {};
    const fl = cfg.flasher || {};
    const l = cfg.log || {};

    $("cfg-callsign").value = g.callsign || "";
    $("cfg-general-id").value = g.id || "";
    $("cfg-timeout").value = g.timeout ?? 240;
    $("cfg-duplex").checked = Boolean(g.duplex);

    $("cfg-rx-mhz").value = info.rx_frequency ? (info.rx_frequency / 1e6).toFixed(6) : "";
    $("cfg-tx-mhz").value = info.tx_frequency ? (info.tx_frequency / 1e6).toFixed(6) : "";
    $("cfg-power").value = info.power ?? 1;
    $("cfg-lat").value = info.latitude ?? 0;
    $("cfg-lon").value = info.longitude ?? 0;
    $("cfg-height").value = info.height ?? 0;
    $("cfg-location").value = info.location || "";
    $("cfg-description").value = info.description || "";
    $("cfg-url").value = info.url || "";

    $("cfg-modem-protocol").value = m.protocol || "uart";
    $("cfg-modem-port").value = m.port || "/dev/ttyAMA0";
    $("cfg-modem-speed").value = String(m.speed || 115200);
    $("cfg-modem-txdelay").value = m.tx_delay ?? 100;
    const beacon = cfg.beacon || {};
    $("cfg-beacon-enable").checked = Boolean(beacon.enable);
    $("cfg-modem-rxoffset").value = m.rx_offset ?? 0;
    $("cfg-modem-txoffset").value = m.tx_offset ?? 0;
    $("cfg-modem-dmrdelay").value = m.dmr_delay ?? 0;
    $("cfg-modem-rxlevel").value = m.rx_level ?? 50;
    $("cfg-modem-txlevel").value = m.tx_level ?? 50;
    $("cfg-modem-dmrtxlevel").value = m.dmr_tx_level ?? 50;
    $("cfg-modem-rflevel").value = m.rf_level ?? 100;
    $("cfg-modem-rxdc").value = m.rx_dc_offset ?? 0;
    $("cfg-modem-txdc").value = m.tx_dc_offset ?? 0;
    $("cfg-modem-rssi").value = m.rssi_mapping_file || "";
    $("cfg-modem-rxinvert").checked = Boolean(m.rx_invert);
    $("cfg-modem-txinvert").checked = Boolean(m.tx_invert);
    $("cfg-modem-pttinvert").checked = Boolean(m.ptt_invert);
    $("cfg-modem-cos").checked = Boolean(m.use_cos_as_lockout);
    $("cfg-modem-debug").checked = Boolean(m.debug);

    $("cfg-dmr-enable").checked = Boolean(d.enable);
    $("cfg-dmr-id").value = d.id || g.id || "";
    $("cfg-dmr-cc").value = d.color_code ?? 1;
    $("cfg-dmr-selfonly").checked = Boolean(d.self_only);
    $("cfg-dmr-slot1").checked = Boolean(d.slot1);
    $("cfg-dmr-slot2").checked = Boolean(d.slot2);
    $("cfg-dmr-embedded").checked = Boolean(d.embedded_lc_only);
    $("cfg-dmr-dumpta").checked = Boolean(d.dump_ta_data);
    $("cfg-dmr-jitter").value = d.jitter ?? 360;
    $("cfg-dmr-callhang").value = d.call_hang ?? 3;
    $("cfg-dmr-txhang").value = d.tx_hang ?? 4;
    $("cfg-dmr-rftimeout").value = d.rf_timeout ?? 20;
    $("cfg-dmr-nettimeout").value = d.net_timeout ?? 20;
    $("cfg-dmr-ovcm").value = String(d.ovcm ?? 0);

    $("cfg-oled-enable").checked = Boolean(o.enable);
    $("cfg-oled-type").value = String(o.type || 3);
    $("cfg-oled-bus").value = o.i2c_bus || "/dev/i2c-1";
    $("cfg-oled-addr").value = "0x" + (o.i2c_address || 0x3c).toString(16).toUpperCase();
    $("cfg-oled-bright").value = o.brightness ?? 0;
    $("cfg-oled-rotate").checked = Boolean(o.rotate);
    $("cfg-oled-invert").checked = Boolean(o.invert);
    $("cfg-oled-scroll").checked = Boolean(o.scroll);
    $("cfg-oled-logo").checked = Boolean(o.logo_screensaver);

    $("cfg-screen-enable").checked = !!(cfg.screen && cfg.screen.enable);
    $("cfg-screen-theme").value = cfg.screen && cfg.screen.theme === "light" ? "light" : "dark";
    $("cfg-screen-saver").value = String((cfg.screen && cfg.screen.screensaver_minutes) || 0);
    $("cfg-web-addr").value = w.listen_addr || ":8080";
    $("cfg-web-pass").value = "";
    $("cfg-log-level").value = l.level || "info";

    $("cfg-flasher-path").value = fl.stm32flash_path || "";
    $("cfg-flasher-boot0").value = fl.boot0_pin ?? 20;
    $("cfg-flasher-reset").value = fl.reset_pin ?? 21;
    $("cfg-flasher-autoswap").checked = fl.auto_swap_polarity !== false;

    renderNetworkEditor(cfg.networks || []);
    MonsModes.render(cfg, apiJSON);
    if (state.activeTab === "settings" && state.sections.settings === "modes") MonsModes.open();
  }

  function renderNetworkEditor(networks) {
    // The first network of each known kind is always there and can only be turned
    // off, so nobody has to look for it again. Kinds that the settings do not have
    // yet come from the presets, and are saved once they were touched.
    const known = new Set();
    const cards = networks.map((net) => {
      const kind = serverListOf(net);
      const first = Boolean(kind) && !known.has(kind);
      known.add(kind);
      return buildNetworkEditorCard(net, first ? kind : "");
    });
    for (const p of state.netPresets) {
      const kind = serverListOf(p.network);
      if (!kind || known.has(kind)) continue;
      known.add(kind);
      const card = buildNetworkEditorCard(structuredClone(p.network), kind);
      card.isUnused = true;
      cards.push(card);
    }
    $("cfg-networks-editor").replaceChildren(...cards);
    showPrefixClashes();
  }

  // Two networks with the same prefix: only the first gets the calls.
  function showPrefixClashes() {
    const seen = new Map();
    for (const card of document.querySelectorAll("#cfg-networks-editor .cfg-net-card")) {
      const note = card.querySelector(".cfg-net-clash");
      const other = card.netPrefix && card.querySelector(".net-f-enabled").checked ? seen.get(card.netPrefix) : null;
      note.hidden = !other;
      if (other) note.textContent = `${card.netPrefix === "No prefix" ? `${other} has no prefix either` : `${other} has the same prefix`}, so your calls go there. Choose another prefix for one of them.`;
      else if (card.netPrefix && card.querySelector(".net-f-enabled").checked) seen.set(card.netPrefix, card.netTitle());
    }
  }

  const NETWORK_KINDS = {
    bm: { label: "BrandMeister", password: "The hotspot password from your BrandMeister account" },
    tgif: { label: "TGIF", password: "The hotspot security key from your TGIF account" },
    freedmr: { label: "FreeDMR" },
    systemx: { label: "SystemX" },
  };

  // Works out what to dial for a network from its rewrite rules.
  function dialInfo(net) {
    const rules = net.tg_rewrites || [];
    const shortcuts = rules
      .filter((r) => (r.range || 1) === 1 && r.from_id !== r.to_id)
      .map((r) => `TG ${r.from_id} on TS${r.from_slot} → TG ${r.to_id}`);
    for (const r of rules) {
      const m = /^([1-9]\d*?)(0{4,})$/.exec(String(r.from_id - r.to_id));
      if (m && r.range >= 1000) {
        const digits = m[2].length;
        const dial = (tg) => m[1] + String(tg).padStart(digits, "0");
        return {
          label: `Prefix ${m[1]}`,
          prefix: digits === 6 && m[1].length === 1 ? m[1] : "own",
          example: dial(91),
          text: `Dial ${m[1]} and then the talkgroup as ${digits} digits: TG 91 is ${dial(91)}, TG 31665 is ${dial(31665)}.`,
          shortcuts,
        };
      }
    }
    if ((net.pass_all_tg || []).length) {
      return { label: "No prefix", prefix: "0", text: "Dial the talkgroup number as it is: TG 91 is 91.", shortcuts };
    }
    const only = rules.map((r) => (r.range > 1 ? `${r.from_id}–${r.from_id + r.range - 1}` : `${r.from_id}`));
    return only.length
      ? { label: "Fixed talkgroups", text: `Only these reach this network: TG ${[...new Set(only)].join(", ")}.`, shortcuts }
      : { label: "No talkgroups", text: "Nothing you dial reaches this network. Add rewrite rules in General → Advanced.", shortcuts };
  }

  // The networks with the rewrite rules for a prefix, 0 for none.
  const presetsWith = {};
  function rulesFor(net, prefix) {
    presetsWith[prefix] ||= apiJSON(`/api/network-presets?prefix=${prefix}`).catch((err) => {
      delete presetsWith[prefix];
      throw err;
    });
    const id = { bm: "brandmeister", "": "other" }[serverListOf(net)] ?? serverListOf(net);
    return presetsWith[prefix].then((l) => {
      const n = l.find((p) => p.id === id).network;
      return Object.fromEntries(["tg_rewrites", "pc_rewrites", "type_rewrites", "src_rewrites", "pass_all_tg", "pass_all_pc"].map((k) => [k, structuredClone(n[k])]));
    });
  }

  // Which server list fits a network, "" for none.
  function serverListOf(net) {
    const s = `${net.address || ""} ${net.name || ""}`;
    if (/brandmeister|\bBM_/i.test(s)) return "bm";
    if (/tgif/i.test(s)) return "tgif";
    if (/freedmr/i.test(s)) return "freedmr";
    if (/systemx|system_x|freestar/i.test(s)) return "systemx";
    return "";
  }

  // The server lists are built in; BrandMeister's is refreshed once a day when
  // it is looked at.
  const serverLists = {};
  async function loadServers(list, show) {
    try {
      serverLists[list] ||= apiJSON(`/api/reflectors/${list}`);
      const r = await serverLists[list];
      show(r.reflectors);
      if (list !== "bm" || (r.status.age_sec && r.status.age_sec < 7 * 86400)) return;
      serverLists.bmFresh ||= apiJSON("/api/reflectors/bm/refresh", { method: "POST" });
      show((await serverLists.bmFresh).reflectors);
    } catch {
      delete serverLists[list];
      delete serverLists.bmFresh;
    }
  }

  // Adds a drop-down of servers that fills in the address and port fields.
  function addServerChoice(card, net, list) {
    const addr = card.querySelector(".net-f-address");
    const port = card.querySelector(".net-f-port");
    const name = card.querySelector(".net-f-name");
    const addrField = addr.closest(".field");
    addrField.querySelector("span").textContent = "Server address";
    const field = document.createElement("label");
    field.className = "field";
    const cap = document.createElement("span");
    cap.textContent = "Server";
    const sel = document.createElement("select");
    sel.className = "net-f-server";
    field.append(cap, sel);
    addrField.before(field);
    let servers = [];
    let typed = false;
    const sync = () => {
      const host = addr.value.trim().toLowerCase();
      const known = servers.some((s) => s.host.toLowerCase() === host);
      sel.value = known && !typed ? host : host || typed ? "other" : "";
      addrField.hidden = sel.value !== "other";
    };
    const label = (s) => {
      const country = s.country ? countryDisplayName(s.country) : "";
      const parts = list === "bm" ? [country, s.id] : [country, s.id === country ? "" : s.id];
      return parts.filter(Boolean).join(" · ");
    };
    const show = (l) => {
      servers = l;
      const opts = l.map((s) => new Option(label(s), s.host.toLowerCase()));
      opts.sort((a, b) => a.text.localeCompare(b.text));
      sel.replaceChildren(new Option("Choose a server", ""), ...opts, new Option("Other (type the address)", "other"));
      sync();
    };
    show([]);
    sel.addEventListener("change", () => {
      typed = sel.value === "other";
      if (typed) {
        addrField.hidden = false;
        addr.focus();
        return;
      }
      const s = servers.find((x) => x.host.toLowerCase() === sel.value);
      addr.value = s ? s.host : "";
      if (s) port.value = s.port;
      // WPSD-style names such as BM_3102_United_States follow the server.
      if (s && list === "bm" && /^BM_\d{4}_/.test(name.value)) {
        name.value = `BM_${s.id}_${countryDisplayName(s.country).replace(/[^A-Za-z]+/g, "_")}`;
        name.dispatchEvent(new Event("input", { bubbles: true }));
      }
      sync();
    });
    loadServers(list, show);
  }

  let netCards = 0; // for their IDs
  // kind is set for the networks that are always there, see renderNetworkEditor.
  function buildNetworkEditorCard(net, kind = "") {
    const el = (tag, cls, text) => {
      const n = document.createElement(tag);
      if (cls) n.className = cls;
      if (text !== undefined) n.textContent = text;
      return n;
    };
    const card = el("div", "cfg-net-card");
    // Settings without a field here are kept as they are. The rewrite rules are only
    // written again when another prefix is chosen.
    card.netConfig = net;
    card.addEventListener("input", () => { card.isUnused = false; });
    const known = NETWORK_KINDS[kind];
    const title = el("span", "mode-name", known ? known.label : net.name || "New network");
    card.netTitle = () => title.textContent;

    const head = el("div", "cfg-net-head");
    const enLabel = el("label", "mode-head");
    const sw = el("span", "switch");
    const enChk = el("input", "net-f-enabled");
    enChk.id = enLabel.htmlFor = `net-on-${++netCards}`;
    enChk.type = "checkbox";
    enChk.setAttribute("role", "switch");
    enChk.checked = Boolean(net.enabled);
    sw.append(enChk);
    const pill = el("span", "pill pill-mode mono");
    enLabel.append(title, pill);
    head.append(enLabel, sw);
    if (!known) {
      const rmBtn = el("button", "btn btn-danger btn-sm", "Remove");
      rmBtn.type = "button";
      rmBtn.addEventListener("click", () => {
        card.remove();
        setConfigDirty(true);
        showPrefixClashes();
        $("cfg-add-net-btn").focus();
      });
      sw.before(rmBtn);
    }

    const help = el("p", "cfg-net-dial");
    const clash = el("p", "cfg-net-clash alert-banner alert-warn");
    clash.hidden = true;

    const hide = el("label", "check-field cfg-net-hide");
    const hideChk = el("input", "net-f-hideprefix");
    hideChk.type = "checkbox";
    hideChk.checked = Boolean(net.hide_prefix);
    const hideText = el("span");
    hide.append(hideChk, hideText);

    const prefixField = el("label", "field");
    const prefixSel = el("select", "net-f-prefix");
    prefixField.append(el("span", "", "Prefix"), prefixSel);
    const own = new Option("Own rules", "own");
    prefixSel.append(own, new Option("None", "0"), ...Array.from({ length: 9 }, (_, i) => new Option(String(i + 1), String(i + 1))));
    const showDial = () => {
      const dial = dialInfo(card.netConfig);
      card.netPrefix = dial.example || dial.prefix === "0" ? dial.label : "";
      pill.textContent = dial.label;
      help.textContent = dial.text + (dial.shortcuts.length ? ` Shortcut: ${dial.shortcuts.join(", ")}.` : "");
      hideText.textContent = `Hide prefix on the displays: TG 91 instead of ${dial.example}. You still dial it.`;
      hide.hidden = !dial.example;
      prefixSel.value = card.netPrefixChoice = dial.prefix || "own";
      own.hidden = own.disabled = prefixSel.value !== "own";
    };
    showDial();
    prefixSel.addEventListener("change", async () => {
      const [from, to] = [card.netPrefixChoice, prefixSel.value];
      prefixSel.disabled = true;
      try {
        // Rules that somebody wrote in Advanced are not replaced without asking.
        const standard = from === "own" ? null : await rulesFor(card.netConfig, from);
        const plain = (rules) => JSON.stringify(Object.keys(rules).sort().map((k) => (rules[k] || []).map((x) => (typeof x === "object" ? [x.from_slot, x.from_id, x.to_slot, x.to_id, x.range || 1] : x))));
        const now = Object.fromEntries(["tg_rewrites", "pc_rewrites", "type_rewrites", "src_rewrites", "pass_all_tg", "pass_all_pc"].map((k) => [k, card.netConfig[k]]));
        const rules = await rulesFor(card.netConfig, to);
        if (!(standard && plain(standard) === plain(now)) && !await confirmModal({
          title: "Replace the rewrite rules?",
          message: `${card.netTitle()} has rewrite rules of its own. The prefix writes them anew. They are only replaced when you save.`,
          confirmLabel: "Replace",
        })) {
          prefixSel.value = from;
          return;
        }
        card.netConfig = { ...card.netConfig, ...rules };
        showDial();
        showPrefixClashes();
      } catch (err) {
        prefixSel.value = from;
        showToast(`The prefix was not changed: ${err.message}`, "err");
      } finally {
        prefixSel.disabled = false;
      }
    });

    const addField = (parent, label, cls, type, val, extra = {}, hint = "") => {
      const f = el("label", "field");
      const inp = el("input", `${cls} mono`);
      inp.type = type;
      inp.value = val ?? "";
      Object.entries(extra).forEach(([k, v]) => { inp[k] = v; });
      f.append(el("span", "", label), inp);
      if (hint) f.append(el("small", "hint", hint));
      parent.appendChild(f);
      return inp;
    };
    const grid = el("div", "cfg-net-grid");
    const more = el("details", "cfg-more");
    const moreGrid = el("div", "cfg-net-grid");
    const name = addField(known ? moreGrid : grid, known ? "Name on the displays" : "Name", "net-f-name", "text", net.name || "", { required: true });
    if (!known) name.addEventListener("input", () => { title.textContent = name.value || "Unnamed network"; });
    grid.append(prefixField);
    addField(grid, "Server", "net-f-address", "text", net.address || "", { placeholder: "e.g. dmr.example.com" });
    addField(grid, "Port", "net-f-port", "number", net.port || 62031, { min: 1, max: 65535 });
    addField(grid, "Password", "net-f-password", "password", net.password || "", { autocomplete: "new-password" }, known && known.password);
    if (kind === "tgif") {
      addField(grid, "Static talkgroups token", "net-f-tgiftoken", "password", (state.config && state.config.web || {}).tgif_static_token, { autocomplete: "off" },
        `Optional. Make one at tgif.network under Static TG API Tokens, for the ID of this hotspot${net.id ? `: ${net.id}` : ""}. It is not the password`);
    }
    if (kind === "bm") {
      addField(grid, "API key", "net-f-bmkey", "password", (state.config && state.config.web || {}).brandmeister_api_key, { autocomplete: "off" },
        "From your BrandMeister profile. Needed to change static talkgroups under Self-Care");
    }

    // The hotspot fills in its own ID where there is none. Shown here, it would stay when the
    // hotspot ID is changed.
    const c = state.config || {};
    const ownId = (c.dmr && c.dmr.id) || (c.general && c.general.id);
    addField(moreGrid, "Different hotspot ID", "net-f-id", "number", net.id && net.id !== ownId ? net.id : "", { placeholder: "Same as under Station" });
    addField(moreGrid, "Local port (0 = auto)", "net-f-localport", "number", net.local_port || 0, { min: 0, max: 65535 });
    addField(moreGrid, "Options", "net-f-options", "text", net.options || "", { placeholder: "Optional" });
    addField(moreGrid, "Talkgroup list URL", "net-f-tgurl", "url", net.tg_list_url || "", { placeholder: "Automatic" });
    const flags = el("div", "check-row");
    const mkChk = (label, cls, checked) => {
      const l = el("label", "check-field");
      const c = el("input", cls);
      c.type = "checkbox";
      c.checked = Boolean(checked);
      l.append(c, el("span", "", label));
      flags.appendChild(l);
    };
    mkChk("Send my location", "net-f-location", net.location);
    mkChk("Debug", "net-f-debug", net.debug);
    more.append(el("summary", "", "More options"), moreGrid, flags);

    const body = el("div", "cfg-net-body");
    body.append(help, clash, hide, grid, more);
    card.append(head, body);
    // The server lists are only loaded for networks that are on.
    const list = serverListOf(net);
    let listed = false;
    const show = () => {
      body.hidden = pill.hidden = !enChk.checked;
      if (enChk.checked && list && !listed) {
        listed = true;
        addServerChoice(card, net, list);
      }
    };
    enChk.addEventListener("change", () => { show(); showPrefixClashes(); });
    show();
    return card;
  }

  function collectConfigForm() {
    const base = state.config ? JSON.parse(JSON.stringify(state.config)) : {};
    const num = (id, def = 0) => {
      const v = $(id).value.trim();
      return v !== "" && Number.isFinite(Number(v)) ? Number(v) : def;
    };
    const intVal = (id, def = 0) => Math.round(num(id, def));
    const parseAddr = (s) => {
      const n = parseInt(String(s || "0x3C").trim(), 0);
      return Number.isFinite(n) && n > 0 && n <= 127 ? n : 0x3c;
    };

    const bmKey = document.querySelector("#cfg-networks-editor .net-f-bmkey");
    const tgifToken = document.querySelector("#cfg-networks-editor .net-f-tgiftoken");
    const networks = Array.from(document.querySelectorAll("#cfg-networks-editor .cfg-net-card")).filter((card) => !card.isUnused).map((card) => {
      const getVal = (sel) => card.querySelector(sel).value;
      const getChk = (sel) => card.querySelector(sel).checked;
      return {
        ...card.netConfig,
        name: getVal(".net-f-name").trim(),
        // Without a server it cannot work. checkConfigForm asks for one while DMR is on.
        enabled: getChk(".net-f-enabled") && getVal(".net-f-address").trim() !== "",
        address: getVal(".net-f-address").trim(),
        port: parseInt(getVal(".net-f-port"), 10) || 62031,
        local_port: parseInt(getVal(".net-f-localport"), 10) || 0,
        password: getVal(".net-f-password"),
        id: parseInt(getVal(".net-f-id"), 10) || 0,
        options: getVal(".net-f-options").trim(),
        tg_list_url: getVal(".net-f-tgurl").trim(),
        location: getChk(".net-f-location"),
        debug: getChk(".net-f-debug"),
        hide_prefix: getChk(".net-f-hideprefix"),
      };
    });

    return {
      ...base, // also what has no field here, such as the profile
      general: {
        ...(base.general || {}),
        callsign: $("cfg-callsign").value.trim().toUpperCase(),
        id: intVal("cfg-general-id", 0),
        timeout: intVal("cfg-timeout", 240),
        duplex: $("cfg-duplex").checked,
      },
      info: {
        ...(base.info || {}),
        rx_frequency: Math.round(num("cfg-rx-mhz", 0) * 1e6),
        tx_frequency: Math.round(num("cfg-tx-mhz", 0) * 1e6),
        power: intVal("cfg-power", 1),
        latitude: num("cfg-lat", 0),
        longitude: num("cfg-lon", 0),
        height: intVal("cfg-height", 0),
        location: $("cfg-location").value.trim(),
        description: $("cfg-description").value.trim(),
        url: $("cfg-url").value.trim(),
      },
      beacon: {
        ...(base.beacon || {}),
        enable: $("cfg-beacon-enable").checked,
      },
      modem: {
        ...(base.modem || {}),
        hardware: $("cfg-hardware-select")?.value || "",
        protocol: $("cfg-modem-protocol").value,
        port: $("cfg-modem-port").value.trim(),
        speed: intVal("cfg-modem-speed", 115200),
        rx_invert: $("cfg-modem-rxinvert").checked,
        tx_invert: $("cfg-modem-txinvert").checked,
        ptt_invert: $("cfg-modem-pttinvert").checked,
        tx_delay: intVal("cfg-modem-txdelay", 100),
        rx_offset: intVal("cfg-modem-rxoffset", 0),
        tx_offset: intVal("cfg-modem-txoffset", 0),
        dmr_delay: intVal("cfg-modem-dmrdelay", 0),
        rx_level: num("cfg-modem-rxlevel", 50),
        tx_level: num("cfg-modem-txlevel", 50),
        dmr_tx_level: num("cfg-modem-dmrtxlevel", 50),
        rf_level: num("cfg-modem-rflevel", 100),
        rx_dc_offset: intVal("cfg-modem-rxdc", 0),
        tx_dc_offset: intVal("cfg-modem-txdc", 0),
        use_cos_as_lockout: $("cfg-modem-cos").checked,
        rssi_mapping_file: $("cfg-modem-rssi").value.trim(),
        debug: $("cfg-modem-debug").checked,
      },
      dmr: {
        ...(base.dmr || {}),
        enable: $("cfg-dmr-enable").checked,
        id: intVal("cfg-dmr-id", 0),
        color_code: intVal("cfg-dmr-cc", 1),
        self_only: $("cfg-dmr-selfonly").checked,
        embedded_lc_only: $("cfg-dmr-embedded").checked,
        dump_ta_data: $("cfg-dmr-dumpta").checked,
        call_hang: intVal("cfg-dmr-callhang", 3),
        tx_hang: intVal("cfg-dmr-txhang", 4),
        slot1: $("cfg-dmr-slot1").checked,
        slot2: $("cfg-dmr-slot2").checked,
        jitter: intVal("cfg-dmr-jitter", 360),
        ovcm: intVal("cfg-dmr-ovcm", 0),
        rf_timeout: intVal("cfg-dmr-rftimeout", 20),
        net_timeout: intVal("cfg-dmr-nettimeout", 20),
      },
      oled: {
        ...(base.oled || {}),
        preset: $("cfg-display-select")?.value || "",
        enable: $("cfg-oled-enable").checked,
        type: intVal("cfg-oled-type", 3),
        i2c_bus: $("cfg-oled-bus").value.trim(),
        i2c_address: parseAddr($("cfg-oled-addr").value),
        brightness: intVal("cfg-oled-bright", 0),
        invert: $("cfg-oled-invert").checked,
        scroll: $("cfg-oled-scroll").checked,
        rotate: $("cfg-oled-rotate").checked,
        logo_screensaver: $("cfg-oled-logo").checked,
      },
      screen: { ...(base.screen || {}), enable: $("cfg-screen-enable").checked, theme: $("cfg-screen-theme").value, screensaver_minutes: Number($("cfg-screen-saver").value) },
      networks,
      modes: MonsModes.collect(base.modes),
      web: {
        ...(base.web || {}),
        enable: true,
        listen_addr: $("cfg-web-addr").value.trim() || ":8080",
        password: $("cfg-web-pass").value,
        brandmeister_api_key: bmKey ? bmKey.value.trim() : (base.web || {}).brandmeister_api_key,
        tgif_static_token: tgifToken ? tgifToken.value.trim() : (base.web || {}).tgif_static_token,
      },
      flasher: {
        ...(base.flasher || {}),
        stm32flash_path: $("cfg-flasher-path").value.trim(),
        boot0_pin: intVal("cfg-flasher-boot0", 20),
        reset_pin: intVal("cfg-flasher-reset", 21),
        auto_swap_polarity: $("cfg-flasher-autoswap").checked,
      },
      log: {
        ...(base.log || {}),
        level: $("cfg-log-level").value || "info",
      },
    };
  }

  // Finds what the hotspot would refuse, where the field can be shown. Returns true
  // if there is nothing.
  function checkConfigForm() {
    const fail = (section, field, text) => {
      goTo(`settings/${section}`);
      $("cfg-feedback").textContent = `Not saved: ${text}`;
      $("cfg-feedback").className = "save-feedback err";
      field.focus();
      return false;
    };
    const nxdn = $("cfg-nxdn-id");
    if (Number(nxdn.value) > 65535) return fail("station", nxdn, "an NXDN ID is at most 65535");
    if (!$("cfg-callsign").value.trim()) return fail("station", $("cfg-callsign"), "enter your callsign");
    if (!$("cfg-dmr-enable").checked) return true;
    for (const card of document.querySelectorAll("#cfg-networks-editor .cfg-net-card")) {
      const address = card.querySelector(".net-f-address");
      if (!card.querySelector(".net-f-enabled").checked || address.value.trim()) continue;
      const choice = card.querySelector(".net-f-server");
      return fail("modes", choice && choice.value !== "other" ? choice : address, `choose a server for ${card.netTitle()}`);
    }
    return true;
  }

  function initConfigHandlers() {
    $("cfg-reload-btn").addEventListener("click", loadConfig);
    const hwSel = $("cfg-hardware-select");
    const dispSel = $("cfg-display-select");
    if (hwSel) {
      hwSel.addEventListener("change", () => {
        const b = state.hwBoardMap.get(hwSel.value);
        previewBoardIntoForm(b);
        updateHardwareSpecPreview();
      });
    }
    if (dispSel) {
      dispSel.addEventListener("change", () => {
        const d = state.hwDisplayMap.get(dispSel.value);
        previewDisplayIntoForm(d);
        updateHardwareSpecPreview();
      });
    }
    const detectBtn = $("btn-hw-detect");
    if (detectBtn) detectBtn.addEventListener("click", runHardwareDetect);
    const applyBtn = $("btn-hw-apply");
    if (applyBtn) applyBtn.addEventListener("click", applySelectedHardware);

    const form = $("config-form");
    ["input", "change"].forEach((ev) => form.addEventListener(ev, () => setConfigDirty(true)));

    $("cfg-add-net-btn").addEventListener("click", async (e) => {
      const btn = e.currentTarget;
      // The first prefix that no network has. They can change it in the card.
      const used = new Set(Array.from(document.querySelectorAll("#cfg-networks-editor .cfg-net-card"), (c) => c.netPrefixChoice));
      const free = ["9", "7", "6", "3", "2", "1", "8", "5", "4"].find((p) => !used.has(p)) || "9";
      let net = { name: "", port: 62031 };
      btn.disabled = true;
      try {
        net = { ...net, ...await rulesFor(net, free), name: "My network", enabled: true };
      } catch (err) {
        showToast(`No network was added: ${err.message}`, "err");
        return;
      } finally {
        btn.disabled = false;
      }
      const taken = new Set(Array.from(document.querySelectorAll(".net-f-name"), (i) => i.value.trim().toLowerCase()));
      for (let n = 2; taken.has(net.name.toLowerCase()); n++) net.name = `My network ${n}`;
      const card = buildNetworkEditorCard(net);
      $("cfg-networks-editor").appendChild(card);
      setConfigDirty(true);
      showPrefixClashes();
      card.querySelector(".net-f-name").select();
    });

    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!state.configLoaded) { // the form may show another profile's settings
        $("cfg-feedback").textContent = "The settings are not loaded yet. Press Reload.";
        return;
      }
      if (!checkConfigForm()) return;
      await saveConfig(collectConfigForm(), $("cfg-save-btn"), $("cfg-feedback"));
    });
    initAdvanced();
  }

  function setConfigDirty(dirty) {
    state.cfgDirty = dirty;
    $("cfg-dirty").hidden = !dirty;
    if (dirty) $("cfg-feedback").textContent = "";
  }

  // Shows the settings of the active profile and drops all unsaved edits.
  async function reloadSettings() {
    refreshStatus();
    setConfigDirty(false);
    state.configLoaded = false;
    state.config = null;
    state.advConfig = null;
    state.advText = $("adv-editor").value = "";
    const open = state.activeTab === "settings" ? state.sections.settings : "";
    if (open && open !== "wifi" && open !== "profiles") await loadConfig();
    if ($("adv-dialog").open) await openAdvanced(true);
    if (state.activeTab === "selfcare") {
      loadBMProfile();
      loadTGIFSession();
      loadTGIFStatic();
    }
  }

  // The forms cannot be used while the profile is being switched.
  function lockSettings(on) {
    for (const el of document.querySelectorAll("#panel-settings [data-sec]")) {
      if (el.id !== "panel-wifi") el.inert = on;
    }
  }

  function initProfiles() {
    MonsProfiles.init({
      api: apiJSON, toast: showToast, confirm: confirmModal, isHome,
      unsaved: () => state.cfgDirty || unsavedLarge(),
      inCall: () => ((state.status && state.status.slots) || []).some((s) => s && s.active),
      settingsProfile: () => ((state.config || state.advConfig || {}).profile || {}).id || "",
      busy: lockSettings,
      reload: reloadSettings,
    });
  }

  // The settings forms send the whole configuration, so they must know what was
  // changed elsewhere. change(config) makes the change.
  function savedElsewhere(change) {
    const editing = Boolean(state.advConfig && advChanged());
    for (const c of [state.config, state.advConfig]) if (c) change(c);
    if (state.advConfig && !editing) showAdvancedSection();
  }

  function initLinks() {
    MonsLists.init({
      api: apiJSON, refreshStatus,
      saved: (dmr) => savedElsewhere((c) => { c.dmr = { ...c.dmr, ...dmr }; }),
    });
    MonsRemote.init({
      api: apiJSON, toast: showToast, confirmModal,
      saved: (part, on) => savedElsewhere((c) => { c[part] = { ...c[part], enable: on }; }),
    });
  }

  // Whether something typed or chosen in one of the small forms, such as a new Wi-Fi
  // network, would be lost. The large forms know themselves whether they are saved.
  const typedIn = new Set();
  document.addEventListener("input", (e) => {
    if (e.target.matches("textarea, input:not([type=checkbox], [type=radio], [type=search], [type=range])")
      && !e.target.closest("#config-form, #upd-form, #adv-editor, #lists-dmr-form")) typedIn.add(e.target);
  });
  const hasInput = () => [...typedIn].some((el) => el.isConnected && el.value !== "");

  function initUpdates() {
    MonsUpdates.init({
      api: apiJSON, toast: showToast, confirm: confirmModal, isHome,
      unsaved: () => state.cfgDirty || unsavedLarge() || MonsUpdates.unsaved() || state.flashing || hasInput(),
      settingsSaved: (s) => savedElsewhere((c) => { c.update = { ...c.update, ...s }; }),
    });
  }

  function initCalibration() {
    MonsCalibrate.init({
      api: apiJSON, toast: showToast,
      unsaved: () => state.cfgDirty || unsavedLarge(),
      saved: reloadSettings,
    });
  }

  // Saves a complete configuration and refreshes the form. Returns true on success.
  async function saveConfig(payload, btn, fb, strict = false) {
    btn.disabled = true;
    fb.textContent = "Saving…";
    fb.className = fb.className.replace(/ (ok|err)\b/g, "");
    try {
      await apiJSON(`/api/config${strict ? "?strict=1" : ""}`, { method: "PUT", body: JSON.stringify(payload) });
      await loadConfig();
      fb.textContent = "Saved and applied";
      fb.classList.add("ok");
      showToast("Settings saved and applied", "ok");
      refreshStatus();
      return true;
    } catch (err) {
      fb.textContent = `Not saved: ${err.message}`;
      fb.classList.add("err");
      return false;
    } finally {
      btn.disabled = false;
    }
  }

  // ==================== ADVANCED EDITOR ====================
  // Pretty JSON, with each rewrite rule and number list on a single line.
  function formatConfig(value) {
    return JSON.stringify(value, null, 2)
      .replace(/\{\s*"from_slot"[^{}]*\}/g, (s) => s.replace(/\s*\n\s*/g, " "))
      .replace(/\[[\s\d,]+\]/g, (s) => s.replace(/\s+/g, "").replace(/,/g, ", "));
  }

  function advFeedback(text, kind = "") {
    const fb = $("adv-feedback");
    fb.textContent = text;
    fb.className = `adv-feedback save-feedback ${kind}`;
  }

  const unsavedLarge = () => Boolean(state.advConfig && advChanged()) || MonsLists.unsaved();
  const advChanged = () => $("adv-editor").value !== state.advText;

  function showAdvancedSection() {
    const key = $("adv-section").value;
    state.advText = formatConfig(key ? state.advConfig[key] : state.advConfig);
    $("adv-editor").value = state.advText;
    $("adv-editor").scrollTop = 0;
  }

  // What nobody can change here is not shown. The hotspot keeps its own values.
  function editable(cfg) {
    const c = structuredClone(cfg);
    for (const part of ["telemetry", "remote"]) {
      for (const k of ["server", "username", "password", "key"]) if (c[part]) delete c[part][k];
    }
    if (c.update) delete c.update.server;
    return c;
  }

  function showAdvanced() {
    if (!$("adv-dialog").open) $("adv-dialog").showModal();
    openAdvanced();
  }

  async function closeAdvanced() {
    if (state.advConfig && advChanged() && !await confirmModal({
      title: "Close without saving?",
      message: "The changes in the advanced editor have not been saved.",
      confirmLabel: "Discard changes",
    })) return;
    state.advConfig = null;
    state.advText = $("adv-editor").value = "";
    $("adv-dialog").close();
  }

  async function openAdvanced(discard = false) {
    if (!discard && state.advConfig && advChanged()) return; // keep edits in progress
    try {
      state.advConfig = editable(await apiJSON("/api/config?redact=1"));
    } catch (err) {
      advFeedback(`Could not load: ${err.message}`, "err");
      return;
    }
    MonsProfiles.renderFormName();
    const sel = $("adv-section");
    sel.replaceChildren(new Option("Everything", ""), ...Object.keys(state.advConfig).map((k) => new Option(k, k)));
    sel.value = state.advSection;
    showAdvancedSection();
    advFeedback(state.cfgDirty ? "Unsaved changes in the other settings pages are not shown here." : "");
  }

  // Parses the editor. Reports a syntax error with its line and returns undefined.
  function parseAdvanced() {
    const text = $("adv-editor").value;
    try {
      return JSON.parse(text);
    } catch (err) {
      const pos = /position (\d+)/.exec(err.message);
      const line = /line (\d+)/.exec(err.message);
      const at = pos ? text.slice(0, Number(pos[1])).split("\n").length : line ? Number(line[1]) : 0;
      advFeedback(`Not valid JSON${at ? ` near line ${at}` : ""}: ${err.message}`, "err");
      if (pos) {
        $("adv-editor").focus();
        $("adv-editor").setSelectionRange(Number(pos[1]), Number(pos[1]) + 1);
      }
      return undefined;
    }
  }

  function initAdvanced() {
    const sel = $("adv-section");
    $("adv-open-btn").addEventListener("click", showAdvanced);
    $("adv-close-btn").addEventListener("click", closeAdvanced);
    // Browsers let "cancel" be stopped only once, and may close both dialogs then.
    // So the Escape key is caught before.
    document.addEventListener("keydown", (e) => {
      if (e.key !== "Escape" || !$("adv-dialog").open) return;
      e.preventDefault();
      if ($("confirm-dialog").open) $("confirm-dialog").close("cancel");
      else closeAdvanced();
    });
    $("adv-dialog").addEventListener("cancel", (e) => { // the back button of a phone
      if (e.target !== $("adv-dialog")) return;
      e.preventDefault();
      closeAdvanced();
    });
    sel.addEventListener("change", async () => {
      const next = sel.value;
      if (advChanged()) {
        sel.value = state.advSection;
        const ok = await confirmModal({
          title: "Discard changes?",
          message: "The changes in this section have not been saved.",
          confirmLabel: "Discard",
        });
        if (!ok) return;
        sel.value = next;
      }
      state.advSection = next;
      advFeedback("");
      showAdvancedSection();
    });
    $("adv-reload-btn").addEventListener("click", () => openAdvanced(true));
    $("adv-format-btn").addEventListener("click", () => {
      const value = parseAdvanced();
      if (value === undefined) return;
      $("adv-editor").value = formatConfig(value);
      advFeedback("The JSON is valid. Setting names are checked when you save.", "ok");
    });
    $("adv-save-btn").addEventListener("click", async (e) => {
      const btn = e.currentTarget;
      const value = parseAdvanced();
      if (value === undefined) return;
      if (state.cfgDirty) {
        const ok = await confirmModal({
          title: "Save from the advanced editor?",
          message: "Unsaved changes in the other settings pages will be lost.",
          confirmLabel: "Save",
        });
        if (!ok) return;
      }
      const key = sel.value;
      const payload = key ? { ...state.advConfig, [key]: value } : value;
      if (await saveConfig(payload, btn, $("adv-feedback"), true)) {
        state.advConfig = editable(state.config);
        showAdvancedSection();
      }
    });
  }

  // ==================== LOGS & ADMIN ====================
  async function loadLogs() {
    try {
      const entries = await apiJSON("/api/logs?limit=400");
      state.logs = Array.isArray(entries) ? entries : [];
      renderLogs();
    } catch (err) {
      showToast(`Failed to load logs: ${err.message}`, "err");
    }
  }

  function appendLog(entry) {
    if (!entry) return;
    state.logs.push(entry);
    if (state.logs.length > 1000) state.logs.shift();
    if (!state.logPaused) {
      renderLogs();
    }
  }

  function renderLogs() {
    const vp = $("log-viewport");
    const wasAtBottom = vp.scrollHeight - vp.scrollTop - vp.clientHeight < 36;
    const q = state.logSearch.trim().toLowerCase();

    const filtered = state.logs.filter((entry) => {
      const lvl = (entry.level || "INFO").toUpperCase();
      if (state.logLevel !== "ALL" && lvl !== state.logLevel) return false;
      if (!q) return true;
      return `${lvl} ${entry.source || ""} ${entry.message || ""}`.toLowerCase().includes(q);
    });

    $("log-count").textContent = String(filtered.length);

    const frag = document.createDocumentFragment();
    for (const entry of filtered) {
      const line = document.createElement("div");
      line.className = "log-line";

      const t = document.createElement("span");
      t.className = "log-time";
      t.textContent = fmtClock(entry.time);

      const lvl = (entry.level || "INFO").toUpperCase();
      const l = document.createElement("span");
      l.className = `log-lvl log-lvl-${lvl}`;
      l.textContent = lvl;

      const s = document.createElement("span");
      s.className = "log-src";
      s.textContent = entry.source || "sys";

      const m = document.createElement("span");
      m.className = "log-msg";
      m.textContent = entry.message || "";

      line.append(t, l, s, m);
      frag.appendChild(line);
    }
    vp.replaceChildren(frag);
    if (wasAtBottom) vp.scrollTop = vp.scrollHeight;
  }

  function initLogsAndAdmin() {
    document.querySelectorAll("[data-log-level]").forEach((btn) => {
      btn.addEventListener("click", () => {
        document.querySelectorAll("[data-log-level]").forEach((b) => b.classList.remove("active"));
        btn.classList.add("active");
        state.logLevel = btn.dataset.logLevel;
        renderLogs();
      });
    });

    $("log-search").addEventListener("input", (e) => {
      state.logSearch = e.target.value;
      renderLogs();
    });

    $("btn-log-pause").addEventListener("click", (e) => {
      state.logPaused = !state.logPaused;
      e.target.setAttribute("aria-pressed", state.logPaused ? "true" : "false");
      e.target.textContent = state.logPaused ? "Resume" : "Pause";
      if (!state.logPaused) renderLogs();
    });

    $("btn-log-clear").addEventListener("click", () => {
      state.logs = [];
      renderLogs();
    });

    $("btn-restart-engine").addEventListener("click", async () => {
      const ok = await confirmModal({
        title: "Restart MonsDVM Engine?",
        message: "This will briefly drop active RF and DMR master connections while the modem and network gateway re-initialize.",
        confirmLabel: "Restart Engine",
        danger: false,
      });
      if (!ok) return;
      try {
        await apiJSON("/api/system/restart", { method: "POST" });
        showToast("Engine restart triggered", "ok");
      } catch (err) {
        showToast(`Restart failed: ${err.message}`, "err");
      }
    });

    $("btn-reboot-pi").addEventListener("click", async () => {
      const ok = await confirmModal({
        title: "Reboot Raspberry Pi?",
        message: "The hotspot will go offline for ~30–60 seconds while the operating system reboots.",
        confirmLabel: "Reboot Now",
        danger: true,
      });
      if (!ok) return;
      try {
        await apiJSON("/api/system/power", {
          method: "POST",
          body: JSON.stringify({ action: "reboot" }),
        });
        showToast("Reboot command sent", "ok");
      } catch (err) {
        showToast(`Reboot failed: ${err.message}`, "err");
      }
    });

    for (const ev of ["input", "change"]) $("host-name").addEventListener(ev, (e) => e.stopPropagation()); // has its own button
    $("host-name").addEventListener("keydown", (e) => {
      if (e.key !== "Enter") return;
      e.preventDefault(); // not the form around it
      $("host-save").click();
    });
    $("host-save").addEventListener("click", async (e) => {
      const btn = e.currentTarget, input = $("host-name"), note = $("host-note");
      btn.disabled = true;
      note.textContent = "Saving to the SD card…";
      try {
        const d = await apiJSON("/api/system/hostname", { method: "POST", body: JSON.stringify({ hostname: input.value }) });
        input.value = input.dataset.now = new URL(d.url).hostname.replace(/\.local$/, "");
        const moved = location.hostname.endsWith(".local") && new URL(d.url).hostname !== location.hostname;
        note.textContent = `Saved. The address is ${d.url}${moved ? "; open it and log in once more" : ""}. Your router may show the old name until the hotspot restarts.`;
      } catch (err) {
        note.textContent = "";
        showToast(`Could not change the name: ${err.message}`, "err");
      }
      btn.disabled = false;
    });

    $("btn-shutdown-pi").addEventListener("click", async () => {
      const ok = await confirmModal({
        title: "Shutdown Raspberry Pi?",
        message: "The hotspot will power off completely. You will need to cycle physical power to start it again.",
        confirmLabel: "Shutdown Now",
        danger: true,
      });
      if (!ok) return;
      try {
        await apiJSON("/api/system/power", {
          method: "POST",
          body: JSON.stringify({ action: "shutdown" }),
        });
        showToast("Shutdown command sent", "ok");
      } catch (err) {
        showToast(`Shutdown failed: ${err.message}`, "err");
      }
    });
  }

  // ==================== SELF-CARE (BRANDMEISTER & TGIF) ====================
  function makeEmptyRow(colSpan, text) {
    const tr = document.createElement("tr");
    const td = document.createElement("td");
    td.colSpan = colSpan;
    td.className = "empty-cell";
    td.textContent = text;
    tr.appendChild(td);
    return tr;
  }

  function makeSlotPill(slot) {
    const sp = document.createElement("span");
    sp.className = "pill pill-cc mono";
    sp.textContent = slot === 1 ? "TS1" : "TS2";
    return sp;
  }

  let bmProfileLoading = false;
  let bmProfilePending = false;
  let tgifSessionLoading = false;

  function formatDynamicTimeout(remSec) {
    if (remSec >= 60) {
      return `${Math.floor(remSec / 60)}m ${String(remSec % 60).padStart(2, "0")}s`;
    }
    if (remSec > 0) {
      return `${remSec}s`;
    }
    return "—";
  }

  // fresh asks BrandMeister now; otherwise the hotspot may answer from memory.
  async function loadBMProfile(silent = false, fresh = false) {
    if (bmProfileLoading) {
      bmProfilePending = true;
      return;
    }
    bmProfileLoading = true;
    const btn = $("btn-bm-refresh");
    if (btn && !silent) btn.disabled = true;
    try {
      const prof = await apiJSON(`/api/bm/profile${fresh ? "?fresh=1" : ""}`);
      renderBMProfile(prof);
    } catch (err) {
      const badge = $("bm-key-badge");
      if (badge) {
        badge.className = "state-pill state-down";
        badge.textContent = "Error";
      }
      if (!silent) showToast(`BrandMeister profile error: ${err.message}`, "err");
    } finally {
      bmProfileLoading = false;
      if (btn && !silent) btn.disabled = false;
      if (bmProfilePending) {
        bmProfilePending = false;
        loadBMProfile(true, true);
      }
    }
  }

  function renderBMProfile(prof) {
    if (!prof) return;
    $("bm-dmrid").textContent = prof.dmr_id ? String(prof.dmr_id) : "—";

    const badge = $("bm-key-badge");
    const notice = $("bm-key-notice");
    if (prof.has_api_key) {
      badge.className = "state-pill state-connected";
      badge.textContent = "API key set";
      notice.hidden = true;
    } else {
      badge.className = "state-pill state-pending";
      badge.textContent = "No API key: read-only";
      notice.hidden = false;
    }

    // Static subscriptions
    const statics = Array.isArray(prof.static) ? prof.static : [];
    $("bm-static-count").textContent = String(statics.length);
    const staticTbody = $("bm-static-tbody");
    if (statics.length === 0) {
      staticTbody.replaceChildren(makeEmptyRow(4, "No static talkgroups linked."));
    } else {
      const frag = document.createDocumentFragment();
      for (const item of statics) {
        const tr = document.createElement("tr");
        const tdSlot = document.createElement("td");
        tdSlot.appendChild(makeSlotPill(item.slot));

        const tdTG = document.createElement("td");
        tdTG.className = "mono";
        tdTG.textContent = `TG ${item.talkgroup}`;

        const tdName = document.createElement("td");
        tdName.textContent = item.name || "—";

        const tdAct = document.createElement("td");
        tdAct.className = "action-cell";
        const dropBtn = document.createElement("button");
        dropBtn.type = "button";
        dropBtn.className = "btn btn-danger btn-sm";
        dropBtn.textContent = "Drop";
        dropBtn.addEventListener("click", async () => {
          dropBtn.disabled = true;
          try {
            await apiJSON(`/api/bm/static/${encodeURIComponent(item.slot)}/${encodeURIComponent(item.talkgroup)}`, {
              method: "DELETE",
            });
            showToast(`Dropped static TG ${item.talkgroup} on TS${item.slot}`, "ok");
            afterLinking(loadBMProfile);
          } catch (err) {
            showToast(`Drop failed: ${err.message}`, "err");
            dropBtn.disabled = false;
          }
        });
        tdAct.appendChild(dropBtn);
        tr.append(tdSlot, tdTG, tdName, tdAct);
        frag.appendChild(tr);
      }
      staticTbody.replaceChildren(frag);
    }

    // Dynamic subscriptions
    const dynamics = Array.isArray(prof.dynamic) ? prof.dynamic : [];
    $("bm-dynamic-count").textContent = String(dynamics.length);
    const dynTbody = $("bm-dynamic-tbody");
    if (dynamics.length === 0) {
      dynTbody.replaceChildren(makeEmptyRow(4, "No active dynamic talkgroups."));
    } else {
      const frag = document.createDocumentFragment();
      for (const item of dynamics) {
        const tr = document.createElement("tr");
        const tdSlot = document.createElement("td");
        tdSlot.appendChild(makeSlotPill(item.slot));

        const tdTG = document.createElement("td");
        tdTG.className = "mono";
        tdTG.textContent = `TG ${item.talkgroup}`;

        const tdName = document.createElement("td");
        tdName.textContent = item.name || "—";

        const tdTimeout = document.createElement("td");
        tdTimeout.className = "mono num";
        let remSec = item.timeout || 0;
        if (remSec > 1000000000) {
          tdTimeout.dataset.timeoutEpoch = String(remSec);
          remSec = Math.max(0, remSec - Math.floor(Date.now() / 1000));
        }
        tdTimeout.textContent = formatDynamicTimeout(remSec);

        tr.append(tdSlot, tdTG, tdName, tdTimeout);
        frag.appendChild(tr);
      }
      dynTbody.replaceChildren(frag);
    }

    // Favorites
    const favs = Array.isArray(prof.favorites) ? prof.favorites : [];
    $("bm-fav-count").textContent = String(favs.length);
    const favTbody = $("bm-fav-tbody");
    if (favs.length === 0) {
      favTbody.replaceChildren(makeEmptyRow(5, "No favorite talkgroups saved yet."));
    } else {
      const frag = document.createDocumentFragment();
      for (const item of favs) {
        const tr = document.createElement("tr");
        const tdSlot = document.createElement("td");
        tdSlot.appendChild(makeSlotPill(item.slot));

        const tdTG = document.createElement("td");
        tdTG.className = "mono";
        tdTG.textContent = `TG ${item.talkgroup}`;

        const tdName = document.createElement("td");
        tdName.textContent = item.name || "—";

        const tdStatus = document.createElement("td");
        const stPill = document.createElement("span");
        stPill.className = `state-pill ${item.linked ? "state-connected" : "state-disabled"}`;
        stPill.textContent = item.linked ? "Linked" : "Unlinked";
        tdStatus.appendChild(stPill);

        const tdAct = document.createElement("td");
        tdAct.className = "action-cell";

        const toggleBtn = document.createElement("button");
        toggleBtn.type = "button";
        toggleBtn.className = `btn btn-sm ${item.linked ? "btn-secondary" : "btn-primary"}`;
        toggleBtn.textContent = item.linked ? "Drop" : "Link";
        toggleBtn.addEventListener("click", async () => {
          toggleBtn.disabled = true;
          try {
            if (item.linked) {
              await apiJSON(`/api/bm/static/${encodeURIComponent(item.slot)}/${encodeURIComponent(item.talkgroup)}`, {
                method: "DELETE",
              });
              showToast(`Dropped favorite TG ${item.talkgroup} (TS${item.slot})`, "ok");
            } else {
              await apiJSON("/api/bm/static", {
                method: "POST",
                body: JSON.stringify({ slot: item.slot, tg: item.talkgroup }),
              });
              showToast(`Linked favorite TG ${item.talkgroup} (TS${item.slot})`, "ok");
            }
            afterLinking(loadBMProfile);
          } catch (err) {
            showToast(`Action failed: ${err.message}`, "err");
            toggleBtn.disabled = false;
          }
        });

        const rmBtn = document.createElement("button");
        rmBtn.type = "button";
        rmBtn.className = "btn btn-danger btn-sm";
        rmBtn.textContent = "Remove";
        rmBtn.addEventListener("click", async () => {
          rmBtn.disabled = true;
          try {
            await apiJSON(`/api/bm/favorites/${encodeURIComponent(item.slot)}/${encodeURIComponent(item.talkgroup)}`, {
              method: "DELETE",
            });
            showToast(`Removed favorite TG ${item.talkgroup} (TS${item.slot})`, "ok");
            afterLinking(loadBMProfile);
          } catch (err) {
            showToast(`Remove favorite failed: ${err.message}`, "err");
            rmBtn.disabled = false;
          }
        });

        tdAct.append(toggleBtn, rmBtn);
        tr.append(tdSlot, tdTG, tdName, tdStatus, tdAct);
        frag.appendChild(tr);
      }
      favTbody.replaceChildren(frag);
    }
  }

  async function loadTGIFSession(silent = false, fresh = false) {
    if (tgifSessionLoading) return;
    tgifSessionLoading = true;
    const btn = $("btn-tgif-refresh");
    if (btn && !silent) btn.disabled = true;
    try {
      const sess = await apiJSON(`/api/tgif/session${fresh ? "?fresh=1" : ""}`);
      renderTGIFSession(sess);
    } catch (err) {
      const badge = $("tgif-status-badge");
      if (badge) {
        badge.className = "state-pill state-down";
        badge.textContent = "Error";
      }
      if (!silent) showToast(`TGIF session error: ${err.message}`, "err");
    } finally {
      tgifSessionLoading = false;
      if (btn && !silent) btn.disabled = false;
    }
  }

  function renderTGIFSession(sess) {
    if (!sess) return;
    $("tgif-dmrid").textContent = sess.dmr_id ? String(sess.dmr_id) : "—";
    const badge = $("tgif-status-badge");
    if (sess.found) {
      badge.className = "state-pill state-connected";
      badge.textContent = "Session Active";
    } else {
      badge.className = "state-pill state-disabled";
      badge.textContent = "Not Connected";
    }

    const renderTGIFSlot = (slotNum, tg, name) => {
      const tgEl = $(`tgif-ts${slotNum}-tg`);
      const nameEl = $(`tgif-ts${slotNum}-name`);
      if (!tg || tg === 4000) {
        tgEl.textContent = tg === 4000 ? "TG 4000" : "—";
        nameEl.textContent = "Unlinked";
      } else {
        tgEl.textContent = `TG ${tg}`;
        nameEl.textContent = name || "Linked Talkgroup";
      }
    };
    renderTGIFSlot(1, sess.slot1_tg, sess.slot1_name);
    renderTGIFSlot(2, sess.slot2_tg, sess.slot2_name);
  }

  // TGIF does not want to be asked regularly. So this is not part of the refresh every
  // minute: the hotspot asks TGIF when this page opens Self-Care for the first time, and for
  // the Refresh button. Otherwise it answers from memory.
  let tgifStaticAsked = false;
  async function loadTGIFStatic(fresh = !tgifStaticAsked) {
    tgifStaticAsked = true;
    try {
      renderTGIFStatic(await apiJSON(`/api/tgif/static${fresh ? "?fresh=1" : ""}`));
    } catch (err) {
      renderTGIFStatic(null, err.message);
    }
  }

  function renderTGIFStatic(st, problem = "") {
    const slots = (st && st.slots) || [];
    const list = (st && st.static) || [];
    const usable = Boolean(st && st.has_token && st.enabled && slots.length);
    if (st && !st.has_token) problem = "To manage static talkgroups here, enter a static talkgroups token in Settings → Modes → TGIF.";
    else if (st && !usable) problem = "TGIF has turned static talkgroups off for this hotspot.";
    const notice = $("tgif-static-notice");
    notice.textContent = problem;
    notice.hidden = !problem;
    $("tgif-static-table").hidden = !st || !st.has_token;
    $("btn-tgif-link-static").hidden = $("tgif-link-note").hidden = !usable;
    $("btn-tgif-link-static").dataset.slots = slots.join(",");
    $("tgif-static-count").textContent = usable && st.limit
      ? slots.map((n) => `${slots.length > 1 ? `TS${n}: ` : ""}${list.filter((x) => x.slot === n).length} of ${st.limit}`).join(" · ")
      : String(list.length);
    $("tgif-static-tbody").replaceChildren(...(list.length ? list.map((item) => {
      const cell = (content, cls = "") => {
        const td = document.createElement("td");
        td.className = cls;
        td.append(content);
        return td;
      };
      const drop = document.createElement("button");
      drop.type = "button";
      drop.className = "btn btn-danger btn-sm";
      drop.textContent = "Drop";
      drop.setAttribute("aria-label", `Drop static TG ${item.talkgroup} on TS${item.slot}`);
      drop.addEventListener("click", async () => {
        drop.disabled = true;
        try {
          await apiJSON(`/api/tgif/static/${item.slot}/${item.talkgroup}`, { method: "DELETE" });
          showToast(`Dropped TGIF static TG ${item.talkgroup} on TS${item.slot}`, "ok");
          loadTGIFStatic(false);
        } catch (err) {
          showToast(`Drop failed: ${err.message}`, "err");
          drop.disabled = false;
        }
      });
      const tr = document.createElement("tr");
      tr.append(cell(makeSlotPill(item.slot)), cell(`TG ${item.talkgroup}`, "mono"), cell(item.name || "—"), cell(drop, "action-cell"));
      return tr;
    }) : [makeEmptyRow(4, "No static talkgroups linked.")]));
  }

  function initSelfCare() {
    $("btn-tgif-link-static").addEventListener("click", async (e) => {
      const btn = e.currentTarget;
      if (!$("tgif-link-form").reportValidity()) return;
      const slot = parseInt($("tgif-slot").value, 10);
      const tg = parseInt($("tgif-tg").value, 10);
      if (!btn.dataset.slots.split(",").includes(String(slot))) {
        showToast(`TGIF has no static talkgroups on TS${slot} for this hotspot`, "err");
        return;
      }
      btn.disabled = true;
      try {
        await apiJSON("/api/tgif/static", { method: "POST", body: JSON.stringify({ slot, tg }) });
        showToast(`Linked TGIF static TG ${tg} on TS${slot}`, "ok");
        $("tgif-tg").value = "";
        loadTGIFStatic(false);
      } catch (err) {
        showToast(`Link static failed: ${err.message}`, "err");
      } finally {
        btn.disabled = false;
      }
    });
    $("btn-bm-refresh").addEventListener("click", () => loadBMProfile(false, true));
    $("btn-tgif-refresh").addEventListener("click", () => { loadTGIFSession(false, true); loadTGIFStatic(true); });

    $("bm-link-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      const slot = parseInt($("bm-slot").value, 10);
      const tg = parseInt($("bm-tg").value, 10);
      if (!tg || tg <= 0) {
        showToast("Enter a valid talkgroup number", "err");
        return;
      }
      const btn = $("btn-bm-link-static");
      btn.disabled = true;
      try {
        await apiJSON("/api/bm/static", {
          method: "POST",
          body: JSON.stringify({ slot, tg }),
        });
        showToast(`Linked BrandMeister static TG ${tg} on TS${slot}`, "ok");
        $("bm-tg").value = "";
        afterLinking(loadBMProfile);
      } catch (err) {
        showToast(`Link static failed: ${err.message}`, "err");
      } finally {
        btn.disabled = false;
      }
    });

    $("btn-bm-save-fav").addEventListener("click", async () => {
      const slot = parseInt($("bm-slot").value, 10);
      const tg = parseInt($("bm-tg").value, 10);
      if (!tg || tg <= 0) {
        showToast("Enter a valid talkgroup number", "err");
        return;
      }
      const btn = $("btn-bm-save-fav");
      btn.disabled = true;
      try {
        await apiJSON("/api/bm/favorites", {
          method: "POST",
          body: JSON.stringify({ slot, tg, link_now: true }),
        });
        showToast(`Saved & linked favorite TG ${tg} on TS${slot}`, "ok");
        $("bm-tg").value = "";
        afterLinking(loadBMProfile);
      } catch (err) {
        showToast(`Save favorite failed: ${err.message}`, "err");
      } finally {
        btn.disabled = false;
      }
    });

    const bindBMDropDynamic = (id, slot, label) => {
      $(id).addEventListener("click", async (e) => {
        const btn = e.currentTarget;
        btn.disabled = true;
        try {
          await apiJSON("/api/bm/drop-dynamic", {
            method: "POST",
            body: JSON.stringify({ slot }),
          });
          showToast(`Dropped dynamic TGs (${label})`, "ok");
          afterLinking(loadBMProfile);
        } catch (err) {
          showToast(`Drop dynamic failed: ${err.message}`, "err");
        } finally {
          btn.disabled = false;
        }
      });
    };
    bindBMDropDynamic("btn-bm-drop-dyn-1", 1, "TS1");
    bindBMDropDynamic("btn-bm-drop-dyn-2", 2, "TS2");
    bindBMDropDynamic("btn-bm-drop-dyn-0", 0, "All Slots");

    const bindBMDropQSO = (id, slot) => {
      $(id).addEventListener("click", async (e) => {
        const btn = e.currentTarget;
        btn.disabled = true;
        try {
          await apiJSON("/api/bm/drop-qso", {
            method: "POST",
            body: JSON.stringify({ slot }),
          });
          showToast(`Dropped active QSO on TS${slot}`, "ok");
        } catch (err) {
          showToast(`Drop QSO failed: ${err.message}`, "err");
        } finally {
          btn.disabled = false;
        }
      });
    };
    bindBMDropQSO("btn-bm-drop-qso-1", 1);
    bindBMDropQSO("btn-bm-drop-qso-2", 2);

    $("btn-bm-link-favs").addEventListener("click", async (e) => {
      const btn = e.currentTarget;
      btn.disabled = true;
      try {
        await apiJSON("/api/bm/favorites/link-all", { method: "POST" });
        showToast("Linked all favorite BrandMeister talkgroups", "ok");
        afterLinking(loadBMProfile);
      } catch (err) {
        showToast(`Link all favorites failed: ${err.message}`, "err");
      } finally {
        btn.disabled = false;
      }
    });

    $("btn-bm-drop-all-static").addEventListener("click", async (e) => {
      const btn = e.currentTarget;
      const ok = await confirmModal({
        title: "Drop All Static Talkgroups?",
        message: "This will unlink all static BrandMeister talkgroups on both TS1 and TS2. Your saved favorites list will remain intact.",
        confirmLabel: "Drop All Static",
        danger: true,
      });
      if (!ok) return;
      btn.disabled = true;
      try {
        await apiJSON("/api/bm/static/drop-all", {
          method: "POST",
          body: JSON.stringify({ clear_favorites: false }),
        });
        showToast("Dropped all static BrandMeister talkgroups", "ok");
        afterLinking(loadBMProfile);
      } catch (err) {
        showToast(`Drop all static failed: ${err.message}`, "err");
      } finally {
        btn.disabled = false;
      }
    });

    $("tgif-link-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      const slot = parseInt($("tgif-slot").value, 10);
      const tg = parseInt($("tgif-tg").value, 10);
      if (!tg || tg <= 0) {
        showToast("Enter a valid TGIF talkgroup number", "err");
        return;
      }
      const btn = $("btn-tgif-link");
      btn.disabled = true;
      try {
        await apiJSON("/api/tgif/link", {
          method: "POST",
          body: JSON.stringify({ slot, tg }),
        });
        showToast(`Linked TGIF TG ${tg} on TS${slot}`, "ok");
        $("tgif-tg").value = "";
        afterLinking(loadTGIFSession);
      } catch (err) {
        showToast(`TGIF link failed: ${err.message}`, "err");
      } finally {
        btn.disabled = false;
      }
    });

    const bindTGIFUnlink = (id, slot) => {
      $(id).addEventListener("click", async (e) => {
        const btn = e.currentTarget;
        btn.disabled = true;
        try {
          await apiJSON("/api/tgif/unlink", {
            method: "POST",
            body: JSON.stringify({ slot }),
          });
          showToast(`Unlinked TGIF TS${slot} (TG 4000)`, "ok");
          afterLinking(loadTGIFSession);
        } catch (err) {
          showToast(`TGIF unlink failed: ${err.message}`, "err");
        } finally {
          btn.disabled = false;
        }
      });
    };
    bindTGIFUnlink("btn-tgif-unlink-1", 1);
    bindTGIFUnlink("btn-tgif-unlink-2", 2);
  }

  // ==================== WI-FI MANAGER ====================
  function signalFillClass(pct) {
    if (pct >= 60) return "signal-meter-fill";
    if (pct >= 30) return "signal-meter-fill sig-warn";
    return "signal-meter-fill sig-bad";
  }

  function securityBadgeClass(sec) {
    const s = String(sec || "OPEN").toUpperCase();
    if (s.includes("WPA3") || s.includes("SAE")) return "sec-badge sec-wpa3";
    if (s.includes("WPA2") || s.includes("PSK")) return "sec-badge sec-wpa2";
    if (s.includes("WPA") || s.includes("WEP")) return "sec-badge sec-wpa";
    return "sec-badge sec-open";
  }

  async function loadWiFiStatus() {
    const btn = $("btn-wifi-refresh");
    if (btn) btn.disabled = true;
    try {
      const st = await apiJSON("/api/wifi/status");
      renderWiFiStatus(st);
    } catch (err) {
      showToast(`Wi-Fi status error: ${err.message}`, "err");
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  function renderWiFiStatus(st) {
    if (!st) return;
    $("wifi-iface-badge").textContent = st.interface || "wlan0";

    const stBadge = $("wifi-state-badge");
    if (!st.available) {
      stBadge.className = "state-pill state-down";
      stBadge.textContent = "UNAVAILABLE";
    } else if (st.connected) {
      stBadge.className = "state-pill state-connected";
      stBadge.textContent = st.state || "CONNECTED";
    } else {
      stBadge.className = "state-pill state-pending";
      stBadge.textContent = st.state || "DISCONNECTED";
    }

    $("wifi-ssid").textContent = st.ssid || "—";
    $("wifi-ip").textContent = st.ip_address || "—";
    $("wifi-bssid").textContent = st.bssid || "—";
    if (st.freq_mhz > 0) {
      const ch = st.channel > 0 ? ` · Ch ${st.channel}` : "";
      $("wifi-freq").textContent = `${st.freq_mhz} MHz${ch}`;
    } else {
      $("wifi-freq").textContent = "—";
    }

    const pct = Math.max(0, Math.min(100, Number(st.signal_percent) || 0));
    const fill = $("wifi-signal-fill");
    fill.style.width = `${pct}%`;
    fill.className = signalFillClass(pct);
    $("wifi-signal-bar").setAttribute("aria-valuenow", String(pct));
    if (st.rssi_dbm && st.rssi_dbm < 0) {
      $("wifi-signal-text").textContent = `${st.rssi_dbm} dBm (${pct}%)`;
    } else if (pct > 0) {
      $("wifi-signal-text").textContent = `${pct}%`;
    } else {
      $("wifi-signal-text").textContent = "—";
    }

    if (st.country) {
      const code = String(st.country).toUpperCase();
      const sel = $("wifi-country");
      if (!Array.from(sel.options).some((o) => o.value === code)) {
        const opt = document.createElement("option");
        opt.value = code;
        opt.textContent = code;
        sel.appendChild(opt);
      }
      sel.value = code;
    }
  }

  async function scanWiFi() {
    const btn = $("btn-wifi-scan");
    btn.disabled = true;
    btn.textContent = "Scanning…";
    try {
      const res = await apiJSON("/api/wifi/scan");
      const nets = Array.isArray(res && res.networks) ? res.networks : [];
      renderWiFiScan(nets);
    } catch (err) {
      showToast(`Wi-Fi scan failed: ${err.message}`, "err");
    } finally {
      btn.disabled = false;
      btn.textContent = "Scan Wi-Fi";
    }
  }

  function renderWiFiScan(aps) {
    $("wifi-scan-count").textContent = String(aps.length);
    const tbody = $("wifi-scan-tbody");
    if (aps.length === 0) {
      tbody.replaceChildren(makeEmptyRow(5, "No nearby Wi-Fi networks detected."));
      return;
    }

    const frag = document.createDocumentFragment();
    for (const ap of aps) {
      const tr = document.createElement("tr");

      const tdSSID = document.createElement("td");
      const ssidSpan = document.createElement("strong");
      ssidSpan.textContent = ap.ssid || "(Hidden SSID)";
      tdSSID.appendChild(ssidSpan);
      if (ap.connected) {
        tdSSID.append(" ");
        const connPill = document.createElement("span");
        connPill.className = "state-pill state-connected";
        connPill.textContent = "Connected";
        tdSSID.appendChild(connPill);
      }

      const tdSec = document.createElement("td");
      const secSpan = document.createElement("span");
      const secLabel = ap.security || "OPEN";
      secSpan.className = securityBadgeClass(secLabel);
      secSpan.textContent = secLabel;
      tdSec.appendChild(secSpan);

      const tdCh = document.createElement("td");
      tdCh.className = "mono";
      const chPart = ap.channel > 0 ? `Ch ${ap.channel}` : "—";
      const freqPart = ap.freq_mhz > 0 ? ` (${ap.freq_mhz} MHz)` : "";
      tdCh.textContent = `${chPart}${freqPart}`;

      const tdSig = document.createElement("td");
      const sigWrap = document.createElement("div");
      sigWrap.className = "signal-cell";
      const meter = document.createElement("div");
      meter.className = "signal-meter";
      const pct = Math.max(0, Math.min(100, Number(ap.signal_percent) || 0));
      const fill = document.createElement("div");
      fill.className = signalFillClass(pct);
      fill.style.width = `${pct}%`;
      meter.appendChild(fill);
      const val = document.createElement("span");
      val.className = "mono signal-val";
      val.textContent = ap.rssi_dbm ? `${ap.rssi_dbm} dBm (${pct}%)` : `${pct}%`;
      sigWrap.append(meter, val);
      tdSig.appendChild(sigWrap);

      const tdAct = document.createElement("td");
      tdAct.className = "action-cell";
      const selBtn = document.createElement("button");
      selBtn.type = "button";
      selBtn.className = "btn btn-secondary btn-sm";
      selBtn.textContent = "Select";
      selBtn.addEventListener("click", () => {
        $("wifi-add-ssid").value = ap.ssid || "";
        $("wifi-add-psk").value = "";
        $("wifi-add-hidden").checked = !ap.ssid;
        $("wifi-add-form").scrollIntoView({ behavior: "smooth", block: "nearest" });
        if (secLabel === "OPEN") {
          $("btn-wifi-save").focus();
        } else {
          $("wifi-add-psk").focus();
        }
      });
      tdAct.appendChild(selBtn);

      tr.append(tdSSID, tdSec, tdCh, tdSig, tdAct);
      frag.appendChild(tr);
    }
    tbody.replaceChildren(frag);
  }

  async function loadWiFiSaved() {
    const btn = $("btn-wifi-saved-refresh");
    if (btn) btn.disabled = true;
    try {
      const res = await apiJSON("/api/wifi/networks");
      const saved = Array.isArray(res && res.networks) ? res.networks : [];
      renderWiFiSaved(saved);
    } catch (err) {
      showToast(`Load saved Wi-Fi networks failed: ${err.message}`, "err");
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  function renderWiFiSaved(nets) {
    $("wifi-saved-count").textContent = String(nets.length);
    const tbody = $("wifi-saved-tbody");
    if (nets.length === 0) {
      tbody.replaceChildren(makeEmptyRow(4, "No saved Wi-Fi networks configured."));
      return;
    }

    const frag = document.createDocumentFragment();
    for (const net of nets) {
      const tr = document.createElement("tr");

      const tdSSID = document.createElement("td");
      const nameEl = document.createElement("strong");
      nameEl.textContent = net.ssid;
      tdSSID.appendChild(nameEl);
      if (net.hidden) {
        tdSSID.append(" ");
        const hPill = document.createElement("span");
        hPill.className = "pill pill-cc";
        hPill.textContent = "Hidden";
        tdSSID.appendChild(hPill);
      }

      const tdSec = document.createElement("td");
      const secSpan = document.createElement("span");
      const secText = net.key_mgmt === "NONE" || !net.has_psk ? "OPEN" : (net.key_mgmt || "WPA-PSK");
      secSpan.className = securityBadgeClass(secText);
      secSpan.textContent = secText;
      tdSec.appendChild(secSpan);

      const tdPri = document.createElement("td");
      tdPri.className = "mono num";
      tdPri.textContent = String(net.priority ?? 0);

      const tdAct = document.createElement("td");
      tdAct.className = "action-cell";

      const connBtn = document.createElement("button");
      connBtn.type = "button";
      connBtn.className = "btn btn-primary btn-sm";
      connBtn.textContent = "Connect";
      connBtn.addEventListener("click", async () => {
        connBtn.disabled = true;
        try {
          await apiJSON("/api/wifi/connect", {
            method: "POST",
            body: JSON.stringify({ ssid: net.ssid }),
          });
          showToast(`Connecting to ${net.ssid}…`, "ok");
          setTimeout(loadWiFiStatus, 1500);
        } catch (err) {
          showToast(`Connect failed: ${err.message}`, "err");
        } finally {
          connBtn.disabled = false;
        }
      });

      const delBtn = document.createElement("button");
      delBtn.type = "button";
      delBtn.className = "btn btn-danger btn-sm";
      delBtn.textContent = "Delete";
      delBtn.addEventListener("click", async () => {
        const ok = await confirmModal({
          title: `Delete Wi-Fi "${net.ssid}"?`,
          message: `Remove "${net.ssid}" from wpa_supplicant.conf? If currently connected to this network, the hotspot may disconnect.`,
          confirmLabel: "Delete Network",
          danger: true,
        });
        if (!ok) return;
        delBtn.disabled = true;
        try {
          await apiJSON(`/api/wifi/networks/${encodeURIComponent(net.ssid)}`, {
            method: "DELETE",
          });
          showToast(`Deleted Wi-Fi network ${net.ssid}`, "ok");
          loadWiFiSaved();
          loadWiFiStatus();
        } catch (err) {
          showToast(`Delete failed: ${err.message}`, "err");
          delBtn.disabled = false;
        }
      });

      tdAct.append(connBtn, delBtn);
      tr.append(tdSSID, tdSec, tdPri, tdAct);
      frag.appendChild(tr);
    }
    tbody.replaceChildren(frag);
  }

  function initWiFi() {
    $("btn-wifi-refresh").addEventListener("click", loadWiFiStatus);
    $("btn-wifi-scan").addEventListener("click", scanWiFi);
    $("btn-wifi-saved-refresh").addEventListener("click", loadWiFiSaved);

    $("wifi-country-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      const country = $("wifi-country").value;
      const btn = $("btn-wifi-country");
      btn.disabled = true;
      try {
        await apiJSON("/api/wifi/country", {
          method: "POST",
          body: JSON.stringify({ country }),
        });
        showToast(`Wi-Fi regulatory country set to ${country}`, "ok");
        loadWiFiStatus();
      } catch (err) {
        showToast(`Save country failed: ${err.message}`, "err");
      } finally {
        btn.disabled = false;
      }
    });

    $("wifi-add-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      const ssid = $("wifi-add-ssid").value.trim();
      const psk = $("wifi-add-psk").value;
      const priority = parseInt($("wifi-add-priority").value, 10) || 0;
      const hidden = $("wifi-add-hidden").checked;
      if (!ssid) {
        showToast("SSID is required", "err");
        return;
      }
      const btn = $("btn-wifi-save");
      btn.disabled = true;
      try {
        await apiJSON("/api/wifi/networks", {
          method: "POST",
          body: JSON.stringify({ ssid, psk, priority, hidden }),
        });
        showToast(`Saved Wi-Fi "${ssid}" and reconfiguring…`, "ok");
        $("wifi-add-psk").value = "";
        loadWiFiSaved();
        setTimeout(loadWiFiStatus, 1500);
      } catch (err) {
        showToast(`Save Wi-Fi failed: ${err.message}`, "err");
      } finally {
        btn.disabled = false;
      }
    });

    initWiFiAP();
  }

  async function loadWiFiAPStatus() {
    const btn = $("btn-ap-refresh");
    if (btn) btn.disabled = true;
    try {
      const st = await apiJSON("/api/wifi/ap");
      renderWiFiAPStatus(st);
    } catch (err) {
      showToast(`Captive portal status error: ${err.message}`, "err");
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  function renderWiFiAPStatus(st) {
    if (!st) return;
    const cfg = st.config || {};
    const badge = $("ap-state-badge");
    if (badge) {
      if (st.active) {
        badge.className = "state-pill state-connected";
        badge.textContent = "AP ACTIVE";
      } else if (cfg.enabled) {
        badge.className = "state-pill state-pending";
        badge.textContent = "STANDBY";
      } else {
        badge.className = "state-pill state-disabled";
        badge.textContent = "DISABLED";
      }
    }
    const urlEl = $("ap-portal-url");
    if (urlEl) urlEl.textContent = st.portal_url || `http://${cfg.ip || "192.168.50.1"}/portal`;

    const startBtn = $("btn-ap-start");
    const stopBtn = $("btn-ap-stop");
    if (startBtn) startBtn.hidden = Boolean(st.active);
    if (stopBtn) stopBtn.hidden = !st.active;

    $("ap-enabled").checked = Boolean(cfg.enabled);
    $("ap-ssid").value = cfg.ssid || "MonsDVM-Setup";
    $("ap-password").value = cfg.password || "";
    $("ap-channel").value = String(cfg.channel || 6);
    $("ap-ip").value = cfg.ip || "192.168.50.1";
    $("ap-timeout").value = String(cfg.timeout_sec || 60);
    $("ap-retry").value = String(cfg.retry_interval_sec || 0);

    const meta = $("ap-meta");
    if (meta) {
      if (st.active) {
        meta.textContent = `Broadcasting "${cfg.ssid}" · ${st.lease_count || 0} client(s) connected`;
      } else if (st.last_error) {
        meta.textContent = `Last error: ${st.last_error}`;
      } else {
        meta.textContent = cfg.enabled
          ? `Triggers after ${cfg.timeout_sec || 60}s offline`
          : "Auto-AP fallback disabled";
      }
    }
  }

  function initWiFiAP() {
    const refBtn = $("btn-ap-refresh");
    if (refBtn) refBtn.addEventListener("click", loadWiFiAPStatus);

    const form = $("wifi-ap-form");
    if (form) {
      form.addEventListener("submit", async (e) => {
        e.preventDefault();
        const btn = $("btn-ap-save");
        btn.disabled = true;
        try {
          const payload = {
            enabled: $("ap-enabled").checked,
            ssid: $("ap-ssid").value.trim(),
            password: $("ap-password").value,
            channel: parseInt($("ap-channel").value, 10) || 6,
            ip: $("ap-ip").value.trim() || "192.168.50.1",
            timeout_sec: parseInt($("ap-timeout").value, 10) || 60,
            retry_interval_sec: parseInt($("ap-retry").value, 10) || 0,
          };
          const st = await apiJSON("/api/wifi/ap", {
            method: "PUT",
            body: JSON.stringify(payload),
          });
          state.configLoaded = false;
          renderWiFiAPStatus(st);
          showToast("Setup Captive Portal settings saved & committed", "ok");
        } catch (err) {
          showToast(`Save portal settings failed: ${err.message}`, "err");
        } finally {
          btn.disabled = false;
        }
      });
    }

    const startBtn = $("btn-ap-start");
    if (startBtn) {
      startBtn.addEventListener("click", async () => {
        const ssid = $("ap-ssid").value.trim() || "MonsDVM-Setup";
        const ip = $("ap-ip").value.trim() || "192.168.50.1";
        const ok = await confirmModal({
          title: "Start Setup AP Now?",
          message: `This will temporarily disconnect the hotspot from your current Wi-Fi and broadcast "${ssid}" (${ip}). Connect your phone or laptop to "${ssid}" to open the setup portal.`,
          confirmLabel: "Start Setup AP",
          danger: true,
        });
        if (!ok) return;
        startBtn.disabled = true;
        try {
          const res = await apiJSON("/api/wifi/ap/start", { method: "POST" });
          showToast(`Starting Setup AP "${res.ssid || ssid}" (${res.portal_url || ip})…`, "ok");
          setTimeout(loadWiFiAPStatus, 1500);
        } catch (err) {
          showToast(`Start Setup AP failed: ${err.message}`, "err");
        } finally {
          startBtn.disabled = false;
        }
      });
    }

    const stopBtn = $("btn-ap-stop");
    if (stopBtn) {
      stopBtn.addEventListener("click", async () => {
        stopBtn.disabled = true;
        try {
          await apiJSON("/api/wifi/ap/stop", { method: "POST" });
          showToast("Stopping Setup AP and reconnecting to saved Wi-Fi…", "ok");
          setTimeout(() => { loadWiFiAPStatus(); loadWiFiStatus(); }, 1500);
        } catch (err) {
          showToast(`Stop Setup AP failed: ${err.message}`, "err");
        } finally {
          stopBtn.disabled = false;
        }
      });
    }
  }

  // ==================== STM32 MODEM FIRMWARE FLASHER ====================
  const FLASH_STAGES = ["entering_bootloader", "erasing", "writing", "verifying", "rebooting", "done"];

  function fmtByteSize(bytes) {
    if (bytes == null || bytes < 0) return "0 B";
    if (bytes < 1024) return `${bytes} B`;
    return `${bytes.toLocaleString()} B (${(bytes / 1024).toFixed(1)} KB)`;
  }

  async function loadFlasherStatus() {
    const btn = $("btn-flash-refresh");
    if (btn) btn.disabled = true;
    try {
      const st = await apiJSON("/api/flasher/status");
      state.flasherLoaded = true;
      renderFlasherStatus(st);
    } catch (err) {
      const badge = $("flash-avail-badge");
      if (badge) {
        badge.className = "state-pill state-down";
        badge.textContent = "Unavailable";
      }
      showToast(`Flasher status error: ${err.message}`, "err");
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  function renderFlasherStatus(st) {
    if (!st) return;
    state.flashing = Boolean(st.flashing);
    state.flasherAvailable = Boolean(st.available);

    const badge = $("flash-avail-badge");
    const toolEl = $("flash-tool-path");
    if (st.mock) {
      badge.className = "state-pill state-pending";
      badge.textContent = "Mock Mode";
      toolEl.textContent = st.tool_path ? `Mock simulator (${st.tool_path})` : "Mock simulator active";
    } else if (st.available) {
      badge.className = "state-pill state-connected";
      badge.textContent = "stm32flash Ready";
      toolEl.textContent = st.tool_path ? `Tool: ${st.tool_path}` : "stm32flash detected in PATH";
    } else {
      badge.className = "state-pill state-down";
      badge.textContent = "stm32flash Not Found";
      toolEl.textContent = "Install stm32flash or configure its path in Configuration";
    }

    if (!state.flasherFormInitialized) {
      state.flasherFormInitialized = true;
      if (st.port) $("flash-port").value = st.port;
      if (st.boot0_pin > 0) $("flash-boot0").value = String(st.boot0_pin);
      if (st.reset_pin > 0) $("flash-reset").value = String(st.reset_pin);
      $("flash-autoswap").checked = st.auto_swap_polarity !== false;
    }

    const startBtn = $("btn-flash-start");
    startBtn.disabled = state.flashing || !st.available;

    if (st.progress) {
      renderFlashProgress(st.progress);
    }
  }

  function renderFlashProgress(prog) {
    if (!prog) return;
    const stage = String(prog.stage || "idle").toLowerCase();
    const pct = Math.max(0, Math.min(100, Number(prog.percent) || 0));

    const stageBadge = $("flash-stage-badge");
    stageBadge.textContent = stage.replace(/_/g, " ").toUpperCase();
    if (stage === "done") {
      stageBadge.className = "state-pill state-connected mono";
    } else if (stage === "error") {
      stageBadge.className = "state-pill state-down mono";
    } else if (stage === "idle") {
      stageBadge.className = "state-pill state-disabled mono";
    } else {
      stageBadge.className = "state-pill state-pending mono";
    }

    const activeIdx = FLASH_STAGES.indexOf(stage);
    const items = $("flash-stepper").querySelectorAll("li[data-flash-stage]");
    items.forEach((li, idx) => {
      li.className = "";
      if (stage === "done") {
        li.classList.add("step-done");
      } else if (stage === "error") {
        if (idx === Math.max(0, activeIdx)) li.classList.add("step-error");
      } else if (activeIdx >= 0) {
        if (idx < activeIdx) li.classList.add("step-done");
        else if (idx === activeIdx) li.classList.add("step-active");
      }
    });

    const fill = $("flash-progress-fill");
    fill.style.width = `${pct}%`;
    fill.classList.toggle("is-error", stage === "error");
    fill.classList.toggle("is-active", stage !== "idle" && stage !== "done" && stage !== "error");
    $("flash-progress-bar").setAttribute("aria-valuenow", String(pct));
    $("flash-progress-pct").textContent = `${pct}%`;

    $("flash-chip-name").textContent = prog.chip_name || "—";
    $("flash-chip-id").textContent = prog.chip_id ? `0x${prog.chip_id.toString(16).toUpperCase().padStart(4, "0")}` : "—";
    $("flash-bl-ver").textContent = prog.bootloader_ver || "—";
    if (prog.total_bytes > 0) {
      $("flash-bytes").textContent = `${(prog.bytes_written || 0).toLocaleString()} / ${prog.total_bytes.toLocaleString()} B`;
    } else {
      $("flash-bytes").textContent = "—";
    }

    $("flash-message").textContent = prog.message || (stage === "idle" ? "Ready to flash modem firmware." : stage);

    const errBox = $("flash-error");
    if (prog.error) {
      errBox.textContent = prog.error;
      errBox.hidden = false;
    } else {
      errBox.textContent = "";
      errBox.hidden = true;
    }

    const busy = stage !== "idle" && stage !== "done" && stage !== "error";
    state.flashing = busy;
    $("btn-flash-start").disabled = busy || !state.flasherAvailable;
  }

  function initFlasher() {
    $("btn-flash-refresh").addEventListener("click", loadFlasherStatus);

    $("flash-file").addEventListener("change", (e) => {
      const f = e.target.files && e.target.files[0];
      const info = $("flash-file-info");
      if (!f) {
        info.textContent = "No firmware file selected";
        return;
      }
      info.textContent = `${f.name} · ${fmtByteSize(f.size)}`;
    });

    $("flash-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      const fileInput = $("flash-file");
      const file = fileInput.files && fileInput.files[0];
      if (!file) {
        showToast("Please choose a .bin or .hex firmware file first", "err");
        return;
      }
      const port = $("flash-port").value.trim() || "/dev/ttyAMA0";
      const boot0 = parseInt($("flash-boot0").value, 10) || 20;
      const reset = parseInt($("flash-reset").value, 10) || 21;

      const ok = await confirmModal({
        title: "Flash STM32 Modem Firmware?",
        message: `Flash "${file.name}" (${fmtByteSize(file.size)}) to ${port} using BOOT0=GPIO${boot0} / NRST=GPIO${reset}? Engine & RF will pause during flashing and restart automatically.`,
        confirmLabel: "Flash Now",
        danger: true,
      });
      if (!ok) return;

      const fd = new FormData();
      fd.append("firmware", file);
      fd.append("port", port);
      fd.append("boot0_pin", String(boot0));
      fd.append("reset_pin", String(reset));
      fd.append("auto_swap_polarity", $("flash-autoswap").checked ? "true" : "false");
      fd.append("verify", $("flash-verify").checked ? "true" : "false");
      fd.append("unlock", $("flash-unlock").checked ? "true" : "false");
      fd.append("skip_vector_check", $("flash-skipvec").checked ? "true" : "false");

      const btn = $("btn-flash-start");
      btn.disabled = true;
      btn.textContent = "Flashing…";
      renderFlashProgress({
        stage: "entering_bootloader",
        percent: 2,
        message: "Uploading firmware image and entering STM32 bootloader…",
      });

      try {
        const resp = await fetch("/api/flasher/flash", {
          method: "POST",
          credentials: "same-origin",
          body: fd,
        });
        let data = null;
        try { data = await resp.json(); } catch (_) {}
        if (!resp.ok) {
          throw new Error((data && data.error) || `HTTP ${resp.status}`);
        }
        showToast(
          `Firmware flashed successfully${data && data.chip_name ? ` (${data.chip_name})` : ""}`,
          "ok",
        );
        await loadFlasherStatus();
      } catch (err) {
        renderFlashProgress({
          stage: "error",
          percent: 0,
          message: "Firmware flash failed.",
          error: err.message,
        });
        showToast(`Flash failed: ${err.message}`, "err");
      } finally {
        btn.textContent = "Flash Firmware";
        btn.disabled = state.flashing || !state.flasherAvailable;
      }
    });
  }

  // ==================== API & SSE ====================
  async function apiJSON(url, opts = {}) {
    const headers = { ...(opts.headers || {}) };
    if (opts.body && !headers["Content-Type"]) {
      headers["Content-Type"] = "application/json";
    }
    const resp = await fetch(url, { credentials: "same-origin", ...opts, headers });
    let data = null;
    try { data = await resp.json(); } catch (_) {}
    if (!resp.ok) {
      if (resp.status === 401) location.replace("/login" + location.hash);
      throw new Error((data && data.error) || `HTTP ${resp.status}`);
    }
    return data;
  }

  // The home page works without a login and only uses the public endpoints.
  const isHome = location.pathname === "/";

  async function refreshStatus() {
    try {
      const st = await apiJSON(isHome ? "/api/public/status" : "/api/status");
      applyStatus(st);
    } catch (_) {}
  }

  function setSSEBadge(kind, text) {
    const badge = $("sse-badge");
    badge.dataset.state = kind;
    $("sse-text").textContent = text;
  }

  let selfcareRefreshTimers = [];
  let sseHasConnectedOnce = false;

  function scheduleSelfCareRefresh(delaysMs) {
    for (const id of selfcareRefreshTimers) clearTimeout(id);
    selfcareRefreshTimers = [];
    for (const ms of delaysMs) {
      selfcareRefreshTimers.push(setTimeout(() => {
        if (state.activeTab === "selfcare") {
          loadBMProfile(true, true);
          loadTGIFSession(true, true);
        }
      }, ms));
    }
  }

  // Shows the result of a change now, and again when the network has caught up.
  function afterLinking(load) {
    load(false, true);
    scheduleSelfCareRefresh([5000]);
  }

  function startSelfCareTicker() {
    let pollCounter = 0;
    setInterval(() => {
      if (state.activeTab !== "selfcare" || document.hidden) return;
      const nowSec = Math.floor(Date.now() / 1000);
      let anyExpired = false;
      document.querySelectorAll("#bm-dynamic-tbody td[data-timeout-epoch]").forEach((td) => {
        const exp = parseInt(td.dataset.timeoutEpoch, 10);
        if (!Number.isNaN(exp) && exp > 0) {
          const rem = Math.max(0, exp - nowSec);
          td.textContent = formatDynamicTimeout(rem);
          if (rem === 0 && td.dataset.expiredNotified !== "1") {
            td.dataset.expiredNotified = "1";
            anyExpired = true;
          }
        }
      });
      pollCounter++;
      if (anyExpired || pollCounter >= 60) {
        pollCounter = 0;
        loadBMProfile(true, anyExpired);
        loadTGIFSession(true);
      }
    }, 1000);
  }

  // A page that the browser keeps for the back button must not keep its connection:
  // there are only 6 for each hotspot.
  window.addEventListener("pagehide", () => state.sse && state.sse.close());
  window.addEventListener("pageshow", (e) => e.persisted && connectSSE());

  function connectSSE() {
    if (state.sse) {
      state.sse.close();
      state.sse = null;
    }
    setSSEBadge("reconnecting", "CONNECTING");
    const es = new EventSource(isHome ? "/api/public/events" : "/api/events");
    state.sse = es;

    es.onopen = () => {
      state.sseRetryMs = 1000;
      setSSEBadge("live", "LIVE");
      if (sseHasConnectedOnce && state.activeTab === "selfcare") {
        loadBMProfile(true);
        loadTGIFSession(true);
      }
      sseHasConnectedOnce = true;
    };

    es.addEventListener("status", (e) => {
      try { applyStatus(JSON.parse(e.data)); } catch (_) {}
    });

    es.addEventListener("slot", (e) => {
      try {
        const slot = JSON.parse(e.data);
        if (!state.status) state.status = { slots: [{}, {}] };
        if (slot && (slot.slot === 1 || slot.slot === 2)) {
          state.status.slots[slot.slot - 1] = slot;
          renderSlot(slot.slot - 1, slot);
        }
      } catch (_) {}
    });

    es.addEventListener("last_heard", (e) => {
      try {
        const entry = JSON.parse(e.data);
        upsertLastHeard(entry);
        // Auto-refresh Self-Care after a completed RF transmission (fast check at
        // 1.5s + follow-up at 6s for BM API lag) or after a BM 4000 reply.
        if (entry && !entry.active && state.activeTab === "selfcare") {
          const isRF = entry.direction === "RF";
          const isUnlinkAck = entry.direction === "NET" && entry.src_id === 4000;
          if (isUnlinkAck) {
            scheduleSelfCareRefresh([1000, 4500]);
          } else if (isRF) {
            scheduleSelfCareRefresh([1500, 6000]);
          }
        }
      } catch (_) {}
    });

    es.addEventListener("network", (e) => {
      try {
        const net = JSON.parse(e.data);
        if (!state.status) return;
        const list = Array.isArray(state.status.networks) ? state.status.networks : [];
        const idx = list.findIndex((n) => n.name === net.name);
        if (idx >= 0) list[idx] = net;
        else list.push(net);
        state.status.networks = list;
        renderNetworks(list);
      } catch (_) {}
    });

    es.addEventListener("modem", (e) => {
      try {
        const mod = JSON.parse(e.data);
        if (!state.status) state.status = {};
        state.status.modem = mod;
        renderHeader(state.status);
      } catch (_) {}
    });

    es.addEventListener("log", (e) => {
      try { appendLog(JSON.parse(e.data)); } catch (_) {}
    });

    es.addEventListener("update", (e) => {
      try { MonsUpdates.onUpdate(JSON.parse(e.data)); } catch (_) {}
    });

    es.addEventListener("flash_progress", (e) => {
      try { renderFlashProgress(JSON.parse(e.data)); } catch (_) {}
    });

    es.onerror = () => {
      setSSEBadge("offline", "RECONNECTING");
      es.close();
      state.sse = null;
      const delay = state.sseRetryMs;
      state.sseRetryMs = Math.min(state.sseRetryMs * 2, 10000);
      setTimeout(connectSSE, delay);
      if (!isHome) refreshStatus(); // goes to the login page if the session ended
    };
  }

  // ==================== BOOTSTRAP ====================
  document.addEventListener("DOMContentLoaded", () => {
    initTheme();
    initDialogFallback();
    initProfiles();
    initLinks();
    initUpdates();
    initCalibration();
    initTabs();
    initLastHeardControls();
    initSelfCare();
    initWiFi();
    initFlasher();
    initConfigHandlers();
    initLogsAndAdmin();
    startSlotDurationTicker();
    startSelfCareTicker();
    $("btn-logout").addEventListener("click", async () => {
      try { await apiJSON("/api/auth/logout", { method: "POST" }); } catch (_) {}
      location.assign("/");
    });

    refreshStatus();
    connectSSE();
  });
})();
