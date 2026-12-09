// iPhone Controller tab (Apple MDM via NanoMDM). Presentation only: every MDM operation is a Go
// binding (window.go.main.App.IPhone*), updates arrive as events (iphone.command, iphone.device,
// iphone.events, iphone.discovered). Uses el(), api(), $() from app.js, confirmDialog() from lab.js, fx.
"use strict";

const ip = {
  loaded: false,
  status: null,
  devices: [],          // DeviceStatus[]
  commands: new Map(),  // id -> latest command snapshot (from events)
  discovered: [],
  editing: null,        // device id being edited, "new" for registration
  timer: null,
};

const IP_STEPS = [
  ["SUBMITTING", "Submitted"],
  ["QUEUED", "Queued on MDM"],
  ["PUSH_REQUESTED", "APNs push"],
  ["DEVICE_CONTACTED", "iPhone contacted MDM"],
  ["RESULT", "Device result"],
];
const IP_STATE_LABEL = {
  CREATED: "Created", SUBMITTING: "Submitting", QUEUED: "Queued", PUSH_REQUESTED: "Push requested",
  WAITING_FOR_DEVICE: "Waiting for device", DEVICE_CONTACTED: "Device contacted", NOT_NOW: "Device busy (NotNow)",
  ACKNOWLEDGED: "Acknowledged", FAILED: "Failed", TIMED_OUT: "Timed out",
};
const ipTerminal = (s) => s === "ACKNOWLEDGED" || s === "FAILED" || s === "TIMED_OUT";
const ipMask = (id) => (id && id.length > 12 ? id.slice(0, 8) + "…" + id.slice(-4) : id || "");
const ipTime = (t) => (t ? new Date(t).toLocaleString([], { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit" }) : "—");
const ipClock = (t) => (t ? new Date(t).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false }) : "");
const ipAgo = (t) => {
  if (!t) return "never";
  const s = Math.round((Date.now() - new Date(t)) / 1000);
  return s < 60 ? `${s}s ago` : s < 3600 ? `${Math.round(s / 60)} min ago` : s < 86400 ? `${Math.round(s / 3600)} h ago` : ipTime(t);
};
const ipOp = (c) => (c.kind === "bluetooth.set" ? `Bluetooth ${c.bluetooth ? "ON" : "OFF"}` : c.kind === "device.info" ? "Device info" : c.kind);
const ipErr = (e) => String(e && e.message ? e.message : e);

// ---------------- loading ----------------
async function ipLoadAll() {
  await Promise.all([ipLoadStatus(), ipLoadDevices(), ipLoadDiscovered(), ipLoadHistory(), ipLoadMetrics()]);
  ip.loaded = true;
}

async function ipLoadStatus() {
  try { ip.status = await api().IPhoneStatus(); } catch (e) { ip.status = { error: ipErr(e) }; }
  ipRenderConnection();
}

async function ipLoadDevices() {
  try { ip.devices = (await api().IPhoneListDevices()) || []; } catch (e) { ip.devices = []; ipFlash("error", ipErr(e)); }
  for (const d of ip.devices) {
    for (const c of [d.in_flight, d.last_command]) if (c) ip.commands.set(c.id, c);
  }
  ipRenderDevices();
}

async function ipLoadDiscovered() {
  try { ip.discovered = (await api().IPhoneDiscovered()) || []; } catch { ip.discovered = []; }
  ipRenderDiscovered();
}

async function ipLoadMetrics() {
  try {
    const m = await api().IPhoneMetrics();
    const pct = (x) => `${Math.round((x || 0) * 100)}%`;
    $("#ip-metrics").replaceChildren(
      ipKV("Commands", m.submitted), ipKV("Acknowledged", m.acknowledged), ipKV("Failed", m.failed), ipKV("Timed out", m.timed_out),
      ipKV("Success rate", m.submitted ? pct(m.success_rate) : "—"),
      ipKV("Avg submit", m.submit_avg_ms ? `${Math.round(m.submit_avg_ms)} ms` : "—"),
      ipKV("Avg completion", m.completion_avg_ms ? `${(m.completion_avg_ms / 1000).toFixed(1)} s` : "—"));
  } catch { /* module unavailable */ }
}

function ipKV(k, v) { return el("div", { class: "ip-kv" }, el("span", {}, k), el("b", {}, String(v))); }
function ipFlash(type, msg) { if (typeof fx !== "undefined") fx.toast(msg, type, type === "error" ? 7000 : 4000); }

// ---------------- connection ----------------
function ipRenderConnection() {
  const st = ip.status || {};
  const box = $("#ip-conn");
  if (st.error) { box.replaceChildren(el("div", { class: "ip-bad" }, "⚠ " + st.error)); return; }
  const h = st.health;
  const ev = st.events || {};
  const chip = (ok, text, title) => el("span", { class: `ip-chip ${ok === true ? "ok" : ok === false ? "bad" : ""}`, title: title || "" }, text);
  const sec = st.secrets || {};
  const days = h && h.apns_not_after ? Math.round((new Date(h.apns_not_after) - Date.now()) / 86400000) : null;
  box.replaceChildren(...[
    el("div", { class: "ip-conn-row" },
      el("b", {}, "MDM"), el("span", { class: "mono" }, st.endpoint || "not configured"),
      !st.enabled ? chip(null, "disabled") : null,
      st.enabled ? chip(h ? h.reachable : null, h ? (h.reachable ? `reachable · ${h.latency_ms} ms` : "unreachable") : "not tested") : null,
      h ? chip(h.auth_ok, h.auth_ok ? "API auth OK" : "API auth failed") : null,
      h && h.version ? chip(null, "NanoMDM " + h.version) : null,
      days !== null ? chip(days > 30, `APNs cert ${days} d`, "Push certificate expiry: " + ipTime(h.apns_not_after)) : null),
    st.health_error ? el("div", { class: "ip-bad" }, st.health_error) : null,
    h && h.message ? el("div", { class: "muted" }, h.message) : null,
    el("div", { class: "ip-conn-row" },
      el("b", {}, "Events"), chip(ev.connected ? true : st.enabled ? false : null, `${ev.mode || "—"} · ${ev.connected ? "connected" : "not connected"}`),
      el("span", { class: "muted" }, ev.detail || ""),
      ev.last_event_at ? el("span", { class: "muted" }, "last event " + ipAgo(ev.last_event_at)) : null,
      ev.gaps ? chip(false, `${ev.gaps} gap(s)`) : null),
    el("div", { class: "ip-conn-row muted" },
      el("b", {}, "Secrets"),
      ...Object.entries(sec).map(([k, v]) => chip(v !== "not set" ? true : (k === "nanomdm_api_key" ? false : null), `${k.replace(/_/g, " ")}: ${v}`)))]
    .filter(Boolean)); // replaceChildren() would render null as the text "null"
}

// ---------------- settings ----------------
async function ipOpenSettings() {
  const panel = $("#ip-settings");
  if (!panel.classList.contains("hidden")) { panel.classList.add("hidden"); return; }
  let cfg;
  try { cfg = await api().IPhoneGetConfig(); } catch (e) { ipFlash("error", ipErr(e)); return; }
  const f = (label, input, help) => el("label", { title: help || "" }, label, input, help ? el("small", {}, help) : null);
  const inp = (id, v, ph, type = "text") => el("input", { id, value: v ?? "", placeholder: ph || "", type, spellcheck: "false" });
  const chk = (id, v) => el("input", { id, type: "checkbox", class: "switch", checked: !!v });
  const sel = (id, v, opts) => el("select", { id }, opts.map((o) => el("option", { value: o, selected: o === v }, o)));
  const secret = (name, label, help) => {
    const i = el("input", { type: "password", placeholder: "enter to set · stored in the OS credential store", autocomplete: "off" });
    const b = el("button", { type: "button", onclick: async () => {
      try { await api().IPhoneSetSecret(name, i.value); i.value = ""; ipFlash("ok", `${label} saved`); ipLoadStatus(); }
      catch (e) { ipFlash("error", ipErr(e)); }
    } }, "Save");
    return el("label", { title: help }, label, el("div", { class: "ip-inline" }, i, b), el("small", {}, help));
  };
  panel.replaceChildren(
    el("h3", {}, "MDM connection settings"),
    el("div", { class: "ip-form" },
      el("label", { class: "ip-check" }, chk("ipc-enabled", cfg.enabled), "Enable iPhone controller"),
      f("NanoMDM endpoint", inp("ipc-endpoint", cfg.nanomdm.endpoint, "https://mdm.example.com"), "HTTPS base URL of NanoMDM (the /v1 API must be enabled with -api)"),
      f("API username", inp("ipc-user", cfg.nanomdm.username, "nanomdm")),
      f("APNs topic (optional)", inp("ipc-topic", cfg.nanomdm.apns_topic, "com.apple.mgmt.External.…"), "Enables the push certificate expiry check"),
      f("Extra CA bundle (optional)", inp("ipc-ca", cfg.nanomdm.ca_file, "C:\\certs\\corp-ca.pem"), "PEM file for a private CA; certificates are always verified"),
      el("label", { class: "ip-check" }, chk("ipc-nopush", cfg.nanomdm.no_push), "Do not send APNs push (nopush)"),
      f("Request timeout", inp("ipc-rto", cfg.nanomdm.request_timeout, "15s")),
      f("Event delivery", sel("ipc-mode", cfg.events.mode, ["relay", "webhook", "none"]),
        "relay: PC polls mdm-event-relay over HTTPS (no inbound port). webhook: NanoMDM posts to this PC. none: results cannot be tracked."),
      f("Relay URL", inp("ipc-relay", cfg.events.relay_url, "https://mdm.example.com/relay")),
      f("Webhook listen address", inp("ipc-listen", cfg.events.listen, "0.0.0.0:9443")),
      f("Webhook path", inp("ipc-path", cfg.events.path, "/webhook/nanomdm")),
      f("Webhook TLS cert / key (optional)", el("div", { class: "ip-inline" }, inp("ipc-cert", cfg.events.tls_cert, "cert.pem"), inp("ipc-key", cfg.events.tls_key, "key.pem"))),
      f("Command timeout", inp("ipc-timeout", cfg.command.timeout, "120s"), "How long to wait for the iPhone's result"),
      f("Retry limit", inp("ipc-retry", cfg.command.retry_limit, "2", "number"), "Retries only when the connection failed before reaching NanoMDM"),
      secret("nanomdm_api_key", "NanoMDM API key", "Value of NanoMDM -api. Env NANOMDM_API_KEY overrides."),
      secret("relay_token", "Relay token", "Bearer token of mdm-event-relay. Env MDM_RELAY_TOKEN overrides."),
      secret("webhook_hmac_key", "Webhook HMAC key", "Same as NanoMDM -webhook-hmac-key (webhook mode). Env NANOMDM_WEBHOOK_HMAC_KEY overrides.")),
    el("div", { class: "actions" },
      el("button", { class: "primary", onclick: ipSaveSettings }, "Save settings"),
      el("button", { class: "ghost", onclick: () => panel.classList.add("hidden") }, "Close")));
  panel.classList.remove("hidden");
}

async function ipSaveSettings() {
  const v = (id) => document.getElementById(id).value.trim();
  const c = (id) => document.getElementById(id).checked;
  const cfg = await api().IPhoneGetConfig();
  cfg.enabled = c("ipc-enabled");
  Object.assign(cfg.nanomdm, { endpoint: v("ipc-endpoint"), username: v("ipc-user") || "nanomdm", apns_topic: v("ipc-topic"),
    ca_file: v("ipc-ca"), no_push: c("ipc-nopush"), request_timeout: v("ipc-rto") || "15s" });
  Object.assign(cfg.events, { mode: v("ipc-mode"), relay_url: v("ipc-relay"), listen: v("ipc-listen"), path: v("ipc-path"),
    tls_cert: v("ipc-cert"), tls_key: v("ipc-key") });
  Object.assign(cfg.command, { timeout: v("ipc-timeout") || "120s", retry_limit: Number(v("ipc-retry") || 0) });
  try {
    await api().IPhoneSaveConfig(cfg);
    ipFlash("ok", "iPhone controller settings saved");
    $("#ip-settings").classList.add("hidden");
    ipLoadStatus();
  } catch (e) { ipFlash("error", ipErr(e)); }
}

async function ipTestConnection(btn) {
  btn.disabled = true; btn.textContent = "… Testing";
  try { await api().IPhoneTestConnection(); ipFlash("ok", "MDM connection OK"); }
  catch (e) { ipFlash("error", "MDM connection: " + ipErr(e)); }
  finally { btn.disabled = false; btn.textContent = "🔌 Test connection"; ipLoadStatus(); }
}

// ---------------- devices ----------------
function ipRenderDiscovered() {
  const box = $("#ip-discovered");
  box.replaceChildren(...ip.discovered.map((d) => el("div", { class: "ip-disc" },
    el("span", {}, "📲 New enrollment seen: ", el("b", { class: "mono", title: d.enrollment_id }, ipMask(d.enrollment_id)),
      ` ${d.device_name || ""} ${d.model || ""} ${d.os_version ? "iOS " + d.os_version : ""} · ${d.enroll_type || ""} · ${d.last_message} · ${ipAgo(d.last_seen_at)}`),
    el("button", { onclick: () => ipEditDevice("new", { name: d.device_name || "", enrollment_id: d.enrollment_id }) }, "Register"))));
}

function ipRenderDevices() {
  const grid = $("#ip-devices");
  if (!ip.devices.length && ip.editing !== "new") {
    grid.replaceChildren(el("div", { class: "empty" }, "No iPhone registered. Click “Register iPhone” and enter its MDM enrollment ID (the UDID for device enrollments)."));
  } else {
    grid.replaceChildren(...ip.devices.map(ipDeviceCard));
  }
  const sel = $("#ip-f-device");
  const cur = sel.value;
  sel.replaceChildren(el("option", { value: "" }, "All devices"), ...ip.devices.map((d) => el("option", { value: d.device.id, selected: d.device.id === cur }, d.device.name)));
}

function ipBluetoothCommand(ds) {
  // newest bluetooth command we know for this device
  let best = null;
  for (const c of ip.commands.values()) {
    if (c.device_id === ds.device.id && c.kind === "bluetooth.set" && (!best || new Date(c.created_at) > new Date(best.created_at))) best = c;
  }
  return best;
}

function ipDeviceCard(ds) {
  const d = ds.device;
  const cmd = ipBluetoothCommand(ds);
  const inflight = cmd && !ipTerminal(cmd.state) ? cmd : null;
  const last = (d.last_command_id && ip.commands.get(d.last_command_id)) || ds.last_command;
  const sup = d.supervised === true ? ["ok", "✓ Supervised"] : d.supervised === false ? ["bad", "✗ Not supervised"] : ["", "? Supervision unknown"];
  const enrolled = d.enrolled === false ? el("span", { class: "ip-chip bad" }, "Checked out") : null;
  const ack = d.last_acked_bluetooth;
  const req = d.last_requested_bluetooth;
  const onOff = (v) => (v === true ? "ON" : v === false ? "OFF" : "—");

  const btn = (on) => el("button", {
    class: `ip-bt ${on ? "on" : "off"}`, disabled: !!inflight || d.enrolled === false || d.supervised === false,
    title: d.supervised === false ? "Bluetooth Settings require a supervised iPhone" : "",
    onclick: () => ipSetBluetooth(d, on),
  }, on ? "Bluetooth ON" : "Bluetooth OFF");

  return el("div", { class: "card ip-card", id: `ip-dev-${d.id}` },
    el("div", { class: "card-head" },
      el("h3", {}, "📱 " + d.name, el("span", { class: "sub" }, [d.product_name || d.model, d.os_version ? "iOS " + d.os_version : "", d.test_config].filter(Boolean).join(" · ") || "details unknown — use Refresh info")),
      el("span", { class: `ip-chip ${sup[0]}` }, sup[1]), enrolled),
    el("div", { class: "fields" },
      el("span", { class: "k" }, "Enrollment"), el("span", { class: "v", title: d.enrollment_id }, ipMask(d.enrollment_id)),
      el("span", { class: "k" }, "Last communication"), el("span", { class: "v" }, ipAgo(d.last_seen_at)),
      el("span", { class: "k" }, "Last command"), el("span", { class: "v" }, last ? `${ipOp(last)} · ${IP_STATE_LABEL[last.state] || last.state} · ${ipTime(last.created_at)}` : "—"),
      d.serial_number ? el("span", { class: "k" }, "Serial") : null, d.serial_number ? el("span", { class: "v" }, d.serial_number) : null),
    el("div", { class: "ip-bt-state" },
      el("div", {}, el("span", { class: "k" }, "Acknowledged by iPhone"), el("b", { class: `ip-val ${ack === true ? "on" : ack === false ? "off" : ""}` }, onOff(ack)),
        d.last_acked_at ? el("small", {}, ipTime(d.last_acked_at)) : null),
      el("div", {}, el("span", { class: "k" }, "Last requested"), el("b", { class: "ip-val" }, onOff(req)),
        inflight ? el("small", { class: "ip-pending" }, "pending — not confirmed") : null),
      el("small", { class: "muted ip-note" }, "Acknowledgement means the iPhone applied the setting; it does not measure the radio. The user can change it afterwards.")),
    cmd ? ipStepper(cmd) : null,
    el("div", { class: "ip-actions" }, btn(false), btn(true),
      el("span", { class: "spacer" }),
      el("button", { class: "ghost", onclick: () => ipRefreshInfo(d) }, "↻ Refresh info"),
      el("button", { class: "ghost", onclick: () => ipEditDevice(d.id, d) }, "✎ Edit"),
      el("button", { class: "ghost", onclick: () => ipRemove(d) }, "🗑")),
    ip.editing === d.id ? ipDeviceForm(d.id, d) : null);
}

function ipStepper(c) {
  const reached = new Set(c.history.map((h) => h.state));
  const at = (s) => (c.history.find((h) => h.state === s) || {}).at;
  const done = ipTerminal(c.state);
  const steps = IP_STEPS.map(([key, label]) => {
    let cls = "", time = "";
    if (key === "RESULT") {
      cls = c.state === "ACKNOWLEDGED" ? "ok" : c.state === "FAILED" || c.state === "TIMED_OUT" ? "bad" : c.state === "NOT_NOW" ? "warn" : "";
      label = done ? IP_STATE_LABEL[c.state] : c.state === "NOT_NOW" ? "NotNow (device busy)" : label;
      time = done ? ipClock(c.completed_at) : "";
    } else if (key === "PUSH_REQUESTED" && !reached.has(key)) {
      cls = c.push_error ? "bad" : c.no_push ? "skip" : "";
      label = c.push_error ? "APNs push failed" : c.no_push ? "No push" : label;
    } else if (reached.has(key) || (key === "DEVICE_CONTACTED" && (c.state === "NOT_NOW" || c.state === "ACKNOWLEDGED" || c.contacted_at))) {
      cls = "ok"; time = ipClock(at(key) || c.contacted_at);
    }
    return el("li", { class: cls }, el("span", { class: "dot" }), el("span", { class: "lbl" }, label), time ? el("small", {}, time) : null);
  });
  // the first step not yet reached is "active" while in flight
  if (!done) {
    const firstOpen = steps.find((li) => !li.classList.contains("ok") && !li.classList.contains("skip") && !li.classList.contains("bad"));
    if (firstOpen) firstOpen.classList.add("active");
  }
  return el("div", { class: `ip-progress ${done ? "" : "live"}` },
    el("div", { class: "ip-progress-head" },
      el("b", {}, ipOp(c)), el("span", { class: `ip-chip ${c.state === "ACKNOWLEDGED" ? "ok" : done ? "bad" : "run"}` }, IP_STATE_LABEL[c.state] || c.state),
      el("span", { class: "mono muted", title: "CommandUUID" }, c.id),
      !done ? el("span", { class: "ip-countdown", "data-deadline": c.deadline }, "") : null),
    el("ol", { class: "ip-steps" }, steps),
    c.error_message ? el("div", { class: "ip-bad" }, `${c.error_kind ? "[" + c.error_kind + "] " : ""}${c.error_message}`, ipHint(c)) : null,
    c.error_chain && c.error_chain.length ? el("pre", { class: "ip-chain" }, c.error_chain.join("\n")) : null,
    c.late_status ? el("div", { class: "ip-warn" }, `Late result after timeout: ${c.late_status} at ${ipTime(c.late_at)} — the iPhone did execute it.`) : null);
}

function ipHint(c) {
  const hints = {
    offline: " → Check that the iPhone is on, has network and is still enrolled; APNs may be blocked on its network.",
    apns: " → Check the APNs push certificate/topic in NanoMDM and the device's push token (TokenUpdate).",
    auth: " → Check the NanoMDM API key in Settings.",
    unreachable: " → Check the endpoint URL, VPN/proxy and TLS certificate.",
    enrollment: " → The enrollment ID is unknown to NanoMDM or the device checked out. Re-enroll the iPhone.",
    rejected: " → The iPhone refused it. Bluetooth Settings need a supervised device, device-channel enrollment and the Settings + Network Information access rights.",
    timeout: " → The iPhone contacted the server but did not report a result in time.",
    unsupported: " → Supervise the iPhone (Apple Configurator / ADE) and re-enroll.",
  };
  return hints[c.error_kind] ? el("span", { class: "muted" }, hints[c.error_kind]) : null;
}

function ipDeviceForm(id, d = {}) {
  const i = (name, v, ph) => el("input", { "data-f": name, value: v || "", placeholder: ph, spellcheck: "false" });
  const form = el("div", { class: "ip-devform" },
    el("label", {}, "Display name", i("name", d.name, "iPhone 17 Pro (bench 2)")),
    el("label", {}, "MDM enrollment ID", i("enrollment_id", d.enrollment_id, "UDID, e.g. 00008140-000A1B2C3D4E5F60")),
    el("label", {}, "Test configuration", i("test_config", d.test_config, "e.g. BLE regression bench 2")),
    el("label", {}, "Notes", i("notes", d.notes, "")),
    el("div", { class: "actions" },
      el("button", { class: "primary", onclick: () => ipSaveDevice(id, form) }, id === "new" ? "Register" : "Save"),
      el("button", { class: "ghost", onclick: () => { ip.editing = null; ipRenderDevices(); ipRenderNewForm(); } }, "Cancel")));
  return form;
}

function ipEditDevice(id, d) {
  ip.editing = id;
  if (id === "new") ipRenderNewForm(d); else ipRenderDevices();
}

function ipRenderNewForm(d) {
  const box = $("#ip-newform");
  box.replaceChildren(...(ip.editing === "new" ? [el("div", { class: "card ip-card" }, el("div", { class: "card-head" }, el("h3", {}, "Register an enrolled iPhone")), ipDeviceForm("new", d))] : []));
}

async function ipSaveDevice(id, form) {
  const input = {};
  form.querySelectorAll("[data-f]").forEach((x) => (input[x.dataset.f] = x.value.trim()));
  try {
    if (id === "new") await api().IPhoneRegisterDevice(input); else await api().IPhoneUpdateDevice(id, input);
    ip.editing = null;
    ipRenderNewForm();
    ipFlash("ok", `iPhone “${input.name}” saved`);
    await Promise.all([ipLoadDevices(), ipLoadDiscovered()]);
  } catch (e) { ipFlash("error", ipErr(e)); }
}

async function ipRemove(d) {
  if (!(await confirmDialog(`Remove “${d.name}” from the toolbox?\n\nThe iPhone stays enrolled in MDM; its command history is kept.`))) return;
  try { await api().IPhoneRemoveDevice(d.id); ipLoadDevices(); } catch (e) { ipFlash("error", ipErr(e)); }
}

async function ipSetBluetooth(d, on) {
  const msg = `Turn Bluetooth ${on ? "ON" : "OFF"} on “${d.name}”?\n\n` +
    "The command is queued on the MDM server and applied when the iPhone checks in (normally seconds after the APNs push). " +
    "It is a one-time setting change; the user can change it afterwards." +
    (d.supervised == null ? "\n\nSupervision is unknown: the iPhone will reject the command if it is not supervised." : "");
  if (!(await confirmDialog(msg))) return;
  try {
    const c = await (on ? api().IPhoneEnableBluetooth(d.id) : api().IPhoneDisableBluetooth(d.id));
    ip.commands.set(c.id, c);
    ipFlash("info", `Bluetooth ${on ? "ON" : "OFF"} queued for ${d.name}`);
    ipLoadDevices();
  } catch (e) { ipFlash("error", ipErr(e)); }
}

async function ipRefreshInfo(d) {
  try { const c = await api().IPhoneRefreshInfo(d.id); ip.commands.set(c.id, c); ipFlash("info", `Device information requested from ${d.name}`); }
  catch (e) { ipFlash("error", ipErr(e)); }
}

// ---------------- history ----------------
async function ipLoadHistory() {
  const toISO = (v) => (v ? new Date(v).toISOString().replace(/\.\d{3}Z$/, "Z") : "");
  const q = { device_id: $("#ip-f-device").value, kind: $("#ip-f-op").value, state: $("#ip-f-state").value,
    from: toISO($("#ip-f-from").value), to: toISO($("#ip-f-to").value), limit: 500 };
  let rows = [];
  try { rows = (await api().IPhoneHistory(q)) || []; } catch (e) { ipFlash("error", ipErr(e)); }
  const tbody = $("#ip-history tbody");
  tbody.replaceChildren(...rows.map((c) => el("tr", { class: `st-${c.state}` },
    el("td", { class: "mono" }, ipTime(c.created_at)),
    el("td", {}, c.device_name),
    el("td", {}, ipOp(c)),
    el("td", {}, el("span", { class: `ip-chip ${c.state === "ACKNOWLEDGED" ? "ok" : ipTerminal(c.state) ? "bad" : "run"}` }, IP_STATE_LABEL[c.state] || c.state),
      c.late_status ? el("span", { class: "ip-chip warn", title: "result after timeout" }, "late: " + c.late_status) : null),
    el("td", { class: "mono" }, c.completed_at ? `${((new Date(c.completed_at) - new Date(c.created_at)) / 1000).toFixed(1)} s` : "—"),
    el("td", { class: "muted", title: c.error_message || "" }, c.error_message ? `[${c.error_kind}] ${c.error_message}` : c.trace_id ? `by ${c.trace_id}` : ""))));
  if (!rows.length) tbody.append(el("tr", {}, el("td", { colspan: 6, class: "muted" }, "No commands match.")));
}

// ---------------- live updates ----------------
function ipOnCommand(c) {
  const prev = ip.commands.get(c.id);
  ip.commands.set(c.id, c);
  const card = document.getElementById(`ip-dev-${c.device_id}`);
  if (card) {
    const ds = ip.devices.find((x) => x.device.id === c.device_id);
    if (ds) card.replaceWith(ipDeviceCard(ds));
  }
  if (ipTerminal(c.state) && (!prev || !ipTerminal(prev.state))) {
    if (c.state === "ACKNOWLEDGED") ipFlash("ok", `${c.device_name}: ${ipOp(c)} acknowledged`);
    else ipFlash("error", `${c.device_name}: ${ipOp(c)} ${IP_STATE_LABEL[c.state].toLowerCase()}`);
    ipLoadHistory(); ipLoadMetrics();
  }
}

function ipOnDevice(d) {
  if (d.removed) { ip.devices = ip.devices.filter((x) => x.device.id !== d.id); ipRenderDevices(); return; }
  const ds = ip.devices.find((x) => x.device.id === d.id);
  if (!ds) { ipLoadDevices(); return; }
  ds.device = d;
  const card = document.getElementById(`ip-dev-${d.id}`);
  if (card) card.replaceWith(ipDeviceCard(ds));
}

function ipTick() { // countdowns only; no polling of the backend
  document.querySelectorAll(".ip-countdown").forEach((x) => {
    const left = Math.round((new Date(x.dataset.deadline) - Date.now()) / 1000);
    x.textContent = left > 0 ? `times out in ${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")}` : "timing out…";
  });
}

// ---------------- init ----------------
window.iphoneShow = () => {
  if (!ip.loaded) ipLoadAll(); else ipLoadStatus();
  clearInterval(ip.timer);
  ip.timer = setInterval(ipTick, 1000);
};

window.addEventListener("load", () => {
  $("#ip-test").addEventListener("click", (e) => ipTestConnection(e.currentTarget));
  $("#ip-settings-btn").addEventListener("click", ipOpenSettings);
  $("#ip-add").addEventListener("click", () => ipEditDevice("new", {}));
  ["#ip-f-device", "#ip-f-op", "#ip-f-state", "#ip-f-from", "#ip-f-to"].forEach((s) => $(s).addEventListener("change", ipLoadHistory));
  const rt = window.runtime;
  rt.EventsOn("iphone.command", ipOnCommand);
  rt.EventsOn("iphone.device", ipOnDevice);
  rt.EventsOn("iphone.events", (st) => { if (ip.status) { ip.status.events = st; ipRenderConnection(); } });
  rt.EventsOn("iphone.discovered", (list) => { ip.discovered = list || []; ipRenderDiscovered(); });
  rt.EventsOn("iphone.command.late", (c) => ipFlash("warn", `${c.device_name}: ${ipOp(c)} executed after its timeout (${c.late_status})`));
  if (!$("#view-iphone").classList.contains("hidden")) window.iphoneShow();
});
