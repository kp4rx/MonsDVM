"use strict";
// System → Telemetry & remote. The switches work at once, without a Save button.
window.MonsRemote = (() => {
  const $ = (id) => document.getElementById(id);
  let api = null, toast = null, confirmModal = null, saved = null;
  let code = "";       // pairing code
  let shown = false;   // whether it is visible
  let timer = 0;
  const saving = {};   // by part: its switch was moved, the answer is on its way

  const visible = () => $("telemetry-state").getClientRects().length > 0 && !document.hidden;

  // From app.js: api, toast, confirmModal and saved(part, enabled), for the forms
  // with the whole configuration.
  function init(hooks) {
    ({ api, toast, confirmModal, saved } = hooks);
  }

  // Called when the section opens. The state is kept up to date while it is visible.
  function open() {
    refresh();
    clearInterval(timer);
    timer = setInterval(() => {
      if (visible()) refresh();
      else if (!document.hidden) clearInterval(timer);
    }, 5000);
  }

  async function refresh() {
    if (!api || !visible()) return;
    await Promise.all([
      api("/api/telemetry").then(showTelemetry).catch((err) => setState("telemetry", "err", `State unknown: ${err.message}`)),
      api("/api/remote").then(showRemote).catch((err) => setState("remote", "err", `State unknown: ${err.message}`)),
    ]);
  }

  function setState(part, dot, text) {
    $(`${part}-dot`).className = `dot dot-${dot}`;
    $(`${part}-state`).textContent = text;
  }

  const ago = (t) => new Date(t).toLocaleString([], { dateStyle: "short", timeStyle: "short" });

  // Also shows a change made elsewhere, but never moves a switch that is being saved.
  function showSwitch(part, on) {
    if (saving[part]) return;
    $(`cfg-${part}-enable`).checked = on;
    $(`cfg-${part}-enable`).disabled = false;
  }

  const SHOW = {};
  async function change(part, name) {
    const box = $(`cfg-${part}-enable`);
    const on = box.checked;
    saving[part] = true;
    box.disabled = true;
    setState(part, "muted", "Saving…");
    try {
      const answer = await api(`/api/${part}`, { method: "PUT", body: JSON.stringify({ enable: on }) });
      saving[part] = false;
      saved(part, on);
      SHOW[part](answer);
      toast(`${name} turned ${on ? "on" : "off"}`, "ok");
    } catch (err) {
      saving[part] = false;
      box.checked = !on;
      box.disabled = false;
      setState(part, "err", `Not saved: ${err.message}`);
      toast(`Not saved: ${err.message}`, "err");
    }
    box.focus();
  }

  function showTelemetry(t) {
    const last = t.last_sent ? ` Last sent: ${ago(t.last_sent)}.` : "";
    if (saving.telemetry) return;
    showSwitch("telemetry", t.enabled);
    $("telemetry-where").textContent = t.server ? `Every 15 minutes to ${t.server}` : "This version has no server, so nothing is sent.";
    if (!t.enabled) setState("telemetry", "muted", "Off. Nothing is sent.");
    else if (!t.server) setState("telemetry", "muted", "On, but this version has no server, so nothing is sent.");
    else if (t.state === "error") setState("telemetry", "warn", `Not sent: ${t.last_error}. It will be tried again.${last}`);
    else setState("telemetry", "ok", t.state === "sending" ? "Sending…" : last ? `On.${last}` : "On. The first report is sent within a few minutes.");
    $("telemetry-preview").textContent = JSON.stringify(t.preview, null, 2);
  }

  function showRemote(r) {
    if (saving.remote) return;
    showSwitch("remote", r.enabled);
    const last = r.last_request ? ` Last request: ${ago(r.last_request)}.` : "";
    if (!r.enabled) setState("remote", "muted", "Off");
    else if (!r.server) setState("remote", "warn", "This version has no server, so consoles cannot connect.");
    else if (r.state === "connected") setState("remote", "ok", `Connected.${last}`);
    else if (r.state === "error") setState("remote", "warn", `Not connected: ${r.error}. It will be tried again.`);
    else setState("remote", "warn", "Connecting…");
    if (code !== r.pairing_code) shown = false;
    code = r.pairing_code;
    showCode();
  }

  Object.assign(SHOW, { telemetry: showTelemetry, remote: showRemote });

  function showCode() {
    $("remote-code-box").hidden = !code;
    $("remote-code-none").hidden = Boolean(code);
    $("remote-code").textContent = shown ? code : code.replace(/[^-]/g, "•");
    $("remote-code-show").textContent = shown ? "Hide" : "Show";
  }

  // navigator.clipboard only exists on HTTPS pages, which a hotspot does not have.
  async function copyText(text) {
    if (navigator.clipboard && window.isSecureContext) {
      try { await navigator.clipboard.writeText(text); return true; } catch (_) {}
    }
    const area = document.createElement("textarea");
    area.value = text;
    area.readOnly = true;
    area.style.cssText = "position:fixed;top:0;opacity:0";
    document.body.append(area);
    area.select();
    let ok = false;
    try { ok = document.execCommand("copy"); } catch (_) {}
    area.remove();
    return ok;
  }

  document.addEventListener("DOMContentLoaded", () => {
    $("cfg-telemetry-enable").addEventListener("change", () => change("telemetry", "Telemetry"));
    $("cfg-remote-enable").addEventListener("change", () => change("remote", "Remote management"));
    $("remote-code-show").addEventListener("click", () => { shown = !shown; showCode(); });
    $("remote-code-copy").addEventListener("click", async () => {
      if (await copyText(code)) toast("Pairing code copied", "ok");
      else {
        shown = true;
        showCode();
        toast("Could not copy. Select the code and copy it.", "err");
      }
    });
    $("remote-code-new").addEventListener("click", async (e) => {
      const btn = e.currentTarget;
      const ok = await confirmModal({
        title: "Make a new pairing code?",
        message: "All consoles with the current code are locked out at once. They need the new code to connect again.",
        confirmLabel: "Make a new code",
      });
      if (!ok) return;
      btn.disabled = true;
      try {
        showRemote(await api("/api/remote/new-code", { method: "POST" }));
        toast("New pairing code made", "ok");
      } catch (err) {
        toast(`No new code: ${err.message}`, "err");
      }
      btn.disabled = false;
    });
  });

  return { init, open };
})();
