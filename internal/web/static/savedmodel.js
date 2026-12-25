"use strict";

// Saved prompts and commands, the pure half: which items a session or a project shows, and whether one may be typed into a terminal
// now. DOM-free so `node --test` reaches it. savedtype.js asks the gates again in the same tick as the paste; whether the terminal is
// on screen is insertDecision's question, not this file's.
//
// A prompt goes only to an agent, a command only to a shell. A shell takes pasted blocks too, so a prompt pasted there would run as
// commands on Enter; and a command pasted into an agent, vim or a program that asks y/n is an answer to something else. Both read the
// named capabilities of the sessions row (agent_prompt, shell_prompt), never a name, a title or "is Claude".
//
// Every gate is fail-closed: a field that is missing, or is not the one value that means yes, refuses.

const SV_GONE = "That session is gone";
const SV_OFF = "Not connected";

// A page global, or under node the module that defines it.
function svDep(name) {
  const g = {
    isNestedShell: typeof isNestedShell === "function" ? isNestedShell : null,
    liveShellsOf: typeof liveShellsOf === "function" ? liveShellsOf : null,
    shellRuns: typeof shellRuns === "function" ? shellRuns : null,
    agentPromptGate: typeof agentPromptGate === "function" ? agentPromptGate : null,
  }[name];
  if (g) return g;
  const from = { isNestedShell: "./shellnest.js", liveShellsOf: "./shellnest.js", shellRuns: "./shelldock.js", agentPromptGate: "./reviewmodel.js" }[name];
  return require(from)[name];
}

// --- which items ---------------------------------------------------------

// The project whose items a session shows: a companion shell's is its parent's; any other row's is its own.
function svProjectOf(row, rows) {
  const s = svDep("isNestedShell")(row, rows) ? rows.find((p) => p && p.id === row.parent_id) : row;
  return (s && s.agent) || "";
}

// {prompts, commands} for a project: its own items first, then those for all projects, each part by name. No project gives the
// all-projects ones alone. The items are the caller's own objects: what a menu showed is what is typed (D5). An item with a kind or a
// project this page does not know is left out: one without a project is not "for all projects".
function svFor(items, project) {
  const list = Array.isArray(items) ? items : [];
  const byName = (a, b) => String(a.name).localeCompare(String(b.name)) || String(a.id).localeCompare(String(b.id));
  const pick = (kind) => {
    const of = (p) => list.filter((it) => it && it.kind === kind && it.project === p).sort(byName);
    return project ? of(project).concat(of("")) : of("");
  };
  return { prompts: pick("prompt"), commands: pick("command") };
}

// The first line with something on it, for a row; the rest is dropped.
function svFirstLine(text) {
  if (typeof text !== "string") return "";
  return text.trim().split(/[\r\n\u2028\u2029]/)[0].trim();
}

// How many items are the project's own (what goes with it when it is deleted). The all-projects ones are nobody's.
function svCount(items, project) {
  return project && Array.isArray(items) ? items.filter((it) => it && it.project === project).length : 0;
}

// --- where one may be typed ----------------------------------------------

// A listed session that has not ended. The server always sends `exited`, so a row without it is not known to run.
function svRuns(row) {
  return !!row && row.exited === false && svDep("shellRuns")(row);
}

// Can "+ Shell" open a shell beside this session? Not beside a companion shell (nesting is one level), and not beside an app's Open
// session, which the server refuses (api.go handleSpawnShell).
function svCanHaveShell(row) {
  return svRuns(row) && !row.parent_id && !row.app_open;
}

// What a menu offers for this session: prompts when it is an agent, commands when it is a shell or can have one beside it. This says
// what to list, not what may be typed now: the gates below say that.
function svOffers(row, rows) {
  if (!svRuns(row)) return { prompts: false, commands: false };
  const underApp = !!row.parent_id && (rows || []).some((p) => p && p.id === row.parent_id && p.app_open);
  return { prompts: row.agent_prompt === true, commands: !underApp && (row.shell_prompt === true || svCanHaveShell(row)) };
}

// Is `term` (a TerminalTab) this session's, with its socket open and no old output still being parsed? A closed socket drops a paste
// silently, and during a replay the modes read below are the old output's, not the program's.
function svConnected(row, term) {
  return !!term && term.id === row.id && !!term.term && !!term.ws && term.ws.readyState === 1
    && typeof term.replaying === "function" && term.replaying() === false;
}

function svName(row) {
  return row.name || row.id || "The session";
}

// A sign-in, a locked store and a refused login are not questions in the terminal: the row says what to do.
function svAway(row) {
  return row.need === "sso" || row.need === "store_locked" || row.need === "login";
}

// "" when the session waits on nobody, else the sentence that says who must act first. `need` is absent when there is none.
function svNeedWhy(row) {
  if (svAway(row)) return svName(row) + " needs you first; see its row";
  if (row.need || row.activity === "waiting") return svName(row) + " is waiting on you; answer it first";
  return "";
}

// May a saved PROMPT be typed into this session now? agentPromptGate's rules (a finished turn passes), then the connection.
// {ok, why}.
function svPromptGate(row, term) {
  const no = (why) => ({ ok: false, why });
  if (!svRuns(row)) return no(SV_GONE);
  const g = svDep("agentPromptGate")(row, term);
  if (!g.ok) {
    const away = row.agent_prompt === true && !g.busy && svAway(row);
    return no(away ? svNeedWhy(row) : g.why);
  }
  return svConnected(row, term) ? { ok: true, why: "" } : no(SV_OFF);
}

// May a saved COMMAND be typed into this session now (D7)? {ok, why}. It must be a running shell that waits on nobody, connected, on
// the normal screen (vim, less and an agent started by hand use the alternate one) and with bracketed paste on: bash and zsh turn it
// on at their prompt and off while a program runs, so a y/n question refuses too. A shell this page never saw turn it on
// (pasteSeen, terminal-tab.js) either cannot (dash, macOS's bash 3.2) or was at its prompt before CuliBox restarted, which kept
// none of its output: its next prompt tells. One that has just printed reads "working" and passes; the terminal, not the activity,
// says whether it is at its prompt.
// The sentences name the shell by row.name: pass a row whose name is the one on screen ("shell 1", shellLabel).
function svShellGate(row, term) {
  const no = (why) => ({ ok: false, why });
  if (!svRuns(row)) return no(SV_GONE);
  const noPaste = no(svName(row) + " does not accept pasted text here");
  if (row.shell_prompt !== true) return noPaste;
  const need = svNeedWhy(row);
  if (need) return no(need);
  if (row.activity !== "idle" && row.activity !== "working") return no(SV_OFF);
  if (!svConnected(row, term)) return no(SV_OFF);
  const screen = term.term.buffer && term.term.buffer.active && term.term.buffer.active.type;
  const paste = term.term.modes && term.term.modes.bracketedPasteMode;
  if (screen === "normal" && paste === false && term.pasteSeen === false) return no(svName(row) + " has not shown a prompt that takes pasted text; press Enter in it and pick again");
  if (screen === "alternate" || (screen === "normal" && paste === false)) return no(svName(row) + " is running something; wait for its prompt");
  if (screen !== "normal" || paste !== true) return noPaste;
  return { ok: true, why: "" };
}

// The shell a command for session `sid` goes to (D8): {id, others}, `others` being the ids of its other running shells. `dock` is the
// session's dock state, {active, ids} (a pane's `dock`, or shellDockOf(sid) when the pane draws none): its active shell, else the
// first one docked, else the oldest running one. It answers a shell that is busy or cannot take a command too: svShellGate refuses
// it, and nothing opens a second one instead.
// {id: ""} says "open one", and only for a session that can have a shell. A shell is its own; so is a session that is gone or can
// have none, and svShellGate then says why.
function svShellFor(sid, rows, dock) {
  const row = (rows || []).find((s) => s && s.id === sid);
  if (!row || row.shell_prompt === true || !svCanHaveShell(row)) return { id: sid, others: [] };
  const live = svDep("liveShellsOf")(sid, rows).filter(svDep("shellRuns")).map((s) => s.id);
  if (!live.length) return { id: "", others: [] };
  const docked = dock && Array.isArray(dock.ids) ? dock.ids : [];
  const id = [dock && dock.active, ...docked].find((x) => live.includes(x)) || live[0];
  return { id, others: live.filter((x) => x !== id) };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { svProjectOf, svFor, svFirstLine, svCount, svOffers, svPromptGate, svShellGate, svShellFor };
}
