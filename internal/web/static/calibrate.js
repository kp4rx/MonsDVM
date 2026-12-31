"use strict";
// Settings → Radio → Calibration: guides through finding the offsets.
window.MonsCalibrate = (() => {
  const $ = (id) => document.getElementById(id);
  const hz = (n) => `${n > 0 ? "+" : n < 0 ? "−" : ""}${Math.abs(n)} Hz`;

  let app = null;     // from app.js: api, toast, unsaved(), saved()
  let timer = 0;
  let open = false;
  let shown = "";     // what the dialog shows, to leave buttons alone between polls
  let busy = false;   // a button was pressed and is not answered yet
  let failures = 0;
  let last = null;

  const intro = {
    step: 0, title: "Calibrate with your radio",
    text: () => [
      "This finds the receive and transmit offsets in about two minutes. You need a DMR radio that is set up for this hotspot.",
      ["Go about 2 meters (6 feet) away from the hotspot.", "Set the radio to low power and to a talkgroup channel of this hotspot.", "Turn its volume up."],
      "Meanwhile the hotspot is not connected to the networks. Nothing you say is sent to them.",
    ],
    buttons: [["Close", close], ["Start", start, "primary"]],
  };

  const answer = (action) => () => send("answer", { state: last.state, action });
  const skip = ["Skip transmit", answer("skip")];
  const stop = ["Cancel", close];

  const views = {
    channel: {
      step: 0, title: "Set your radio to simplex",
      text: (s) => ["Your hotspot is a duplex one. While it calibrates, the radio must send and receive on the same frequency, or it stops transmitting after a moment.",
        [`Turn on "Talkaround" (also called "Direct" or "Simplex") on a channel of this hotspot.`,
          `Or choose a digital channel with ${(s.frequency / 1e6).toFixed(4)} MHz for both receive and transmit, color code ${s.color_code}.`],
        "At the end you switch back to your normal channel for a short check."],
      buttons: [stop, ["My radio is on simplex", answer("next"), "primary"]],
    },
    starting: { step: 0, title: "Getting ready…", text: () => ["The hotspot is preparing the modem."], buttons: [stop] },
    key: {
      step: 0, title: (s) => (s.again ? "Press the talk button again" : "Hold the talk button"),
      text: (s) => (s.again
        ? ["The radio stopped transmitting. Let go, then press the talk button again and hold it. The hotspot continues where it was."]
        : ["Press the talk button of your radio and keep holding it for about 30 seconds. You do not need to speak.",
          s.duplex ? `If the radio refuses to transmit, it is not on simplex. It must send and receive on ${(s.frequency / 1e6).toFixed(4)} MHz.`
            : "If nothing happens, keep holding. The hotspot is looking for your radio."]),
      buttons: [stop],
    },
    rx: { step: 0, title: "Keep holding…", text: (s) => [`Your radio is heard${s.call ? ` (${s.call})` : ""}. The hotspot is measuring the error rate at different offsets.`], buttons: [stop] },
    check: {
      step: 2, title: "Check on your normal channel",
      text: () => ["Turn talkaround off, or go back to your normal channel of this hotspot.",
        "Then hold the talk button until this page says that you can let go. The hotspot listens with the new offsets."],
      buttons: [["Skip the check", answer("skip")], ["The radio does not get through", answer("no")]],
    },
    release: { step: (s) => (s.tx_done || s.check ? 2 : 0), title: "Let go of the talk button", text: () => ["This step is done."], buttons: [stop] },
    tx_ready: {
      step: 1, title: "Now listen",
      text: (s) => [`The receive offset is ${hz(s.new_rx)}. Next, the hotspot plays short tones to your radio.`, "Turn up the volume, and do not press the talk button."],
      buttons: [stop, skip, ["Play the tone", answer("next"), "primary"]],
    },
    tx_find: {
      step: 1, title: "Do you hear the tone?",
      text: () => ["The tone repeats every 2 seconds."],
      buttons: [skip, ["No", answer("no")], ["Yes, I hear it", answer("yes"), "primary"]],
    },
    tx_up: {
      step: 1, title: "Press when the tone disappears",
      text: () => ["The hotspot moves its frequency up a little with each tone. Press the button when your radio stays silent."],
      buttons: [["The tone is gone", answer("gone"), "primary", "cal-big"], stop, skip],
    },
    tx_down: {
      step: 1, title: "Once more, in the other direction",
      text: () => ["The tone is back, and now the frequency goes down. Press the button again when your radio stays silent."],
      buttons: [["The tone is gone", answer("gone"), "primary", "cal-big"], stop, skip],
    },
    result: {
      step: 2, title: "Calibration finished",
      text: (s) => [result(s), s.tx_done ? "" : "The transmit offset was skipped and stays as it was.", checked(s)],
      buttons: (s) => (s.check === "failed" || s.check === "poor"
        ? [["Discard", close], ["Save anyway", save], ["Again", start, "primary"]]
        : [["Discard", close], ["Again", start], ["Save", save, "primary"]]),
    },
    failed: {
      step: -1, title: "Calibration stopped",
      text: (s) => [s.error, "Nothing was changed."],
      buttons: [["Close", close], ["Try again", start, "primary"]],
    },
    none: {
      step: -1, title: "Calibration stopped", text: () => ["The hotspot is no longer calibrating. Nothing was changed."],
      buttons: [["Close", close], ["Try again", start, "primary"]],
    },
  };

  function checked(s) {
    switch (s.check) {
      case "ok": return "The hotspot hears your radio well on its normal channel.";
      case "poor": return "On the normal channel the error rate is high. Calibrate again before you save.";
      case "failed": return "The hotspot did not hear your radio on the normal channel. If the radio was back on that channel, do not save these offsets.";
      default: return s.duplex ? "The normal channel was not checked." : "";
    }
  }

  function result(s) {
    const t = document.createElement("table");
    t.className = "cal-result";
    const row = (tag, cells) => {
      const tr = t.insertRow();
      cells.forEach((c, i) => {
        const el = document.createElement(tag === "th" || i === 0 ? "th" : "td");
        el.textContent = c;
        if (i) el.classList.add("mono");
        tr.append(el);
      });
    };
    row("th", ["", "Before", "New"]);
    row("td", ["Receive offset", hz(s.rx_offset), hz(s.new_rx)]);
    row("td", ["Transmit offset", hz(s.tx_offset), hz(s.new_tx)]);
    row("td", ["Error rate (BER)", "", `${s.ber.toFixed(1)} %`]);
    if (s.check === "ok" || s.check === "poor") row("td", ["BER on the normal channel", "", `${s.check_ber.toFixed(1)} %`]);
    return t;
  }

  function block(item) {
    if (item instanceof Node) return item;
    if (Array.isArray(item)) {
      const ul = document.createElement("ul");
      for (const line of item) ul.append(Object.assign(document.createElement("li"), { textContent: line }));
      return ul;
    }
    return Object.assign(document.createElement("p"), { textContent: item });
  }

  function show(name, view, s) {
    const key = `${name}|${s?.again || ""}|${s?.call || ""}`;
    if (key !== shown) {
      shown = key;
      $("cal-title").textContent = typeof view.title === "function" ? view.title(s) : view.title;
      $("cal-text").replaceChildren(...view.text(s).filter(Boolean).map(block));
      $("cal-actions").replaceChildren(...(typeof view.buttons === "function" ? view.buttons(s) : view.buttons).map(([label, fn, kind, cls]) => {
        const b = document.createElement("button");
        b.type = "button";
        b.className = `btn ${kind === "primary" ? "btn-primary" : "btn-secondary"} ${cls || ""}`;
        b.textContent = label;
        b.addEventListener("click", () => press(fn));
        return b;
      }));
      $("cal-actions").querySelector(".btn-primary")?.focus();
      const step = typeof view.step === "function" ? view.step(s) : view.step;
      [...$("cal-steps").children].forEach((li, i) => {
        li.className = i === step ? "on" : i < step ? "done" : "";
      });
    }
    const rx = name === "rx" || (name === "release" && !s.check) || (name === "key" && s.again);
    $("cal-chart").hidden = !(rx && s.points?.length > 1);
    if (!$("cal-chart").hidden) chart(s.points);
    const testing = rx || ["tx_find", "tx_up", "tx_down"].includes(name);
    $("cal-now").hidden = !testing;
    if (testing) $("cal-now").textContent = `Offset now: ${hz(s.testing)}`;
  }

  // Error rate over offset. The numbers come from our own hotspot.
  function chart(points) {
    const W = 460, H = 130, L = 34, B = 20, T = 8, MAX = 10;
    const p = [...points].sort((a, b) => a.offset - b.offset);
    const lo = Math.min(p[0].offset, -500), hi = Math.max(p[p.length - 1].offset, 500);
    const x = (o) => L + ((o - lo) / (hi - lo)) * (W - L - 12);
    const y = (b) => T + (1 - Math.min(b, MAX) / MAX) * (H - T - B);
    const xy = p.map((q) => [x(q.offset).toFixed(1), y(q.lost ? MAX : q.ber).toFixed(1)]);
    $("cal-chart").innerHTML = `<svg viewBox="0 0 ${W} ${H}" role="img" aria-label="Error rate at each offset">
      <line class="axis" x1="${L}" y1="${H - B}" x2="${W}" y2="${H - B}"/>
      <line class="limit" x1="${L}" y1="${y(3)}" x2="${W}" y2="${y(3)}"/>
      <text x="${L - 6}" y="${y(10) + 8}" text-anchor="end">10%</text><text x="${L - 6}" y="${y(3) + 4}" text-anchor="end">3%</text><text x="${L - 6}" y="${y(0)}" text-anchor="end">0%</text>
      <text x="${L}" y="${H - 4}">${hz(lo)}</text><text x="${x(0)}" y="${H - 4}" text-anchor="middle">0</text><text x="${W}" y="${H - 4}" text-anchor="end">${hz(hi)}</text>
      <polyline class="line" points="${xy.map((q) => q.join(",")).join(" ")}"/>
      ${xy.map(([a, b]) => `<circle cx="${a}" cy="${b}" r="3"/>`).join("")}</svg>`;
  }

  async function press(fn) {
    if (busy) return;
    busy = true;
    $("cal-actions").querySelectorAll("button").forEach((b) => { b.disabled = true; });
    try {
      await fn();
    } finally {
      busy = false;
      $("cal-actions").querySelectorAll("button").forEach((b) => { b.disabled = false; });
    }
  }

  function receive(s) {
    last = s;
    show(s.state, views[s.state] || views.none, s);
    clearTimeout(timer);
    if (open && s.running) timer = setTimeout(poll, 400);
  }

  async function poll() {
    if (busy) {
      timer = setTimeout(poll, 400);
      return;
    }
    try {
      const s = await app.api("/api/calibration");
      failures = 0;
      if (open && !busy) receive(s);
      else if (open) timer = setTimeout(poll, 400);
    } catch (_) {
      if (++failures > 20) {
        receive({ state: "none", running: false });
        return;
      }
      if (open) timer = setTimeout(poll, 1000);
    }
  }

  async function send(what, body) {
    try {
      receive(await app.api(`/api/calibration/${what}`, { method: "POST", body: JSON.stringify(body || {}) }));
      return true;
    } catch (err) {
      app.toast(err.message, "err");
      return false;
    }
  }

  function start() {
    return send("start");
  }

  async function save() {
    $("cal-title").textContent = "Saving…";
    if (await send("save")) {
      hide();
      app.toast("Offsets saved", "ok");
      app.saved();
    } else {
      $("cal-title").textContent = views.result.title;
    }
  }

  function hide() {
    open = false;
    clearTimeout(timer);
    if ($("cal-dialog").open) $("cal-dialog").close();
  }

  function close() {
    const running = last;
    hide();
    last = null;
    // Not waited for: the hotspot takes a few seconds to start again.
    if (running) app.api("/api/calibration/cancel", { method: "POST" }).catch(() => {});
  }

  function begin() {
    if (app.unsaved()) {
      app.toast("Save or discard your changes first.", "err");
      return;
    }
    open = true;
    last = null;
    shown = "";
    failures = 0;
    show("intro", intro, null);
    $("cal-dialog").showModal();
  }

  function init(helpers) {
    app = helpers;
    $("btn-calibrate").addEventListener("click", begin);
    // Escape stops the calibration, not only the dialog.
    $("cal-dialog").addEventListener("cancel", (e) => {
      e.preventDefault();
      press(close);
    });
  }

  return { init };
})();
