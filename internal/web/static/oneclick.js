"use strict";

// One click (spec 6.2, 6.3): the pure decision the one-click button makes before it spawns anything.
//
// Rule: one click starts a session directly only when the New session dialog would show nothing for that spawn beyond its normal
// preview. Otherwise it opens the dialog prefilled with the profile and the folder, and the user goes through the dialog's own
// confirmations. So no confirmation logic is written here: every test below is one the dialog already makes, asked through the
// same exported functions (bypassWarningShown, spawnBoxGate, wsCheckLine, spawnRuntimeDefault). This file reads no page and no
// network: the caller (app.js) fetches /api/desk, /api/meta and /api/workspace/check and passes the answers in.
//
// Classic script; the names are oc-prefixed. In the browser the functions it reuses are globals; under node they are required.

function ocDep(name, file) {
  return typeof globalThis[name] === "function" ? globalThis[name] : require(file)[name];
}

const OC_STATES = ["absent", "ours", "foreign", "invalid"];
const ocText = (v) => (typeof v === "string" ? v.trim() : "");
const ocGone = (name) => "One-click profile " + (ocText(name) || "(unnamed)") + " no longer exists; choose one in Settings › Profiles";

// oneClickPlan: what the button does now.
//   input.profile      the one-click profile as /api/profiles returns it (ProfileView; `desk` marks the built-in Desk), or missing
//   input.profileName  its name, for the missing-profile sentence (falls back to input.desk.one_click_profile)
//   input.desk         GET /api/desk: {path, state: absent|ours|foreign|invalid, reason, ...}
//   input.meta         GET /api/meta: box_runtime, box_unavailable_reason, box_next_step, box_daemon_reason
//   input.check        GET /api/workspace/check for the folder (the profile's default_cwd, or the Desk path)
//   input.boxReady     the dialog's box gate is open (syncSpawnGate): a layer exists and can start now
//   input.storeLocked  the credential store is set up and locked (spawnStoreLocked)
//   input.isRoot       the folder is already a workspace root (Files can open it, no add_root disclosure). Absent: the check's own
//                      `root` field ("" when the folder is not under any root).
// -> {action, reason?, prefill?}
//   "spawn"   start now; prefill is the request {agent, cwd, runtime, clone: false, options: {}}
//   "dialog"  open the New session dialog with prefill; reason says why it is not a direct start
//   "create"  Desk is not there yet: the create notice (8.2); "repair": its marker or folder is damaged (5.3 repair notice)
//   "refuse"  nothing to start: reason is the toast (the box gate's reason and fix, or why the Desk folder is not CuliBox's)
function oneClickPlan(input) {
  const x = input && typeof input === "object" ? input : {};
  const p = x.profile && typeof x.profile === "object" ? x.profile : null;
  const desk = x.desk && typeof x.desk === "object" ? x.desk : null;
  const meta = x.meta && typeof x.meta === "object" ? x.meta : null;
  const dialog = (reason, prefill) => ({ action: "dialog", reason, prefill });

  if (!p || !ocText(p.name)) return { action: "dialog", reason: ocGone(x.profileName || (desk && desk.one_click_profile)) };

  const isDesk = p.desk === true;
  const cwd = isDesk && desk ? ocText(desk.path) : ocText(p.default_cwd);
  const tier = ocDep("spawnRuntimeDefault", "./tier.js")(p, meta ? meta.box_runtime || "" : "");
  const prefill = { agent: p.name, cwd, runtime: tier || ocText(p.runtime), clone: false, options: {} };

  // Tier: a Host run is the dialog's to confirm (hostDropsConfirm and the Host warning), never a one-click spawn.
  if (tier === "host") return dialog("This profile runs on the host.", prefill);

  // Box gate: a profile that needs a box is refused here, with the same reason and fix the dialog shows (spec 6.5).
  const gate = ocDep("spawnBoxGate", "./spawnpreview.js")({
    profile: p, metaLoaded: !!meta, tier,
    boxRuntime: meta ? meta.box_runtime || "" : "",
    boxUnavailableReason: meta ? meta.box_unavailable_reason : "",
    boxDaemonReason: meta ? meta.box_daemon_reason : "",
    boxNextStep: meta ? meta.box_next_step : "",
    boxInstallUrl: "",
  });
  if (gate.blocked || (tier === "box" && x.boxReady !== true)) {
    const fix = [meta && ocText(meta.box_unavailable_reason), meta && ocText(meta.box_next_step)].filter(Boolean).join(" ");
    return { action: "refuse", reason: (gate.blocked && ocText(gate.text)) || fix || "Boxes are not available right now." };
  }
  // No box layer and the profile does not need one: it would run on this machine, which is the dialog's call.
  if (tier !== "box") return dialog("There is no box layer; the session would run on this machine.", prefill);

  // Desk: its folder must be CuliBox's before anything about the folder can be asked.
  if (isDesk) {
    const state = desk ? desk.state : "";
    if (state === "absent") return { action: "create", prefill };
    if (state === "invalid") return { action: "repair", prefill };
    if (state === "foreign") return { action: "refuse", reason: ocText(desk.reason) || "The Desk folder was not made by CuliBox." };
    if (!OC_STATES.includes(state)) return dialog("Desk's state is not known yet.", prefill);
  }

  if (cwd === "") return dialog("This profile has no folder to start in.", prefill);
  if (ocText(p.clone_of) !== "") return dialog("This profile works in a private copy.", prefill);
  const check = x.check && typeof x.check === "object" ? x.check : null;
  if (!check) return dialog("The folder has not been checked yet.", prefill);
  if (typeof check.git_repo === "string" && check.git_repo !== "") return dialog("A git folder boxes as a private copy.", prefill);
  // The dialog's reply box starts at the profile's reply default; with replies on and a bypass, it warns.
  if (ocDep("bypassWarningShown", "./spawnform.js")(p, {}, p.replyable === true)) return dialog("Permission checks are off for this run.", prefill);
  if (x.storeLocked === true) return dialog("The credential store is locked.", prefill);
  const line = ocDep("wsCheckLine", "./wspicker.js")(check, tier);
  if (line.kind !== "none" || line.text !== "") return dialog(line.text, prefill);
  const isRoot = typeof x.isRoot === "boolean" ? x.isRoot : ocText(check.root) !== "";
  if (!isRoot) return dialog("Starting here adds the folder to Files.", prefill);
  if (check.vm_shared === false) return dialog("The box VM can't see this folder.", prefill);

  return { action: "spawn", prefill };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { oneClickPlan };
}
