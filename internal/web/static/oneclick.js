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

// ocDep: a function declared at the top level of another script (those are globalThis properties). Not for consts: see ocDialogOptions.
function ocDep(name, file) {
  return typeof globalThis[name] === "function" ? globalThis[name] : require(file)[name];
}

const OC_STATES = ["absent", "ours", "foreign", "invalid"];
const ocText = (v) => (typeof v === "string" ? v.trim() : "");
// desktop: the setting is a row of Desk's page there; on the phone it is at the top of Settings › Projects.
const ocGone = (name, desktop) => "One-click start " + (ocText(name) || "(unnamed)") + " no longer exists; choose one " +
  (desktop === true ? "on Desk's page in Settings › Projects" : "in Settings › Projects");

// ocReaches: the profile can reach more than its folder: a credential binding (AWS, inline or by connection; GitHub; static tokens), its
// own secrets, or an open network (egress_open). /api/profiles names these as aws_inline, aws_connections, github_owners and
// github_permissions, tokens, secrets and egress_open; the config's own names (aws, github) count too. Such a start is never direct:
// the dialog shows what it can reach.
function ocReaches(p) {
  const list = (v) => Array.isArray(v) && v.length > 0;
  const obj = (v) => v != null && typeof v === "object" && !Array.isArray(v);
  return obj(p.aws) || obj(p.aws_inline) || list(p.aws_connections) || obj(p.github) || list(p.github_owners) ||
    (obj(p.github_permissions) && Object.keys(p.github_permissions).length > 0) || list(p.tokens) || list(p.secrets) || p.egress_open === true;
}

// The carry note (what the last Start had that this one does not carry) does not apply to a direct spawn: it sends the profile's own
// defaults, never a remembered wider choice, so there is nothing to carry.

// ocDialogOptions: the options object the dialog holds for a profile it has just opened, without a remembered choice: each option def's
// value (renderOptions in app.js), the older bypass bool's row left out and read as Permission mode: Bypass while no permission_mode is
// stored (what dialogOptions() returns). bypassWarningShown, effectiveBypass and critRmView must be asked about these, not about {}.
function ocDialogOptions(p) {
  // Top-level consts of a classic script are not globalThis properties (ocDep would miss them and reach for require), but the bare names
  // resolve across scripts.
  const key = typeof PERM_MODE_KEY === "string" ? PERM_MODE_KEY : require("./spawnform.js").PERM_MODE_KEY;
  const bypassMode = typeof BYPASS_MODE === "string" ? BYPASS_MODE : require("./spawnform.js").BYPASS_MODE;
  const defs = Array.isArray(p.options) ? p.options.filter((o) => o && typeof o === "object" && typeof o.key === "string") : [];
  const legacyKey = ocText(p.legacy_bypass_key);
  const legacyOpt = legacyKey ? defs.find((o) => o.key === legacyKey) : null;
  const out = {};
  for (const o of defs) {
    if (legacyKey && o.key === legacyKey) continue;
    if (o.key === key) {
      const legacyStart = !!legacyOpt && legacyOpt.value === true && !o.value;
      out[o.key] = legacyStart ? bypassMode : o.value || "";
    } else out[o.key] = o.type === "bool" ? o.value === true : o.value == null ? "" : o.value;
  }
  return out;
}

// oneClickPlan: what the button does now.
//   input.profile      the one-click profile as /api/profiles returns it (ProfileView; `desk` marks the built-in Desk), or missing
//   input.profileName  its name, for the missing-profile sentence (falls back to input.desk.one_click_profile)
//   input.desk         GET /api/desk: {path, state: absent|ours|foreign|invalid, reason, ...}
//   input.meta         GET /api/meta: box_runtime, box_unavailable_reason, box_next_step, box_daemon_reason
//   input.check        GET /api/workspace/check for the folder (the profile's default_cwd, or the Desk path)
//   input.home         the user's home folder, to expand a leading ~ in the profile's folders (optional)
//   input.boxReady     the dialog's box gate is open (syncSpawnGate): a layer exists and can start now
//   input.storeLocked  the credential store is set up and locked (spawnStoreLocked)
//   input.isRoot       false when the caller knows the folder is not a workspace root. The check's own `root` field ("" = not under
//                      any root) decides too: either one saying "not a root" sends it to the dialog.
//   input.desktop      the desktop layout is up: only where the missing-profile sentence sends the user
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

  if (!p || !ocText(p.name)) return { action: "dialog", reason: ocGone(x.profileName || (desk && desk.one_click_profile), x.desktop) };

  const isDesk = p.desk === true;
  const cwd = isDesk && desk ? ocText(desk.path) : ocText(p.default_cwd);
  const tier = ocDep("spawnRuntimeDefault", "./tier.js")(p, meta ? meta.box_runtime || "" : "", cwd, ocText(x.home));
  const prefill = { agent: p.name, cwd, runtime: tier || ocText(p.runtime), clone: false, options: {} };

  // Desk: its folder must be CuliBox's before anything about the folder can be asked. null when it is (or this is not Desk).
  const deskStep = () => {
    if (!isDesk) return null;
    const state = desk ? desk.state : "";
    if (state === "absent") return { action: "create", prefill };
    if (state === "invalid") return { action: "repair", prefill };
    if (state === "foreign") return { action: "refuse", reason: ocText(desk.reason) || "The Desk folder was not made by CuliBox." };
    if (!OC_STATES.includes(state)) return dialog("Desk's state is not known yet.", prefill);
    return null;
  };

  // Tier: a Host run is the dialog's to confirm (its Host card and the Host warning), never a one-click spawn. Desk can run on
  // the host too (its tier is the user's), and its folder is made or repaired first, or the dialog's Start would be refused.
  if (tier === "host") return deskStep() || dialog("This project runs on the host.", prefill);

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
  if (tier !== "box") return deskStep() || dialog("There is no box layer; the session would run on this machine.", prefill);

  const step = deskStep();
  if (step) return step;

  if (ocReaches(p)) return dialog("This project has credentials or open network; check what it can reach.", prefill);
  if (cwd === "") return dialog("This project has no folder to start in.", prefill);
  if (ocText(p.clone_of) !== "") return dialog("This project works in a private copy.", prefill);
  const check = x.check && typeof x.check === "object" ? x.check : null;
  if (!check) return dialog("The folder has not been checked yet.", prefill);
  if (typeof check.git_repo === "string" && check.git_repo !== "") return dialog("A git folder boxes as a private copy.", prefill);
  // The dialog's reply box starts at the profile's reply default; with replies on and a bypass, it warns.
  const options = ocDialogOptions(p);
  if (ocDep("bypassWarningShown", "./spawnform.js")(p, options, p.replyable === true)) return dialog("Permission checks are off for this run.", prefill);
  // The critical-rm row of a box run: dimmed unless the run is in bypass, a plain or strong line when it is. A dimmed row is not a warning.
  const crit = ocDep("critRmView", "./spawnform.js")({ runtime: "box", clone: false }, ocDep("effectiveBypass", "./spawnform.js")(p, options));
  if (crit.show && !crit.disabled) return dialog("Permission checks are off for this run.", prefill);
  if (x.storeLocked === true) return dialog("The credential store is locked.", prefill);
  const line = ocDep("wsCheckLine", "./wspicker.js")(check, tier);
  if (line.kind !== "none" || line.text !== "") return dialog(line.text, prefill);
  // The server's "not under a root" is never overridden by the caller's flag; the flag can only narrow further.
  const isRoot = ocText(check.root) !== "" && x.isRoot !== false;
  if (!isRoot) return dialog("Starting here adds the folder to Files.", prefill);
  if (check.vm_shared === false) return dialog("The box VM can't see this folder.", prefill);

  return { action: "spawn", prefill };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { oneClickPlan };
}
