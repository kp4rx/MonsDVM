"use strict";
// Profiles: the list in the settings, and the quick switch in the header.
window.MonsProfiles = (() => {
  const $ = (id) => document.getElementById(id);
  const el = (tag, cls, text) => {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined) n.textContent = text;
    return n;
  };
  const button = (text, cls, fn) => {
    const b = el("button", `btn btn-sm ${cls}`, text);
    b.type = "button";
    b.addEventListener("click", fn);
    return b;
  };

  // From app.js: api, toast, confirm, isHome, unsaved(), inCall(), busy(on),
  // reload() (all settings forms) and settingsProfile() (whose settings they show).
  let app = null;
  let active = { id: "", name: "" };
  let count = 0; // the name is shown only if there are other profiles
  let list = [];
  let switching = false;
  let warnedFor = "";

  const nameOf = (id) => (list.find((p) => p.id === id) || {}).name || id;

  function renderHeader() {
    if (app.isHome) {
      $("hdr-profile").textContent = `Profile: ${active.name}`;
      $("hdr-profile").hidden = !active.name || count < 2;
      return;
    }
    const sel = $("hdr-profile-select");
    $("hdr-profile-box").hidden = list.length < 2;
    if (!switching) {
      sel.replaceChildren(...list.map((p) => new Option(p.name, p.id)));
      sel.value = active.id;
    }
    renderFormName();
  }

  // Names the profile whose settings the forms show. Usually the active one.
  function renderFormName() {
    const id = app.settingsProfile();
    const name = !id || id === active.id ? active.name : nameOf(id);
    document.querySelectorAll("[data-profile-name]").forEach((n) => {
      n.textContent = name;
      n.parentElement.hidden = list.length < 2;
    });
  }

  // Called with every status. Another browser or the remote console may have
  // switched the profile.
  function onStatus(sys) {
    const next = { id: sys.profile_id || "", name: sys.profile || "" };
    const changed = next.id !== active.id || next.name !== active.name || sys.profiles !== count;
    active = next;
    count = sys.profiles;
    if (changed) {
      renderHeader();
      if (!app.isHome && !switching) load();
    }
    checkForms();
  }

  // Forms must not go on showing the settings of a profile that is not active.
  function checkForms() {
    const shown = app.settingsProfile();
    if (app.isHome || switching || !shown || !active.id || shown === active.id) {
      warnedFor = "";
      return;
    }
    if (!app.unsaved()) {
      app.reload();
    } else if (warnedFor !== active.id) {
      warnedFor = active.id;
      app.toast(`The hotspot now uses the profile ${active.name}. Your unsaved changes belong to ${nameOf(shown)}; press Reload to discard them.`, "err");
    }
  }

  async function load() {
    try {
      const r = await app.api("/api/profiles");
      list = r.profiles;
      const cur = list.find((p) => p.active);
      if (cur) active = { id: cur.id, name: cur.name };
      feedback("");
    } catch (err) {
      feedback(`Could not load the profiles: ${err.message}`, "err");
    }
    renderHeader();
    renderList();
  }

  function feedback(text, kind = "") {
    $("prof-feedback").textContent = text;
    $("prof-feedback").className = `save-feedback ${kind}`;
  }

  function setBusy(on) {
    switching = on;
    app.busy(on);
    $("hdr-profile-select").disabled = on;
    $("panel-profiles").inert = on;
  }

  async function switchTo(id) {
    const name = nameOf(id);
    const warn = [];
    if (app.unsaved()) warn.push("Your unsaved settings will be lost.");
    if (app.inCall()) warn.push("The call in progress will be cut off.");
    if (warn.length && !await app.confirm({ title: `Switch to ${name}?`, message: warn.join(" "), confirmLabel: "Switch" })) {
      renderHeader();
      return;
    }
    const focused = document.activeElement;
    setBusy(true);
    feedback(`Switching to ${name}… This can take half a minute.`);
    app.toast(`Switching to ${name}…`);
    let error = "";
    try {
      await app.api(`/api/profiles/${id}/activate`, { method: "POST" });
      app.toast(`Now using the profile ${name}`, "ok");
    } catch (err) {
      error = err.message;
      app.toast(error, "err");
    }
    setBusy(false);
    await load();
    // Always: even after an error, the forms must show what is active.
    if (!error || app.settingsProfile() !== active.id) app.reload();
    if (error) feedback(error, "err");
    if (focused && document.contains(focused)) focused.focus();
  }

  function renderList() {
    if (document.querySelector("#prof-list .prof-rename")) return; // someone is typing
    $("prof-list").replaceChildren(...list.map(row));
    const from = $("prof-from");
    const keep = from.value;
    from.replaceChildren(
      new Option("Station data of the default profile", ""),
      ...list.map((p) => new Option(`Full copy of ${p.name}`, p.id)),
    );
    from.value = list.some((p) => p.id === keep) ? keep : "";
  }

  function row(p) {
    const r = el("div", "admin-action-item prof-row");
    r.dataset.id = p.id;
    const info = el("div", "prof-info");
    const title = el("div", "prof-title");
    title.append(el("strong", "", p.name));
    if (p.active) title.append(el("span", "pill pill-mode", "Active"));
    const mhz = (hz) => (hz / 1e6).toFixed(4);
    info.append(title,
      el("span", "card-sub mono", `${p.callsign} · ID ${p.dmr_id} · RX ${mhz(p.rx_frequency)} / TX ${mhz(p.tx_frequency)} MHz · ${p.duplex ? "Duplex" : "Simplex"}`),
      el("span", "card-sub", p.networks.length ? `Networks: ${p.networks.join(", ").replaceAll("_", " ")}` : "No networks turned on"));
    const acts = el("div", "prof-actions");
    if (!p.active) acts.append(button("Switch", "btn-primary", () => switchTo(p.id)));
    acts.append(button("Rename", "btn-secondary", () => rename(p, r)));
    if (!p.active && p.id !== "basic") acts.append(button("Delete", "btn-danger", () => remove(p)));
    acts.querySelectorAll("button").forEach((b) => b.setAttribute("aria-label", `${b.textContent} ${p.name}`));
    r.append(info, acts);
    return r;
  }

  function rename(p, r) {
    const form = el("form", "prof-rename");
    const lab = el("label", "field");
    const input = el("input");
    input.maxLength = 24;
    input.required = true;
    input.value = p.name;
    lab.append(el("span", "", "New name"), input);
    const ok = el("button", "btn btn-sm btn-primary", "Save");
    ok.type = "submit";
    const done = () => { form.remove(); renderList(); };
    form.append(lab, ok, button("Cancel", "btn-secondary", done));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      ok.disabled = true;
      feedback("Saving…");
      try {
        await app.api(`/api/profiles/${p.id}/rename`, { method: "POST", body: JSON.stringify({ name: input.value }) });
        form.remove();
        await load();
        app.toast("Profile renamed", "ok");
      } catch (err) {
        feedback(err.message, "err");
        ok.disabled = false;
      }
    });
    r.replaceChildren(form);
    input.select();
  }

  async function remove(p) {
    const ok = await app.confirm({
      title: `Delete ${p.name}?`,
      message: "All settings of this profile are deleted. This cannot be undone.",
      confirmLabel: "Delete",
    });
    if (!ok) return;
    feedback("Deleting…");
    try {
      await app.api(`/api/profiles/${p.id}`, { method: "DELETE" });
      await load();
      app.toast(`Deleted ${p.name}`, "ok");
    } catch (err) {
      feedback(err.message, "err");
    }
  }

  function init(hooks) {
    app = hooks;
    if (app.isHome) return;
    $("hdr-profile-select").addEventListener("change", (e) => switchTo(e.currentTarget.value));
    $("prof-new").addEventListener("submit", async (e) => {
      e.preventDefault();
      const btn = $("prof-create");
      btn.disabled = true;
      feedback("Saving…");
      try {
        const p = await app.api("/api/profiles", {
          method: "POST",
          body: JSON.stringify({ name: $("prof-name").value, copy: $("prof-from").value }),
        });
        $("prof-name").value = "";
        await load();
        feedback(`${p.name} is ready. Switch to it to change its settings.`, "ok");
      } catch (err) {
        feedback(err.message, "err");
      }
      btn.disabled = false;
    });
  }

  return { init, onStatus, load, renderFormName };
})();
