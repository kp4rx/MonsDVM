"use strict";
// Settings for telemetry and remote management.
window.MonsRemote = (() => {
  const $ = (id) => document.getElementById(id);
  let api = null, toast = null, confirmModal = null;
  let saved = {};      // the settings in use
  let code = "";       // pairing code
  let shown = false;   // whether it is visible
  let timer = 0;

  const PARTS = ["telemetry", "remote"];

  function render(cfg, helpers) {
    ({ api, toast, confirmModal } = helpers);
    saved = cfg;
    for (const p of PARTS) {
      const c = cfg[p] || {};
      $(`cfg-${p}-enable`).checked = Boolean(c.enable);
      $(`cfg-${p}-server`).value = c.server || "";
      $(`cfg-${p}-user`).value = c.username || "";
      $(`cfg-${p}-pass`).value = c.password || "";
      showPlainNote(p);
    }
    $("cfg-telemetry-callsign").checked = Boolean(cfg.telemetry?.share_callsign);
    showCallsignBox();
    refresh();
  }

  function collect(base) {
    const out = {};
    for (const p of PARTS) {
      const username = $(`cfg-${p}-user`).value.trim();
      out[p] = {
        ...((base || {})[p] || {}),
        enable: $(`cfg-${p}-enable`).checked,
        server: $(`cfg-${p}-server`).value.trim(),
        username,
        password: username ? $(`cfg-${p}-pass`).value : "",
      };
    }
    out.telemetry.share_callsign = $("cfg-telemetry-callsign").checked;
    return out;
  }

  function showCallsignBox() {
    $("cfg-telemetry-callsign").disabled = !$("cfg-telemetry-enable").checked;
  }

  function showPlainNote(p) {
    $(`${p}-plain`).hidden = !/^\s*mqtt:\/\//i.test($(`cfg-${p}-server`).value);
  }

  const visible = () => $("telemetry-state").getClientRects().length > 0 && !document.hidden;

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
  const usual = (part, server) => (server && !(saved[part] || {}).server ? `Leave blank to use ${server}` : "Looks like mqtts://example.org:8883");

  function showTelemetry(t) {
    const last = t.last_sent ? ` Last sent: ${ago(t.last_sent)}.` : "";
    $("telemetry-server-hint").textContent = usual("telemetry", t.server);
    if (!t.enabled) setState("telemetry", "muted", "Off. Nothing is sent.");
    else if (!t.server) setState("telemetry", "muted", "No server is set up, so nothing is sent.");
    else if (t.state === "error") setState("telemetry", "warn", `Not sent: ${t.last_error}. It will be tried again.${last}`);
    else setState("telemetry", "ok", t.state === "sending" ? "Sending…" : last ? `On.${last}` : "On. The first report is sent within a few minutes.");
    $("telemetry-preview").textContent = JSON.stringify(t.preview, null, 2);
  }

  function showRemote(r) {
    $("remote-server-hint").textContent = usual("remote", r.server);
    const last = r.last_request ? ` Last request: ${ago(r.last_request)}.` : "";
    if (!r.enabled) setState("remote", "muted", "Off");
    else if (!r.server) setState("remote", "warn", "No server is set up. Enter its address and save.");
    else if (r.state === "connected") setState("remote", "ok", `Connected.${last}`);
    else if (r.state === "error") setState("remote", "warn", `Not connected: ${r.error}. It will be tried again.`);
    else setState("remote", "warn", "Connecting…");
    if (code !== r.pairing_code) shown = false;
    code = r.pairing_code;
    showCode();
  }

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
    $("cfg-telemetry-enable").addEventListener("change", showCallsignBox);
    for (const p of PARTS) $(`cfg-${p}-server`).addEventListener("input", () => showPlainNote(p));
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

  return { render, open, collect };
})();
