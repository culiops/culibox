package session

import (
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/launcher"
)

// MCPPreviewer answers which remote MCP servers a session would leave out,
// without building anything: the bundle provider's PreviewMCP.
type MCPPreviewer interface {
	PreviewMCP(includeUser bool, entries []bundle.EntryServer, reach bundle.Reach) ([]bundle.Drop, error)
}

// PreviewMCPLeftOut is what a boxed session of bin, account acct and bindings
// bs would leave out (#409), as coded drops, for the New session preview. nil
// when the spawn would leave nothing out by construction: no previewer, an
// unbound session, an agent that takes no MCP config, or an account with no
// CuliBox MCP config (no personal config and no token entry server).
func PreviewMCPLeftOut(src MCPPreviewer, bin string, acct account.Resolved, bs config.Bindings) ([]bundle.Drop, error) {
	if src == nil || !bs.Any() || !takesMCPConfig(bin) {
		return nil, nil
	}
	includeUser := acct.IsDefault || acct.InheritPersonal
	entries, _ := tokenServers(bs, nil)
	if !includeUser && len(entries) == 0 {
		return nil, nil
	}
	return src.PreviewMCP(includeUser, entries, mcpReach(bs))
}

// mcpReach is the reach check of a box bound by bs: the egress proxy's own
// admit rule, adapted to the bundle package's verdict.
func mcpReach(bs config.Bindings) bundle.Reach {
	return func(rawURL string) bundle.ReachVerdict {
		v := egress.MCPReach(bs, rawURL)
		return bundle.ReachVerdict{Host: v.Host, Port: v.Port, Code: v.Code, Allowable: v.Allowable}
	}
}

// boxMCPPlan is what a boxed spawn does about MCP: the personal-config mount
// (nil: none), the agent's extra args, the drops to report, and the C7
// fallback (nil: none).
type boxMCPPlan struct {
	mount    *box.Mount
	args     []string
	drops    []bundle.Drop
	fallback *mcpFallback
}

// mcpFallback undoes a leave-out whose only reason for the mount was the
// left-out servers, for a spawn into a live box started without that mount
// (#409 C7): the agent gets the shared bundle's config back, so it runs as it
// would have before, and nothing is reported as left out.
type mcpFallback struct {
	path       string        // the session config's in-box path, in argv
	bundlePath string        // the shared bundle's, which it replaced
	drops      []bundle.Drop // the drops without the left-out rows
	n          int           // how many servers stay in
}

// apply returns argv with the value of its --mcp-config flag put back to the
// bundle's, when that value is the session config's path. argv is not modified.
func (f *mcpFallback) apply(argv []string) []string {
	out := slices.Clone(argv)
	if i := slices.Index(out, "--mcp-config"); i >= 0 && i+1 < len(out) && out[i+1] == f.path {
		out[i+1] = f.bundlePath
	}
	return out
}

// boxMCP decides a boxed spawn's MCP config: token entry servers (they live in
// a config of the session's own) and, for a bound box, the remote servers its
// websites list refuses, which are left out (#409). It replaces the shared
// bundle's --mcp-config path only when there is something to add or leave out;
// otherwise the args, writes and mounts are today's, byte for byte (C10).
//
// A document with the user's own servers (includeUser) goes only to the
// personal-config dir, mounted only into boxes of an inheriting account; any
// other document goes to the binding dir. The mount is asked for whatever the
// bin (a box is shared by a workspace's bins and its mounts are fixed at
// start), and optional for a bin that takes no MCP config.
//
// bundles is nil with the bundle off; bundleFailed means it could not be built
// for this spawn. Both still write the entries, unprobed, and leave nothing out.
// grant is the spawn's bundle grant (nil: none), which the session config is
// composed from so the bundle is not ensured twice.
//
// An error refuses the spawn only on the token path, as before #409. When the
// only reason for a session config is leaving servers out, an error leaves them
// in instead: the plan is today's (D2, never a new refusal).
func boxMCP(spec launcher.SpawnSpec, brk BrokerHooks, bs config.Bindings, bundles Bundles, grant *bundle.Grant, bin string,
	includeUser, bundleFailed bool, drops []bundle.Drop) (boxMCPPlan, error) {
	plan := boxMCPPlan{args: spec.ExtraArgs, drops: drops}
	have := bundles != nil && !bundleFailed
	tokenMCP := hasTokenMCP(bs.Tokens)
	entries, tdrops := tokenServers(bs, drops)
	takes := takesMCPConfig(bin)
	fail := func(err error) (boxMCPPlan, error) {
		if tokenMCP {
			return boxMCPPlan{}, fmt.Errorf("spawn %s: preparing token MCP servers: %w", spec.Agent, err)
		}
		// err is not printed: a decode error can quote the user's MCP config.
		log.Printf("spawn %s: could not prepare the session MCP config, so its remote MCP servers stay as they are", spec.Agent)
		today := boxMCPPlan{args: spec.ExtraArgs, drops: drops}
		if takes && len(bs.Tokens) > 0 {
			today.drops = tdrops
		}
		return today, nil
	}

	// Composed when the flags need it, or (any bin) when only the left-out count
	// decides whether the box gets the mount. A non-inheriting account with no
	// entry server has no CuliBox MCP config, so nothing to leave out.
	var sm bundle.SessionMCP
	if have && bs.Any() && (includeUser || len(entries) > 0) && (takes || (includeUser && !tokenMCP)) {
		var err error
		if sm, err = bundles.SessionMCP(grant, includeUser, tdrops, entries, mcpReach(bs)); err != nil {
			return fail(err)
		}
	}
	if have && includeUser && (tokenMCP || sm.LeftOut > 0) {
		mt, err := bundles.SessionMCPMount(bs.Hash())
		if err != nil {
			return fail(err)
		}
		mt.Optional = !takes
		plan.mount = &mt
	}
	if !takes {
		// A shell is never handed agent flags.
		return plan, nil
	}
	if len(bs.Tokens) > 0 {
		plan.drops = tdrops
	}
	if len(entries) == 0 && sm.LeftOut == 0 {
		// Nothing to add or leave out: the bundle's own flags, byte for byte.
		return plan, nil
	}
	if !have {
		// Only entries get here (nothing is left out without a bundle).
		log.Printf("spawn %s: no config bundle, so token MCP servers are written unprobed and without the image's servers", spec.Agent)
		servers, d := bundle.ComposeSessionMCP(nil, nil, nil, tdrops, entries, boxEntryLauncher)
		doc, err := bundle.MarshalSessionMCP(servers)
		if err != nil {
			return fail(err)
		}
		sm = bundle.SessionMCP{Doc: doc, Key: "nobundle", Drops: d}
	}
	var path string
	var err error
	if have && includeUser {
		path, err = bundles.WriteSessionMCP(bs.Hash(), sm.Key, sm.Doc)
	} else {
		path, err = brk.WriteSessionMCP(bs, sm.Key, sm.Doc)
	}
	if err != nil {
		return fail(err)
	}
	args := slices.Clone(spec.ExtraArgs) // never write into the caller's slice
	var bundlePath string
	if i := slices.Index(args, "--mcp-config"); i >= 0 && i+1 < len(args) {
		bundlePath = args[i+1]
		args[i+1] = path
	} else {
		args = append(args, "--mcp-config", path, "--strict-mcp-config")
	}
	if includeUser && !tokenMCP && bundlePath != "" {
		// The mount is here only for the left-out servers: a live box without
		// it takes the bundle's config back instead of a refusal (C7).
		plan.fallback = &mcpFallback{path: path, bundlePath: bundlePath, drops: plan.drops, n: sm.LeftOut}
	}
	plan.args, plan.drops = args, sm.Drops
	return plan, nil
}

// logLeftOut says which remote MCP servers a session left out: name, host and
// code only, never a url.
func logLeftOut(agent string, drops []bundle.Drop) {
	var items []string
	for _, d := range drops {
		if d.Code == "" {
			continue
		}
		if d.Host == "" {
			items = append(items, fmt.Sprintf("%s (%s)", d.Name, d.Code))
		} else {
			items = append(items, fmt.Sprintf("%s (%s, %s)", d.Name, d.Host, d.Code))
		}
	}
	if len(items) > 0 {
		log.Printf("spawn %s: left out %d remote MCP server(s) its websites list refuses: %s", agent, len(items), strings.Join(items, ", "))
	}
}
