"use strict";
// New page globals (#414). The static scripts are classic scripts sharing one global scope; another script, or app.js, calls
// these names bare. A require() of the defining file hides a name that is not a page global (a top-level const is not on
// globalThis, and `module.exports` can list a name the page never sees), so each is looked up in a vm context that has NO
// `module`/`require`: only the defining scripts are run, never app.js's page wiring. Each later task that adds a global
// appends its names here.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");

// script -> { name: typeof it must have }
const NEW_GLOBALS = {
  // servers.js paints the rows with these, serverspage.js adds a server and makes a link with them.
  "serversmodel.js": { srvParseLink: "function", srvMakeLink: "function", srvSignIn: "function", srvCleanName: "function", srvCleanStatus: "function", srvCountAgents: "function",
    srvMixed: "function", srvStep: "function", srvRowText: "function" },
  // app.js starts the block and paints this machine's row; serverspage.js asks a server and reads the list again.
  "servers.js": { srvStart: "function", srvPaintSelf: "function", srvReload: "function", srvStateOf: "function", srvKeepCode: "function", srvLiveCode: "function", srvAim: "function", srvSigns: "function", srvPaintSigns: "function", srvLook: "function", srvAsk: "function" },
  // Settings > Servers: shell.js calls the two tab hooks bare, settingshead.js the Add server button, servers.js the tick.
  "serverspage.js": { loadServersPage: "function", serversPageLeave: "function", serversPageAdd: "function", serversPageTick: "function" },
  // pageview.js draws what pageClean hands back; pagepick.js names a file as pageName does.
  "pageclean.js": { pageClean: "function", pageName: "function", pageLeftOutLine: "function", PAGE_FRAME_SANDBOX: "string" },
  // editormd.js and viewer-tab.js make an AgentPage; app.js calls pageBarRender bare; pagebar.js and linkgate.js call reviewbar.js's paste.
  "pagebar.js": { pageBarRender: "function" },
  // tabs.js's syncStrip asks for the page, app.js's renderNeedsBody makes its button.
  "openpage.js": { openPageFor: "function", openPageNow: "function", openPageButton: "function" },
  "reviewbar.js": { pasteAtPrompt: "function", pasteAgentGate: "function", reviewBarRow: "function", reviewBarOpen: "function" },
  "pagepick.js": { pickNew: "function", pickPress: "function", pickNote: "function", pickKeep: "function", pickMessage: "function" },
  // The menus that offer saved items call these; the rest of savedtype.js is its own.
  "savedtype.js": { svTypePrompt: "function", svTypeCommand: "function", svPasteNow: "function", svHoldEnter: "function", SV_SHELL_WAIT_MS: "number" },
  // app.js's renderNeedsBody and attention.js's cardContent call these bare.
  "claudelogin.js": { claudeLoginCard: "function", renderClaudeLoginBody: "function" },
  // tabs.js's ⋯, app.js's menu and palette.js call these bare.
  "savedmenu.js": { svMenuRow: "function", svPanelDrop: "function", svPaletteRows: "function" },
  // savedlist.js's rows and the palette start a prompt with these; spawnopts.js paints New session's links.
  "savedspawn.js": { svStart: "function", svStartWhy: "function", paintSpawnSaved: "function" },
  "spawnpreview.js": { pfKind: "function", pfFolder: "function", pfGroups: "function", pfSamePath: "function", PF_PROJECTS: "string", PF_TEMPLATES: "string", reachSummary: "function", reachLeftOut: "function", REACH_TITLE: "string",
    ownLoginDefault: "function", reachNeedsYou: "function", reachWebsites: "function", OWN_LOGIN_YOURS: "string", OWN_LOGIN_PROJECT: "string", OWN_LOGIN_NO_PUSH: "string", OWN_LOGIN_ONCE: "string",
    // The named capabilities behind the .claude gates; spawnform.js, profileview.js, profilepage.js and pfv-new.js call them bare.
    profHasAgentLogin: "function", profHasAgentOptions: "function", profOffersReplies: "function", profResumes: "function",
    // #410: app.js's shared-path line (paintSpawnShareHint) and Stop sharing call them bare.
    spawnShareHint: "function", shareRemoveBody: "function" },
  // app.js, spawnform.js, spawnpanel.js, tierpick.js, spawnopts.js and wspicker.js call them bare while globalThis.spawnResume is set.
  "spawnresume.js": { SPAWN_RESUME_TIED: "string", SPAWN_RESUME_PICK: "string", spawnResumeState: "function", spawnResumePayload: "function", spawnResumeProfile: "function", spawnResumeReplies: "function",
    spawnResumeMayPick: "function", spawnResumeBegin: "function", spawnResumeEnd: "function", spawnResumeHold: "function", spawnResumePicked: "function", spawnResumeOptions: "function",
    spawnResumeNote: "function", spawnResumeAccount: "function", spawnResumeBlock: "function", spawnResumeFocus: "function", spawnResumeStarted: "function", spawnResumeSays: "function",
    spawnResumeRefused: "function" },
  "tierpick.js": { tierOpensOn: "function", tierOpensOnText: "function", tierUsesParts: "function", tierUsesText: "function", tierLeftOutLine: "function", tierPhoneLines: "function", TP_CHANGE: "string",
    // renderTierPick paints the start line; tierPick reads the plan before it asks the dialog.
    tierStartPlan: "function", tierStartLine: "function",
    // app.js's spawnNeedsCopy reads the line on screen (R26); spawnpanel.js's reach reads the planned project (R27).
    tierStartLineShown: "function", tierPlannedProfile: "function",
    // The phone's start line; spawnpanel.js's reach reads the planned project on the phone too.
    tierPhoneConvertNow: "function" },
  // app.js's submit calls spawnOwnLoginToSend; tierpick.js draws Change from spawnOwnLoginView and opens it with spawnOwnLoginToggle.
  "spawnpanel.js": { spawnOwnLoginToSend: "function", spawnOwnLoginView: "function", spawnOwnLoginToggle: "function",
    // C3: tierpick.js and app.js's updateTierExplain record the list they drew; app.js's applyBoxMeta asks for the redraw.
    spawnOwnLoginShown: "function", spawnOwnLoginsChanged: "function",
    // N1: renderSpawnReach draws the list the start sends; the submit reads what is on screen.
    spawnOwnLoginForReach: "function", spawnOwnLoginOnScreen: "function",
    // #409: renderSpawnReach asks the preview; app.js's openSpawnDialog resets it.
    spawnMCPFetch: "function", spawnMCPReset: "function",
    // Library: renderSpawnReach asks the library preview; spawnMCPReset forgets it by name behind typeof.
    spawnLibFetch: "function", spawnLibReset: "function" },
  // C4: app.js's spawnSyncValues runs the touched values through the widening rule.
  "spawnform.js": { spawnTouchedPlan: "function", spawnTouchedNote: "function", carryModeDefault: "function", acctWidens: "function" },
  // profilepage.js, credentials.js and the phone editor call these bare; keephosts.js reads accessmodel.js's accSharedHost at run time.
  "keephosts.js": { pfBound: "function", keepTrigger: "function", keepFetch: "function", keepModel: "function", keepTicked: "function", keepMerge: "function", keepSaveLabel: "function", keepPanel: "function",
    KEEP_TITLE: "string", KEEP_BODY: "string", KEEP_RISK: "string", KEEP_NONE: "string", KEEP_WITHOUT: "string" },
  // profilepage.js and credentials.js call these bare; pfMovedLine and pfHostLockLine read tier.js's tierJoinWords at run time.
  "profileform.js": { pfHostKeeps: "function", pfCredsPhrase: "function", pfBoxReasons: "function", pfAutoBox: "function", pfMovedLine: "function", pfHostLock: "function", pfHostLockLine: "function" },
  // profilepage.js, pfv-cloud.js and pfv-new.js call these bare.
  "profileview.js": { pfvReadView: "function", pfvDetailView: "function", pfvStaysHost: "function", pfvWebsitesLine: "function", pfvLoginLine: "function", pfvLoginParts: "function", pfvMoreSummary: "function" },
  // camehomepage.js draws with camehome.js's rows and keptview.js's section; app.js's phone editor calls the two that bring work home.
  "camehome.js": { cameHomeModel: "function", cameHomeRow: "function", cameHomeMenuItems: "function", cameHomeNotHome: "function", cameHomeRead: "function",
    cameHomeNewest: "function", cameHomeReload: "function", cameHomeIsClone: "function", cameHomeBringHome: "function", cameHomeOverride: "function" },
  "keptview.js": { keptHost: "function", keptReload: "function" },
  // profilepage.js and pfv-cloud.js call these bare.
  "pfv-leftover.js": { loLines: "function", loNodes: "function", loShown: "function", loLoad: "function" },
  // app.js (chStart, chOnSessions, chProfiles), camehome.js (chShows, chPaint, chCountRead), profilepage.js (chProjectLine), safetyhome.js, palette.js.
  "camehomepage.js": { openCameHome: "function", chShows: "function", chPaint: "function", chCountRead: "function", chStart: "function", chOnSessions: "function",
    chProfiles: "function", chProjectLine: "function" },
  // app.js calls psStart and psOnSessions bare; palette.js will call openPastSessions and pastResume, and draw its rows from the model.
  "pastmodel.js": { psRows: "function", psButton: "function", psTitle: "function", psSub: "function", psAgo: "function", psSearch: "function", psListPath: "function", psItemPath: "function" },
  "pastpage.js": { openPastSessions: "function", pastResume: "function", psStart: "function", psOnSessions: "function" },
  // Saved prompts and commands: savedtype.js, savedmenu.js and savedlist.js call these bare; savedmodel.js calls agentPromptGate bare.
  "savedmodel.js": { svProjectOf: "function", svFor: "function", svFirstLine: "function", svCount: "function", svOffers: "function",
    svPromptGate: "function", svShellGate: "function", svShellFor: "function" },
  // profilepage.js, profileview.js and app.js call these bare; savedmenu.js and New session will call svLoad, svOpenList and svSaveForm.
  "savedlist.js": { svLoad: "function", svOpenList: "function", svSaveForm: "function", svProjectRow: "function", svRowBlock: "function", svGoesWith: "function" },
  "reviewmodel.js": { agentPromptGate: "function" },
  // One personal account: the other scripts, app.js and shell.js call these bare.
  "accounts.js": { acctCanonical: "function", acctPickerValue: "function", acctOpenRow: "function", acctLeave: "function" },
  // #409: spawnpreview.js reads the three accessmodel names bare when a Box start has left-out MCP servers; spawnpanel.js draws the
  // lines accesstab.js builds and asks for the preview.
  "accessmodel.js": { mcpLineText: "function", mcpLeftOutLines: "function", mcpLeftOutWord: "function", accQualifies: "function", accHoldsCredentials: "function", accListed: "function",
    // #448: mcpLeftOutLines puts the Choose tokens label on a stale token's line, read from librarymodel.js by bare name.
    accChooseTokens: "function" },
  // #448: pfv-library.js and app.js's phone editor draw the same tick group and read what a tick saves from these bare.
  "librarymodel.js": { libTokenGroup: "function", libTokenNext: "function", libTokenOff: "function", LIB_CHOOSE_TOKENS: "string", LIB_LAST_TOKEN_REASON: "string", LIB_TOKEN_CAP_REASON: "string", LIB_MAX_TOKENS: "number", LIB_TOKEN_LABEL: "string", LIB_TOKEN_CHOOSE_ONE: "function", LIB_BEARER_TOKEN_CHOICE: "function" },
  "accesstab.js": { accMCPLines: "function", accAllowOpen: "function", accOpenLibrary: "function" },
  "profilepage.js": { pfvFolderCheck: "function", pfvCameLinePaint: "function",
    // Final wave (F12): pfv-cloud.js names a domain row "Website" through it (its Remove button's label).
    pfvKindWord: "function",
    // #448: accesstab.js's Choose tokens opens the project at its Library block.
    pfvOpenLibrary: "function" },
  // #424: camehome.js's words and workhome.js's refusal target are looked up bare (a function by name, never a require in the page).
  "handbackmodel.js": { handbackKeptText: "function", hostRunCountText: "function", handbackCountText: "function", handbackProfileSel: "function", HOSTFILE_TITLE: "string" },
  "workhome.js": { mergeHomeTarget: "function" },
  // #424: the one opener; every "→ home" link (toasts, row lines, ask dialogs, banners) calls openSafetyHome / safetyHomeLink bare.
  // #424: steerrail.js's dropsRow reads accessmodel.js's mcpLineText bare; safetyhome.js's image home calls imagebanner.js's imageBannerUndismiss bare.
  "imagebanner.js": { imageBannerUndismiss: "function", imageBannerSync: "function", imageBannerModel: "function" },
  "safetyhome.js": { SAFETY_STATES: "object", openSafetyHome: "function", safetyHomeLink: "function", shHomeWord: "function", shHomeTitle: "function" },
  // Apps phase 1 (F2): pfv-apps.js draws the card from these; F3/F4 read the words bare.
  "appsmodel.js": { appsCardModel: "function", appsBlockModel: "function", appsRunWords: "function", appsTrialLines: "function", appsTrialFallback: "function",
    appsTrialAsk: "function", appsMoney: "function", appsHostTime: "function", appsSignsLine: "function", appsSigningLines: "function",
    appsGitHubWords: "function", appsGitHubList: "function", appsGitHubAlso: "function", appsGitHubLocked: "function",
    APPS_SSO_NOTE: "string", APPS_VM_OFF_TEXT: "string", APPS_MIGRATION_NOTE: "string" },
  // Running without a sign-in: credentials.js and pfv-apps.js call these bare.
  "unattmodel.js": { unattRow: "function", unattOffer: "function", unattDialog: "function", unattSetups: "function", unattOffAsk: "function", unattIsView: "function" },
  "unattended.js": { unattViews: "object", unattRead: "function", unattOpen: "function", unattLoadCreds: "function", unattRowNode: "function", unattSetupsNode: "function" },
  // F2: profilepage.js (pfvInputs, pfvDrawBlock, pfvShow), app.js's editProfile and librarypage.js call these bare; F3/F4 register their hooks.
  "pfv-apps.js": { pfappInput: "function", pfappReload: "function", pfappDrawRead: "function", pfappRepaint: "function", pfappRegisterHook: "function", pfappOpenFromLibrary: "function" },
  // appsenable.js reads the picks bare, pfv-appsenable.js asks for the list and draws it.
  "appsskills.js": { appsSkillsPicked: "function", appsSkillsNew: "function", appsSkillsAgain: "function", appsSkillsTake: "function",
    appsSkillsFail: "function", appsSkillsTick: "function", appsSkillsNode: "function", APPS_SKILLS_PICK: "string" },
  // F3: pfv-appsenable.js reads the dialog's model bare; librarypage.js calls pfappenLibraryOffer bare; pfv-apps.js's hooks open pfappenOpen.
  "appsenable.js": { appsEnNew: "function", appsEnAsk: "function", appsEnTake: "function", appsEnFail: "function", appsEnReady: "function",
    appsEnConfirmBody: "function", appsEnView: "function", appsEnTick: "function", appsEnPick: "function", appsEnParam: "function",
    appsEnParamValues: "function", appsEnFit: "function", appsEnSeed: "function" },
  // appsenable.js draws an app's GitHub part from these, pfv-appsenable.js draws and asks it, pfv-apps.js tells of added repositories.
  "appsgithub.js": { appsGhNew: "function", appsGhView: "function", appsGhConfirm: "function", appsGhTrim: "function", appsGhOwn: "function", appsGhBlocked: "function", appsGhNodes: "function", appsGhConfirmNodes: "function",
    appsGhCheck: "function", appsGhWaits: "function", APPS_GH_CHANGED: "string" },
  "pfv-appsenable.js": { pfappenOpen: "function", pfappenLibraryOffer: "function" },
  // F4: apprun.js reads the run model bare; pfv-apps.js's runDetail and runs hooks open apprunOpen.
  "apprunmodel.js": { appRunListPath: "function", appRunDetailPath: "function", appRunReportPath: "function", appRunOutputPath: "function", appRunPath: "function",
    appRunHistory: "function", appRunRow: "function", appRunDuration: "function", appRunNodes: "function", appRunMeasures: "function", appRunHead: "function",
    appRunCanApprove: "function", appRunOutputText: "function" },
  "apprun.js": { apprunOpen: "function" },
  // apprun.js draws a finding's edit through it.
  "apprunedit.js": { apprunEditBlock: "function" },
  // And the edit's buttons and "Changed by you" through this one.
  "apprunuse.js": { apprunUseNew: "function", apprunUseParts: "function", apprunUseOptions: "function", apprunUseChanges: "function", apprunUseRead: "function" },
  // F5: pfv-appsdelete.js reads the dialog's model bare; pfv-apps.js's delete hook opens pfappdelOpen.
  "appsdelete.js": { appsDelNew: "function", appsDelAsk: "function", appsDelTake: "function", appsDelFail: "function", appsDelReady: "function",
    appsDelView: "function", appsDelExported: "function", appsDelSkip: "function", appsDelConfirmBody: "function", appsDelRefused: "function",
    appsDelExportPath: "function", appsDelBytes: "function" },
  "pfv-appsdelete.js": { pfappdelOpen: "function" },
  // Library 3b: librarypage.js, settingshead.js, librarymodel.js and profileview.js call these bare.
  "librarytools.js": { libtRow: "function", libtNeedsAttention: "function", libtRowNode: "function", libtAfterRender: "function", libtHeld: "function",
    libtHold: "function", libtShow: "function", libtHeadState: "function", libtFingerprintField: "function", LIBT_HEAD: "string", LIBT_KIND: "string" },
  // Sidebar notices: every module that has a desktop row, sysbanner.js and safetyhome.js call these bare.
  "sidenotices.js": { noticeLayout: "function", noticeSet: "function", noticeEl: "function", noticeReveal: "function" },
  // app.js, tabs.js, pagehost.js and palette.js call these bare.
  "rowseen.js": { SEEN_ARIA: "string", seenRun: "function", seenUnread: "function", seenCanMark: "function", seenMark: "function", seenRelease: "function", ageText: "function", rowSeenWrap: "function", rowSeenPaint: "function", paintRowsSeen: "function" },
  // Settings > Telegram: shell.js calls the two hooks bare, channels.js the model.
  "channels.js": { loadChannels: "function", channelsLeave: "function" },
  "channelsmodel.js": { CHAN_NAME: "string", CHAN_LEVELS: "object", CHAN_WHAT: "string", CHAN_HOST_ASK: "string", CHAN_REVOKE: "string", CHAN_LEAVES: "string", CHAN_TWOSTEP: "string",
    CHAN_TWOSTEP_URL: "string", CHAN_BOTFATHER_URL: "string", chanIsView: "function", chanModel: "function", chanStatus: "function", chanStatsLine: "function",
    chanAllOff: "function", chanHostShown: "function", chanSetAll: "function", chanShape: "function", chanOnlyHere: "function", chanAddressNote: "function",
    chanAwayOptions: "function", chanCode: "function", chanLeft: "function", chanCountdown: "function", chanErrText: "function" },
  // Called bare by sidenotices.js when the layout crosses the phone edge.
  "handbackview.js": { handbackRepaint: "function" },
};

// A script's bare top-level dependency the page has before it runs: accesstab.js registers its pane view in app.js's table (line 977).
const SEED = { "accesstab.js": { paneViewRenderers: {} } };

for (const [file, names] of Object.entries(NEW_GLOBALS)) {
  test(file + " defines " + Object.keys(names).join(", ") + " as page globals (vm, no require)", () => {
    const ctx = vm.createContext(Object.assign({}, SEED[file]));
    new vm.Script(fs.readFileSync(path.join(STATIC, file), "utf8"), { filename: file }).runInContext(ctx);
    assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined", "the context has no module system");
    for (const [name, type] of Object.entries(names)) assert.strictEqual(vm.runInContext("typeof " + name, ctx), type, name);
  });
}

// The capability helpers read the server's one flag, and only a real true opens them (a missing or truthy-but-not-true flag does not).
test("profHasAgentLogin, profHasAgentOptions and profOffersReplies read the claude flag once and take only true (vm, no require)", () => {
  const ctx = vm.createContext({});
  new vm.Script(fs.readFileSync(path.join(STATIC, "spawnpreview.js"), "utf8"), { filename: "spawnpreview.js" }).runInContext(ctx);
  for (const fn of ["profHasAgentLogin", "profHasAgentOptions", "profOffersReplies", "profResumes"]) {
    assert.strictEqual(vm.runInContext(fn + "({ claude: true })", ctx), true, fn);
    for (const p of ["{ claude: false }", "{ claude: 'yes' }", "{}", "null", "undefined"]) assert.strictEqual(vm.runInContext(fn + "(" + p + ")", ctx), false, fn + " " + p);
  }
});

// And they work called bare, as the page calls them.
test("spawnpreview.js globals work called bare (vm, no require)", () => {
  const ctx = vm.createContext({});
  new vm.Script(fs.readFileSync(path.join(STATIC, "spawnpreview.js"), "utf8"), { filename: "spawnpreview.js" }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("PF_PROJECTS + '/' + PF_TEMPLATES", ctx), "Projects/Templates");
  assert.strictEqual(vm.runInContext("pfKind({ default_cwd: '/h/x' }, '/h')", ctx), "project");
  assert.strictEqual(vm.runInContext("pfGroups([{ name: 'a' }], '/h').templates.length", ctx), 1);
});

// tier.js loads before tierpick.js (index.html :983, :1117), so spawnRuntimeDefault reads tierPreselect from the page scope when it
// runs, not at load: with both scripts in a context that has no require it must still answer.
test("spawnRuntimeDefault and tierOpensOn work as page globals once tier.js and tierpick.js are loaded (vm, no require)", () => {
  const ctx = vm.createContext({});
  for (const f of ["tier.js", "tierpick.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined");
  assert.strictEqual(vm.runInContext("spawnRuntimeDefault({ runtime: 'host' }, 'runc')", ctx), "host");
  assert.strictEqual(vm.runInContext("spawnRuntimeDefault({ runtime: 'host', host_guardrail: ['AWS binding'] }, 'runc')", ctx), "host");
  assert.strictEqual(vm.runInContext("tierOpensOn({ profile: { name: 'p' }, cwd: '/h/x', home: '/h', git: { repo: '/h/x' } })", ctx), "clone");
  assert.strictEqual(vm.runInContext("tierOpensOnText('clone')", ctx), "Box · clone (automatic)");
});

// The Host lines and the reach summary, called bare. tier.js is loaded because tierLeftOutLine joins with tierJoinWords;
// spawnpreview.js reads sessionrow.js's AWS_FULL_ACCESS_TEXT only for the rows, never for the summary.
test("the Host lines and reachSummary work as page globals (vm, no require)", () => {
  const ctx = vm.createContext({});
  for (const f of ["tier.js", "tierpick.js", "spawnpreview.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined");
  assert.strictEqual(vm.runInContext("tierUsesText(tierUsesParts({ aws_connections: ['a'], tokens: ['t'] }, { own: [], conns: [] }))", ctx), "Uses: AWS a · token t");
  assert.strictEqual(vm.runInContext("tierLeftOutLine(['context paths', 'a setting'])", ctx), "Left out on Host: context paths and a setting.");
  assert.strictEqual(vm.runInContext("tierPhoneLines(tierModel({ profile: { name: 'p' }, cwd: '/h/x', home: '/h', picked: 'host' })).length", ctx), 2);
  assert.strictEqual(vm.runInContext("reachSummary({ profile: { aws_connections: ['a'], network: 'open' }, tier: 'box', meta: { aws_connections: [{ name: 'a' }] } }).map((p) => p.t).join('|')", ctx),
    "AWS a|websites: any public website");
});

// The own-login state as app.js and tierpick.js call it, bare. A page that has no /api/meta answer yet (no ownLogins global)
// takes nothing from this machine's login, and sends that: [] on Host (R30).
test("the own-login globals work called bare (vm, no require)", () => {
  const ctx = vm.createContext({ drawerDesktop: () => true, boxRuntime: "runc", currentProfile: () => ({ github_owners: ["acme"] }) });
  for (const f of ["tier.js", "spawnpreview.js", "spawnpanel.js", "tierpick.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined");
  vm.runInContext("spawnWhere = function () { return { runtime: 'host' }; };", ctx);
  assert.strictEqual(vm.runInContext("JSON.stringify(spawnOwnLoginToSend())", ctx), "[]");
  assert.strictEqual(vm.runInContext("spawnOwnLoginPicked().length", ctx), 0, "no ownLogins global yet: nothing");
  ctx.ownLogins = ["github"];
  assert.strictEqual(vm.runInContext("spawnOwnLoginPicked().join()", ctx), "github");
  assert.strictEqual(vm.runInContext("spawnOwnLoginView().groups[0].opts.map((o) => o.text).join('|')", ctx), "your login|the project's binding (read only, cannot push)");
  assert.strictEqual(vm.runInContext("ownLoginDefault({ github_owners: ['a'] }, ['github']).join()", ctx), "github");
  assert.strictEqual(vm.runInContext("reachNeedsYou([{ tone: 'warn' }])", ctx), true);
  assert.strictEqual(vm.runInContext("TP_CHANGE + '/' + OWN_LOGIN_ONCE", ctx), "Change/For this start only.");
});

// The moved line and the lock line join words with tier.js's tierJoinWords, a page global, not a require.
test("pfMovedLine and pfHostLockLine work as page globals once tier.js and profileform.js are loaded (vm, no require)", () => {
  const ctx = vm.createContext({});
  for (const f of ["tier.js", "profileform.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined");
  assert.strictEqual(vm.runInContext("pfMovedLine(['credentials', 'websites'])", ctx), "New session now opens on Box, because this project holds credentials and websites. Host is still one click away.");
  assert.strictEqual(vm.runInContext("pfHostLockLine(['credentials', 'websites'])", ctx), "Box, because this project has credentials and websites. Host is one click away in New session.");
  assert.strictEqual(vm.runInContext("pfAutoBox({ runtime: 'host', tokens: ['t'] }).doc.runtime", ctx), "box");
  assert.strictEqual(vm.runInContext("pfHostLock({ host_guardrail: ['AWS binding'] }).join()", ctx), "");
  assert.strictEqual(vm.runInContext("pfAutoBox({ runtime: 'host', tokens: ['t'] }, pfHostKeeps('host', 'host')).doc.runtime", ctx), "host");
  assert.strictEqual(vm.runInContext("pfCredsPhrase({ tokens: ['t'] })", ctx), "token t");
});

// The read view's new words, called bare as the page calls them (tierpick.js's tierOpensOn is read at run time).
test("pfvWebsitesLine, pfvLoginLine and pfvMoreSummary work as page globals (vm, no require)", () => {
  const ctx = vm.createContext({});
  for (const f of ["boxlogin.js", "spawnpreview.js", "tierpick.js", "profileview.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined");
  assert.strictEqual(vm.runInContext("pfvWebsitesLine({ tokens: ['t'], egress_allow: ['a.io'] })", ctx), "the built-in list + 1 more: a.io");
  assert.strictEqual(vm.runInContext("pfvLoginLine({ box_claude_credential: 'no' }, null)", ctx), "default · your login on Host; a box has no login · Paste a token");
  assert.strictEqual(vm.runInContext("pfvMoreSummary({ claude: true }, {})", ctx), "Also: CLAUDE.md imports, environment and args, never run on Host");
});

// A name declared twice in one classic script: the later declaration silently wins (on the page and under require), so an edit
// to the first copy changes nothing. Neither lint.sh's no-undef bundle check nor the globals above catch it (#414).
test("no static script declares a top-level function or variable twice", () => {
  const dup = [];
  for (const f of fs.readdirSync(STATIC).filter((n) => n.endsWith(".js"))) {
    const seen = new Map();
    for (const m of fs.readFileSync(path.join(STATIC, f), "utf8").matchAll(/^(?:async\s+)?(?:function\*?|const|let|var|class)\s+([A-Za-z_$][\w$]*)/gm)) {
      seen.set(m[1], (seen.get(m[1]) || 0) + 1);
    }
    for (const [name, n] of seen) if (n > 1) dup.push(f + ": " + name + " ×" + n);
  }
  assert.deepStrictEqual(dup, []);
});

// pfv-new.js registers its editor with profilepage.js's seam as it loads, so the two load together (the order index.html has);
// New session calls pfNewSource and pfnNewDoc bare.
test("pfv-new.js defines pfNewSource and pfnNewDoc as page globals, and they work called bare (vm, no require)", () => {
  const ctx = vm.createContext({});
  for (const f of ["spawnpreview.js", "profileform.js", "workmode.js", "profileedit.js", "profilepage.js", "pfv-new.js", "tierpick.js", "copydialog.js"]) {
    new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  }
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined", "the context has no module system");
  for (const name of ["pfNewSource", "pfnNewDoc", "pfNewName"]) assert.strictEqual(vm.runInContext("typeof " + name, ctx), "function", name);
  assert.strictEqual(vm.runInContext("pfNewSource([{ name: 'claude', claude: true }, { name: 'w', default_cwd: '/h/w', claude: true }], '/h')", ctx), "claude");
  assert.strictEqual(vm.runInContext("pfNewSource([{ name: 'w', default_cwd: '/h/w', claude: true }], '/h')", ctx), null);
  assert.strictEqual(vm.runInContext("pfNewName('/h/claude/', ['claude'])", ctx), "claude-2");
  assert.deepStrictEqual(JSON.parse(vm.runInContext("JSON.stringify(pfnNewDoc({ name: 'claude', bin: 'claude', runtime: 'host', rev: 'r' }, 'p', '/h/p'))", ctx)),
    { bin: "claude", runtime: "box", name: "p", default_cwd: "/h/p" });
});

// pfNewName is New project's and New session's name rule; it reads cdSlug and CD_NAME_MAX of its own file. copydialog.js
// reads tierpick.js's tierLeaves as it loads (index.html loads tierpick.js first).
test("copydialog.js defines pfNewName as a page global, and it works called bare (vm, no require)", () => {
  const ctx = vm.createContext({});
  for (const f of ["tierpick.js", "copydialog.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined", "the context has no module system");
  assert.strictEqual(vm.runInContext("typeof pfNewName", ctx), "function");
  assert.strictEqual(vm.runInContext("pfNewName('/home/u/My Repo.git', ['My-Repo.git'])", ctx), "My-Repo.git-2");
  assert.strictEqual(vm.runInContext("typeof cdNewProfileName", ctx), "undefined", "the old rule is gone");
});

// app.js's submit calls cdRollback and cdRollbackOK bare, tierpick.js calls cdStartPlan, and copyDialogRun its new helpers. They read
// spawnpreview.js's pfKind, tierpick.js's tierUsesParts and upload.js's humanBytes at run time (index.html loads all three before
// copydialog.js), never a require.
test("copydialog.js defines the Start plan and the rollback as page globals, and they work called bare (vm, no require)", async () => {
  const ctx = vm.createContext({});
  for (const f of ["upload.js", "spawnpreview.js", "tierpick.js", "copydialog.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined", "the context has no module system");
  for (const name of ["cdStartPlan", "cdNeedsDialog", "cdRollback", "cdRollbackOK", "cdTilde", "cdMeasure", "cdQuietStart"]) assert.strictEqual(vm.runInContext("typeof " + name, ctx), "function", name);
  assert.strictEqual(vm.runInContext("cdStartPlan({ profile: { name: 'claude' }, profileName: 'claude', refusal: { repo: '/h/code/p1', suggested: '/h/box-clones/claude' }, list: [], home: '/h' }).line", ctx),
    "Starting makes the project p1: a git repo runs in a box as a private copy (kept in ~/box-clones/p1).");
  assert.strictEqual(vm.runInContext("cdNeedsDialog({ git_home: false }, { enough: true })", ctx), false);
  assert.strictEqual(vm.runInContext("(function () { const p = cdStartPlan({ profile: { name: 'c' }, refusal: { repo: '/h/x', suggested: '/h/box-clones/c' }, list: [], home: '/h' }); return cdQuietStart(p, p.line) && !cdQuietStart(p, ''); })()", ctx), true);
  assert.strictEqual(vm.runInContext("cdRollbackOK({ status: 400, body: { error: 'x' } })", ctx), true);
  assert.match(vm.runInContext("copyDialogModel({ repo: '/h/r', git_home: false }, { enough: true }, { name: 'w', default_cwd: '/h/w', tokens: ['t'] }, { home: '/h', newName: 'r', conns: [] }).body", ctx),
    /This makes a new project, r, with the settings of w, including its credentials \(token t\)/);
  const sent = [];
  ctx.api = async (p, o) => { sent.push(p + " " + o.method); return null; };
  assert.strictEqual(await vm.runInContext("cdRollback({ name: 'p', rev: 'r' })", ctx), true);
  assert.deepStrictEqual(sent, ["/api/profiles/p?rev=r DELETE"]);
});

// The names app.js calls bare, with EVERY local script of index.html run in one context in page order, as the browser
// runs them: a later script cannot shadow one, and a name the page never sees (only under module.exports) is caught. No module system.
// A script that reaches the DOM or another browser API as it loads stops there, as it would on a page without one: its functions are
// declared before it runs. Only a browser global may stop a script: a name of the page that is missing at load time is a load-order bug.
test("app.js's new globals are functions with every page script loaded in page order (vm, no require)", () => {
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const files = [];
  for (const m of html.matchAll(/<script\s+src="\/([^"?#]+\.js)"/g)) if (!m[1].startsWith("vendor/") && !files.includes(m[1])) files.push(m[1]);
  assert.ok(files.length > 100, "found the page scripts");
  assert.ok(files.indexOf("keephosts.js") < files.indexOf("app.js") && files.indexOf("profileform.js") < files.indexOf("app.js"));
  const ctx = vm.createContext({});
  const BROWSER = /^(document|window|navigator|location|localStorage|sessionStorage|TextEncoder|TextDecoder|matchMedia|requestAnimationFrame|fetch|setTimeout|setInterval|performance|ResizeObserver|MutationObserver|addEventListener) is not defined$/;
  const stopped = [];
  for (const f of files) {
    try {
      new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx, { timeout: 5000 });
    } catch (e) {
      stopped.push(f);
      assert.ok(e && e.name === "ReferenceError" && BROWSER.test(e.message), f + " stopped on " + (e && e.message));
    }
  }
  assert.ok(stopped.includes("app.js"), "app.js's own wiring needs the DOM");
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined", "the context has no module system");
  for (const name of ["pfGroups", "pfKind", "tierPhoneLines", "spawnOwnLoginToSend", "cdStartPlan", "cdRollback", "cdRollbackOK",
    "pfAutoBox", "pfMovedLine", "pfHostLock", "pfHostLockLine", "keepTrigger", "keepFetch", "keepModel", "keepMerge", "keepPanel",
    "tierPhoneConvertNow"]) {
    assert.strictEqual(vm.runInContext("typeof " + name, ctx), "function", name);
  }
});

// #409: reachSummary and reachRows read mcpLeftOutLines and mcpLeftOutWord through spawnDep; on the page they are accessmodel.js's
// function declarations, with no require to fall back on.
test("reachSummary says the left-out MCP servers with accessmodel.js's page globals (vm, no require)", () => {
  const ctx = vm.createContext({});
  for (const f of ["accessmodel.js", "spawnpreview.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined");
  const input = "({ profile: { name: 'work', runtime: 'box', aws_connections: ['a'] }, tier: 'box', mcpRows: [{ name: 'kb', host: 'mcp.example-kb.com', port: 443, code: 'not_allowed', allowable: true }] })";
  assert.strictEqual(vm.runInContext("reachSummary(" + input + ").pop().t", ctx), "1 MCP server left out");
});
