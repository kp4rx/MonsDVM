"use strict";
// Software updates: the notice in the header, and System → Updates.
window.MonsUpdates = (() => {
  const $ = (id) => document.getElementById(id);
  const WORK = {
    waiting: "waiting for idle channels",
    downloading: "downloading",
    installing: "installing",
    restarting: "restarting",
  };
  const DAYS = ["daily", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"];
  const dayName = (d) => d[0].toUpperCase() + d.slice(1);
  const KEEP = "monsdvm_update"; // survives the reload of the page and a login
  const TRIED = "monsdvm_reloaded"; // the version for which this page was reloaded

  // From app.js: api, toast, confirm, isHome, unsaved() and
  // settingsSaved(settings), for the other forms with the configuration.
  let app = null;
  let up = null;        // last answer of /api/update
  // Version of the program that this page came from.
  const running = (document.querySelector('meta[name="monsdvm-version"]') || {}).content || "";
  let available = "";   // from the status
  let lost = 0;         // since when the hotspot does not answer
  let job = null;       // the update being followed: {to, last, back}
  let edited = false;   // the settings form has unsaved changes
  let checking = false;
  let sending = false;  // a button was pressed: its answer counts, not a poll
  let timer = 0;
  let asked = 0;        // number of the newest request

  // The new version runs already, but goes back to the old one if it has problems.
  const trial = () => Boolean(up && job && up.state === "installing" && (job.system ? (up.system || {}).trial : up.version === job.to));
  const working = () => Boolean(up && WORK[up.state]);
  const system = () => Boolean(job && job.system); // it is about Alpine, not about MonsDVM
  const visible = () => !document.hidden && $("panel-updates").getClientRects().length > 0;
  const when = (t) => new Date(t * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });

  function follow(next) {
    job = next;
    try {
      if (job) sessionStorage.setItem(KEEP, JSON.stringify(job));
      else sessionStorage.removeItem(KEEP);
    } catch (_) {}
  }

  // A new program has new page files, and so has the old one if it comes back. This is
  // asked with every status, so the page reloads as soon as nothing would be lost: no
  // unsaved settings and no open dialog, such as a calibration. It reloads only once for
  // a version. If that did not help, the notice stays.
  function checkVersion(version) {
    if (!version || !running) return;
    if (version === running) {
      $("upd-reload").hidden = true;
      try { sessionStorage.removeItem(TRIED); } catch (_) {}
      return;
    }
    if (!document.querySelector("dialog[open]") && (app.isHome || !app.unsaved())) {
      try {
        if (sessionStorage.getItem(TRIED) !== version) {
          sessionStorage.setItem(TRIED, version);
          return location.reload();
        }
      } catch (_) {} // without a memory it could reload forever
    }
    $("upd-reload").hidden = false;
  }

  // Called with every status.
  function onStatus(sys) {
    checkVersion(sys.version);
    const found = sys.update_version || "";
    if (found !== available) {
      available = found;
      if (!app.isHome) load();
    }
    renderPill();
  }

  function workText() {
    if (lost) return "restarting";
    if (trial()) return system() ? "testing the new system" : "testing the new version";
    return up.state === "downloading" ? `downloading ${up.progress} %` : WORK[up.state];
  }

  function renderPill() {
    const busy = job && (lost || working());
    const text = busy ? `${system() ? "System update" : "Update"} ${job.to}: ${workText()}` : available ? `Update available: ${available}` : newSystem();
    const pill = $("hdr-update");
    if (pill.textContent !== text) pill.textContent = text;
    pill.hidden = !text;
  }

  // The notice about a system, if there is one.
  function newSystem() {
    const a = ((up || {}).system || {}).available;
    return a ? (a.security ? "Security update available" : "System update available") : "";
  }

  const results = () => JSON.stringify([up.last || null, (up.system || {}).last || null]);

  function schedule() {
    clearTimeout(timer); // otherwise the hotspot tells when something changes
    if (job || visible()) timer = setTimeout(load, job ? 2000 : 10000);
  }

  async function load() {
    const mine = ++asked;
    if (sending || (!job && document.hidden)) return schedule();
    try {
      const answer = await app.api("/api/update", { signal: AbortSignal.timeout(10000) });
      if (mine !== asked) return;
      show(answer);
    } catch (err) {
      if (mine !== asked) return;
      if (job) lost = lost || Date.now();
      else if (visible()) feedback(`Could not ask the hotspot: ${err.message}`, "err");
      render();
    }
    schedule();
  }

  // Sends what a button asks for. Polls under way are out of date then.
  async function send(path, opts) {
    sending = true;
    asked++;
    try {
      return await app.api(path, opts);
    } finally {
      sending = false;
    }
  }

  // Called when the hotspot tells that something changed.
  function onUpdate(answer) {
    if (sending) return;
    asked++;
    show(answer);
    schedule();
  }

  function show(answer) {
    if (!up || lost) feedback("");
    up = answer;
    lost = 0;
    available = (up.available || {}).version || "";
    checkVersion(up.version);
    if (working()) {
      const sys = up.what === "system" ? up.system || {} : null;
      const to = job && !job.back && Boolean(job.system) === Boolean(sys) ? job.to
        : sys ? (sys.trial ? sys.version : (sys.available || {}).version || sys.version) : available || up.version;
      if (!job || job.back || job.to !== to) follow({ to, system: Boolean(sys), last: job ? job.last : results(), back: 0 });
    } else if (job) {
      finish();
    }
    render();
  }

  // The hotspot is not updating any more. Its result can take a moment.
  function finish() {
    const last = system() ? (up.system || {}).last : up.last;
    if (last && results() !== job.last) {
      if (last.ok) app.toast(`The update from ${last.from} to ${last.to} was successful.`, "ok");
      else app.toast(`The update from ${last.from} to ${last.to} failed.`, "err");
      return follow(null);
    }
    if (up.error) {
      app.toast(`The update to ${job.to} failed.`, "err");
      return follow(null);
    }
    if (!job.back) follow({ ...job, back: Date.now() });
    else if (Date.now() - job.back > 60000) {
      feedback(`The hotspot is back with version ${up.version}, but did not say how the update went.`, "err");
      follow(null);
    }
  }

  function feedback(text, kind = "") {
    $("upd-feedback").textContent = text;
    $("upd-feedback").className = `save-feedback ${kind}`;
  }

  function banner(id, text, kind) {
    $(id).textContent = text;
    $(id).className = `alert-banner alert-${kind}`;
    $(id).hidden = !text;
  }

  function render() {
    renderPill();
    if (!up) return;
    const busy = Boolean(job);
    $("upd-version").textContent = up.version;
    $("upd-checked").textContent = up.checked_at ? `Last check: ${when(up.checked_at)}` : "Not checked for a newer version yet";
    $("upd-how").hidden = !up.supported || up.notices === false;
    $("upd-deaf").hidden = !up.supported || up.notices !== false;
    $("upd-check").hidden = !up.supported;
    $("upd-check").disabled = busy || checking;
    $("upd-check").textContent = checking || up.state === "checking" ? "Checking…" : "Check now";

    const a = up.available;
    $("upd-available").hidden = !a;
    $("upd-none").hidden = Boolean(a) || busy || !up.supported || !up.checked_at || Boolean(up.error);
    if (a) {
      $("upd-new").textContent = `Update available: ${a.version}`;
      const day = new Date(`${a.date}T12:00:00`);
      const date = Number.isNaN(day.getTime()) ? a.date : day.toLocaleDateString([], { dateStyle: "long" });
      $("upd-about").textContent = [date && `Released ${date}`, a.size > 0 && `${(a.size / 1e6).toFixed(1)} MB`].filter(Boolean).join(" · ");
      $("upd-notes").textContent = a.notes;
      $("upd-notes").hidden = !a.notes;
      $("upd-install").hidden = !up.supported;
      $("upd-install").disabled = busy || checking;
    }

    renderSystem(busy);
    $("upd-progress").hidden = !busy;
    if (busy) {
      const loading = !lost && up.state === "downloading";
      $("upd-bar").hidden = !loading;
      $("upd-bar-fill").style.width = `${up.progress}%`;
      $("upd-step").textContent = stepText();
    }

    const last = up.last;
    if (!up.supported) banner("upd-result", `This hotspot cannot update itself: ${up.error || "no reason given"}`, "warn");
    else if (busy || !last) banner("upd-result", "", "ok");
    else if (last.ok) banner("upd-result", `The update from ${last.from} to ${last.to} was successful. (${when(last.at)})`, "ok");
    else banner("upd-result", `The update from ${last.from} to ${last.to} failed (${when(last.at)}): ${last.error || "no reason given"}. The hotspot runs version ${up.version}.`, "danger");
    // The same reason is not shown twice.
    const told = (last && !last.ok && last.error === up.error) || $("upd-feedback").textContent.includes(up.error);
    const err = up.supported && !busy && !told ? up.error : "";
    banner("upd-error", err && `Last problem: ${err}`, "danger");

    $("upd-form").hidden = !up.supported;
    if (!edited) fillSettings(up.settings);
    renderNext();
  }

  function renderSystem(busy) {
    const s = up.system;
    $("sys-card").hidden = !s;
    const a = s && s.available;
    $("sys-available").hidden = !a;
    if (!s) return;
    $("sys-version").textContent = s.version === "original" ? "as on the SD card image" : s.version;
    $("sys-about").textContent = s.supported ? `Alpine Linux${s.alpine ? ` ${s.alpine}` : ""}, the software below MonsDVM.` : `It cannot be updated here: ${s.error}.`;
    const l = s.last;
    $("sys-last").hidden = !l || busy;
    if (l) $("sys-last").textContent = l.ok ? `Updated to ${l.to} (${when(l.at)})` : `The update to ${l.to} failed (${when(l.at)}): ${l.error}.`;
    if (!a) return;
    $("sys-new").textContent = `${a.security ? "Security update" : "Update"} for the system: ${a.version}`;
    $("sys-new-about").textContent = `Alpine Linux ${a.alpine}, Linux ${a.kernel.replace(/-.*/, "")} · at most ${Math.round(a.size / 1e6)} MB`;
    $("sys-notes").textContent = a.notes;
    $("sys-notes").hidden = !a.notes;
    $("sys-install").disabled = busy || checking;
  }

  function stepText() {
    if (lost && Date.now() - lost > 180000) {
      return "The hotspot has not answered for 3 minutes. Check its power and its network. This page keeps trying.";
    }
    if (system()) {
      if (lost) return `The Pi restarts with system ${job.to}. That takes one to three minutes. This page connects again by itself.`;
      if (trial()) return `System ${job.to} is running. The hotspot tests it for a minute or more. If something does not work, the Pi restarts with the old one.`;
      if (up.state === "installing") return "Checking the SD card, then the Pi restarts.";
    }
    if (lost) return `The hotspot restarts to install ${job.to}. This page connects again by itself.`;
    if (trial()) return `Version ${job.to} is running. The hotspot tests it for a minute or more and goes back to the old version if it does not work.`;
    switch (up.state) {
      case "waiting": return `Update to ${job.to}: waiting for idle channels…`;
      case "downloading": return `Downloading ${job.to}: ${up.progress} %`;
      case "installing": return `Installing ${job.to}. Do not unplug the hotspot.`;
      case "restarting": return `The hotspot restarts with ${job.to}. This page connects again by itself.`;
    }
    return "The hotspot is back. Waiting for the result…";
  }

  // ---------- Settings ----------
  const browserZone = () => Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";

  function fillSettings(s) {
    // UTC is the preset, so suggest the browser's time zone instead.
    const zone = s.time_zone === "UTC" && !s.auto ? browserZone() : s.time_zone;
    const sel = $("upd-zone");
    if (![...sel.options].some((o) => o.value === zone)) {
      const zones = new Set(["UTC", browserZone(), zone]);
      if (Intl.supportedValuesOf) Intl.supportedValuesOf("timeZone").forEach((z) => zones.add(z));
      sel.replaceChildren(...[...zones].sort().map((z) => new Option(z.replaceAll("_", " "), z)));
    }
    sel.value = zone;
    $("upd-auto").checked = s.auto;
    $("upd-day").value = s.day;
    $("upd-time").value = s.time;
    $("upd-idle").checked = s.wait_idle;
    lockTimes();
  }

  function lockTimes() {
    $("upd-times").disabled = !$("upd-auto").checked;
  }

  function renderNext() {
    const s = up.settings;
    const zone = s.time_zone === "UTC" ? "UTC" : `${s.time_zone.split("/").pop().replaceAll("_", " ")} time`;
    let text = "Updates are only installed when you press Update now.";
    if (edited) {
      text = "Save your changes to see when updates will be installed.";
    } else if (s.auto && up.next_install) {
      const at = new Date(up.next_install * 1000);
      const style = { weekday: "long", day: "numeric", month: "long", year: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" };
      let words;
      try { words = `${at.toLocaleString([], { ...style, timeZone: s.time_zone })} (${zone})`; } catch (_) { words = `${at.toLocaleString([], style)} (time of this browser)`; }
      text = `Next installation: version ${(up.available || {}).version || ""}, ${words}.`;
    } else if (s.auto) {
      const day = s.day === "daily" ? "every day" : `on ${dayName(s.day)}`;
      const found = up.notices === false ? "Check now finds a new version" : "a new version is announced";
      text = `When ${found}, it is installed ${day} at ${s.time} (${zone}).`;
    }
    $("upd-next").textContent = text;
  }

  function settingsFeedback(text, kind = "") {
    $("upd-save-feedback").textContent = text;
    $("upd-save-feedback").className = `save-feedback ${kind}`;
  }

  async function save(e) {
    e.preventDefault();
    const btn = $("upd-save");
    const settings = {
      auto: $("upd-auto").checked,
      day: $("upd-day").value,
      time: $("upd-time").value.slice(0, 5),
      time_zone: $("upd-zone").value,
      wait_idle: $("upd-idle").checked,
    };
    if (!/^([01]\d|2[0-3]):[0-5]\d$/.test(settings.time)) {
      settingsFeedback("Enter the time as hours and minutes, for example 04:00", "err");
      return;
    }
    btn.disabled = true;
    settingsFeedback("Saving…");
    try {
      const answer = await send("/api/update/settings", { method: "PUT", body: JSON.stringify(settings) });
      edited = false;
      app.settingsSaved(answer.settings);
      show(answer);
      settingsFeedback("Saved", "ok");
    } catch (err) {
      settingsFeedback(`Not saved: ${err.message}`, "err");
    }
    btn.disabled = false;
    schedule();
  }

  // ---------- Actions ----------
  async function check() {
    checking = true;
    feedback("Asking the update server…");
    render();
    try {
      const answer = await send("/api/update/check", { method: "POST" });
      checking = false;
      show(answer);
      feedback(answer.available || (answer.system || {}).available ? "" : "Checked just now: there is no newer version.", "ok");
    } catch (err) {
      checking = false;
      feedback(`The check failed: ${err.message}`, "err");
      render();
    }
    schedule();
  }

  async function install() {
    const { version } = up.available;
    const wait = up.settings.wait_idle;
    const start = wait
      ? "The hotspot waits until nobody is talking on either timeslot, at most 5 minutes. Then it restarts"
      : "The update starts right away and cuts off running calls. The hotspot restarts";
    const unsaved = edited && $("upd-idle").checked !== wait
      ? ` You changed "Wait for idle channels" but did not save it, so the saved setting (${wait ? "on" : "off"}) is used.` : "";
    const ok = await app.confirm({
      title: `Update to ${version}?`,
      message: `${start} and is off the air for about half a minute. All settings are kept. Do not unplug it during the update.${unsaved}`,
      confirmLabel: "Update now",
      danger: false,
    });
    if (!ok) return;
    feedback("");
    follow({ to: version, last: results(), back: 0 });
    $("upd-install").disabled = true;
    try {
      show(await send("/api/update/install", { method: "POST", body: JSON.stringify({ version }) }));
    } catch (err) {
      follow(null);
      feedback(`The update did not start: ${err.message}`, "err");
      render();
    }
    schedule();
  }

  async function installSystem() {
    const { version } = up.system.available;
    const ok = await app.confirm({
      title: `Update the system to ${version}?`,
      message: "The hotspot keeps working during the download, which can take several minutes. Then the Pi restarts and is off the air for one to three minutes. If the new system does not work, the old one comes back by itself. All settings are kept.",
      confirmLabel: "Update system",
      danger: false,
    });
    if (!ok) return;
    feedback("");
    follow({ to: version, system: true, last: results(), back: 0 });
    $("sys-install").disabled = true;
    try {
      show(await send("/api/update/system", { method: "POST", body: JSON.stringify({ version }) }));
    } catch (err) {
      follow(null);
      feedback(`The update did not start: ${err.message}`, "err");
      render();
    }
    schedule();
  }

  function init(hooks) {
    app = hooks;
    $("upd-reload-btn").addEventListener("click", () => location.reload());
    if (app.isHome) return;
    $("hdr-version").before($("hdr-update")); // the row of the tabs has room for it
    try { job = JSON.parse(sessionStorage.getItem(KEEP)); } catch (_) {}
    $("upd-day").replaceChildren(...DAYS.map((d) => new Option(d === "daily" ? "Every day" : dayName(d), d)));
    $("upd-check").addEventListener("click", check);
    $("upd-install").addEventListener("click", install);
    $("sys-install").addEventListener("click", installSystem);
    $("upd-form").addEventListener("submit", save);
    $("upd-form").addEventListener("input", (e) => {
      edited = true;
      lockTimes();
      settingsFeedback("");
      renderNext();
    });
    document.addEventListener("visibilitychange", () => { if (!document.hidden) load(); });
    load();
  }

  return { init, onStatus, onUpdate, open: load, unsaved: () => edited };
})();
