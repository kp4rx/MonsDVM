"use strict";
// System → Maintenance → Lists: how old each list is, and the buttons that update
// them by hand.
window.MonsLists = (() => {
  const $ = (id) => document.getElementById(id);
  const NAMES = {
    ysf: "YSF reflectors", fcs: "FCS rooms", ref: "REF reflectors", xrf: "XRF reflectors", dcs: "DCS reflectors",
    xlx: "D-Star reflectors", p25: "P25 reflectors", nxdn: "NXDN reflectors", m17: "M17 reflectors",
    bm: "BrandMeister servers", tgif: "TGIF servers", freedmr: "FreeDMR servers", systemx: "SystemX servers",
  };
  let api = null, refreshStatus = null, saved = null;
  let dirty = false; // settings of the DMR ID database
  let busy = false; // the reflector lists are being updated

  const num = (n) => (n || 0).toLocaleString();
  const count = (n, one, many) => `${num(n)} ${n === 1 ? one : many}`;
  const since = (t) => MonsModes.ago((Date.now() - new Date(t)) / 1000);

  function feedback(id, text, kind = "") {
    $(`lists-${id}-feedback`).textContent = text;
    $(`lists-${id}-feedback`).className = `save-feedback ${kind}`;
  }

  // Called with every status.
  function onStatus(sys) {
    const state = (n, t) => (n ? `${count(n, "entry", "entries")}${t ? `, updated ${since(t)}` : ""}` : "Not downloaded yet");
    $("lists-dmr-state").textContent = state(sys.dmr_id_count, sys.dmr_id_updated);
    $("lists-tg-state").textContent = state(sys.tg_count, sys.tg_updated);
  }

  function age(l) {
    if (l.error) return `not updated: ${l.error}`;
    if (l.age_sec) return `updated ${MonsModes.ago(l.age_sec)}`;
    return l.count ? "came with MonsDVM" : "not downloaded yet";
  }

  function showHosts(lists) {
    $("lists-hosts").replaceChildren(...lists.map((l) => {
      const li = document.createElement("li");
      const name = document.createElement("span");
      name.textContent = NAMES[l.kind] || l.kind.toUpperCase();
      const st = document.createElement("span");
      st.textContent = `${num(l.count)}, ${age(l)}`;
      if (l.error) st.className = "list-error";
      li.append(name, st);
      return li;
    }));
    $("lists-hosts-btn").hidden = !lists.length;
    if (!lists.length) feedback("hosts", "None of the modes and networks that are on needs a list.");
  }

  // The sources; DVRef's license asks for this. Links only to web pages.
  function showCredits(list) {
    const link = (text, url) => {
      if (!/^https?:\/\//.test(url || "")) return document.createTextNode(text);
      return Object.assign(document.createElement("a"), { textContent: text, href: url, target: "_blank", rel: "noopener noreferrer" });
    };
    const box = $("lists-credits");
    box.replaceChildren("Sources: ");
    list.forEach((c, i) => {
      if (i) box.append(", ");
      box.append(link(c.text, c.url));
      if (c.license === "CC-BY-4.0") box.append(" (", link(c.license, "https://creativecommons.org/licenses/by/4.0/"), ")");
      else if (c.license) box.append(` (${c.license})`);
    });
    box.hidden = !list.length;
  }

  async function open() {
    if (busy) return;
    try {
      const r = await api("/api/lists");
      if (busy) return;
      feedback("hosts", "");
      showHosts(r.lists || []);
      showCredits(r.credits || []);
    } catch (err) {
      feedback("hosts", `Could not load the state: ${err.message}`, "err");
    }
  }

  // Runs one update. work() returns the text to show.
  async function run(id, work) {
    const btn = $(`lists-${id}-btn`);
    btn.disabled = true;
    btn.textContent = "Updating…";
    feedback(id, "");
    try {
      feedback(id, ...await work());
    } catch (err) {
      feedback(id, `Not updated: ${err.message}`, "err");
    }
    btn.disabled = false;
    btn.textContent = "Update";
    refreshStatus();
  }

  // ---- Settings of the DMR ID database ----
  const redacted = "/api/config?redact=1"; // the hotspot keeps what is hidden

  async function loadSettings() {
    if (dirty) return;
    const { dmr = {} } = await api(redacted);
    if (dirty) return;
    $("lists-dmr-days").value = Math.round((dmr.dmr_id_reload_hrs ?? 168) / 24);
    $("lists-dmr-url").value = dmr.dmr_id_url || "https://radioid.net/static/user.csv";
    $("lists-dmr-file").value = dmr.dmr_id_file || "";
    $("lists-dmr-fields").disabled = false;
  }

  async function saveSettings(e) {
    e.preventDefault();
    // Automatic downloads are at least 7 days apart; 0 turns them off.
    const days = Number($("lists-dmr-days").value);
    const dmr = {
      dmr_id_reload_hrs: (days > 0 ? Math.max(7, days) : 0) * 24,
      dmr_id_url: $("lists-dmr-url").value.trim(),
      dmr_id_file: $("lists-dmr-file").value.trim(),
    };
    $("lists-dmr-fields").disabled = true;
    settingsNote("Saving…");
    try {
      const cfg = await api(redacted);
      cfg.dmr = { ...cfg.dmr, ...dmr };
      await api("/api/config", { method: "PUT", body: JSON.stringify(cfg) });
      dirty = false;
      saved(dmr);
      settingsNote("Saved and applied", "ok");
      await loadSettings();
    } catch (err) {
      settingsNote(`Not saved: ${err.message}`, "err");
    }
    $("lists-dmr-fields").disabled = false;
  }

  function settingsNote(text, kind = "") {
    $("lists-dmr-saved").textContent = text;
    $("lists-dmr-saved").className = `save-feedback ${kind}`;
  }

  function initSettings() {
    $("lists-dmr-form").addEventListener("submit", saveSettings);
    $("lists-dmr-form").addEventListener("input", () => { dirty = true; settingsNote(""); });
    $("lists-dmr-more").addEventListener("toggle", () => {
      if ($("lists-dmr-more").open) loadSettings().catch((err) => settingsNote(`Could not load: ${err.message}`, "err"));
    });
  }

  const post = (url) => api(url, { method: "POST" });

  function init(hooks) {
    ({ api, refreshStatus, saved } = hooks);
    initSettings();
    $("lists-dmr-btn").addEventListener("click", () => run("dmr", async () =>
      [`Updated: ${count((await post("/api/dmrids/update")).count, "entry", "entries")}`, "ok"]));
    $("lists-tg-btn").addEventListener("click", () => run("tg", async () =>
      [`Updated: ${count((await post("/api/talkgroups/update")).count, "name", "names")}`, "ok"]));
    $("lists-hosts-btn").addEventListener("click", async () => {
      busy = true;
      await run("hosts", async () => {
        const r = await post("/api/lists/refresh");
        const lists = r.lists || [];
        showHosts(lists);
        showCredits(r.credits || []);
        if (r.message) return [r.message[0].toUpperCase() + r.message.slice(1), "err"];
        const bad = lists.filter((l) => l.error).length;
        if (bad) return [`${bad} of ${lists.length} lists could not be updated. The old ones stay in use.`, "err"];
        return ["Updated", "ok"];
      });
      busy = false;
    });
  }

  return { init, open, onStatus, unsaved: () => dirty };
})();
