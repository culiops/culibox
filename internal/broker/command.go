package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/boxsock"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/hosthelper"
	"github.com/culiops/culibox/internal/netlimit"
	"github.com/culiops/culibox/internal/secretstore"
)

// The command's socket: `culibox env TOKEN... -- CMD`, run by hand or by a
// schedule, asks here for the tokens of a project saved as Host. There is no
// session behind such a request and no session token on it. What stands in for
// them is the socket itself: any program that runs as the user may ask, on Host
// also an agent, for any Host project, and that is no more than it can read
// without asking (the store's key, while the store is open). So the audit row is
// the point of this file: it is written before a value leaves, and it names the
// project, not who asked.
//
// No box may reach the socket: its folder is a sibling of what boxes mount and is
// never mounted itself.

// CommandSockRel is the command's socket under the state root.
const CommandSockRel = "broker/cli/s"

// commandPath is all that the command's socket serves, and no other listener does.
const commandPath = "/v1/command/tokens"

// maxCommandNames bounds one request: each name is a read of the store.
const maxCommandNames = 16

// maxCommandBody bounds the request's body: a folder's path (4096 bytes on Linux,
// and JSON may write one as six) and the names.
const maxCommandBody = 32 << 10

// commandReplyTime is how long the reply may take once a value is read. The
// server's own write limit runs from the request on, and a value can take longer
// than that: the Mac's Keychain waits for a click. The reply would then be lost
// after the row said that the token was given.
const commandReplyTime = 30 * time.Second

// commandLockedMsg is what a command reads when the store is locked. Not
// storeLockedMsg: the one who runs a command is the operator.
const commandLockedMsg = "the store is locked; unlock it in CuliBox or run: culibox store unlock"

// CommandSource decides the project a command gets its tokens from: the one
// named, else the one whose folder holds cwd. The error's text goes to the user as
// it is; project is set beside it when it is about one.
type CommandSource func(name, cwd string) (project string, tokens []config.StaticToken, err error)

// SetCommandSource installs the source. The socket may already serve: until then
// a command is told that CuliBox is starting, so call it only once every project
// is loaded. With some missing, a folder's project could be the wrong one.
func (b *Broker) SetCommandSource(s CommandSource) { b.cmdSrc.Store(&s) }

// CommandRequest is the body of POST /v1/command/tokens. Cwd is the folder the
// command runs in, absolute; it is not used when Project names one.
type CommandRequest struct {
	Project string   `json:"project,omitempty"`
	Cwd     string   `json:"cwd"`
	Names   []string `json:"names"`
}

// CommandReply answers it, with the tokens in the order asked.
type CommandReply struct {
	Project string             `json:"project"`
	Tokens  []hosthelper.Token `json:"tokens"`
}

// commandListener is the unix listener of CommandSockRel: every request on it is
// a command's.
type commandListener struct{ net.Listener }

func withCommand(ctx context.Context) context.Context {
	return context.WithValue(ctx, presenterKey{}, presenter{command: true})
}

// fromCommand: the request arrived on the command's socket.
func fromCommand(ctx context.Context) bool {
	p, _ := ctx.Value(presenterKey{}).(presenter)
	return p.command
}

// listenCommand opens the command's socket, with a Host socket's connection cap.
// nil when it cannot, which is logged: sessions do not need it, so the broker runs
// without it.
func listenCommand(stateRoot, goos string) net.Listener {
	l, _, err := boxsock.Listen("broker", stateRoot, path.Dir(CommandSockRel), path.Base(CommandSockRel), maxSockPathFor(goos))
	if err != nil {
		log.Printf("broker: culibox env will get no answer, its socket %s did not open: %v", filepath.Join(stateRoot, CommandSockRel), err)
		return nil
	}
	return &commandListener{netlimit.ListenerWithNotice(l, maxSockConns, func() {
		log.Printf("broker: the socket of culibox env is at its limit of %d open connections; further connections wait until one closes", maxSockConns)
	})}
}

// serveCommand answers every request on the command's socket: all the tokens
// asked for, or none.
func (b *Broker) serveCommand(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != commandPath {
		replyErr(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodPost {
		replyErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	req, ok := readCommandRequest(w, r)
	if !ok {
		replyErr(w, http.StatusBadRequest, `expected {"cwd":"...","names":["..."]}`)
		return
	}
	src := b.cmdSrc.Load()
	if src == nil {
		replyErr(w, http.StatusServiceUnavailable, "CuliBox is still starting; try again in a moment")
		return
	}
	project, bound, err := (*src)(req.Project, req.Cwd)
	now := b.now()
	row := func(token string) Row {
		return Row{Time: now, Profile: project, Provider: ProviderStatic, Subject: token, Tier: TierCommand}
	}
	// refuse is a 403 and, once there is a project to name, its row.
	refuse := func(token, why string) {
		if project != "" {
			denied := row(token)
			denied.Outcome, denied.Error = OutcomeDeniedScope, sanitize(why)
			b.recordDenied(denied)
		}
		replyErr(w, http.StatusForbidden, why)
	}
	if err != nil {
		refuse(req.Names[0], err.Error())
		return
	}
	if len(bound) == 0 {
		refuse(req.Names[0], project+" has no tokens; tick them in the project's Access")
		return
	}
	entries := make([]config.StaticToken, len(req.Names))
	rows := make([]Row, len(req.Names))
	for i, name := range req.Names {
		e, ok := config.TokenByName(bound, name)
		if !ok {
			refuse(name, fmt.Sprintf("%s has no token %q; it has %s", project, name, tokenNames(bound)))
			return
		}
		entries[i], rows[i] = e, row(name)
		rows[i].ScopeHash = e.DefHash()
	}

	b.mu.Lock()
	allowed := b.allowSomeLocked("command:"+project, bucketStatic, "", len(entries), now) // no session id has a ":"
	b.mu.Unlock()
	if !allowed {
		denied := rows[0]
		denied.Outcome = OutcomeRateLimited
		b.recordDenied(denied)
		replyErr(w, http.StatusTooManyRequests, fmt.Sprintf("this would be more than %d tokens from %s in a minute; wait a minute and try again", staticFetchesPerMinute, project))
		return
	}

	// Every value is read before the first row is written, so that a token that
	// cannot be read leaves no row saying that the ones before it were given.
	reply := CommandReply{Project: project, Tokens: make([]hosthelper.Token, len(entries))}
	for i, e := range entries {
		value, err := b.resolve.Resolve(e.Value)
		// After each read, so that a refusal arrives too. A writer without a
		// deadline to set goes on with what it has.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(commandReplyTime))
		if errors.Is(err, credref.ErrLocked) {
			denied := rows[i]
			denied.Outcome, denied.Error = OutcomeStoreLocked, commandLockedMsg
			b.recordDenied(denied)
			replyErr(w, http.StatusServiceUnavailable, commandLockedMsg)
			return
		}
		if kind, unavailable := b.recordUnavailable(rows[i], err); unavailable {
			replyErr(w, http.StatusServiceUnavailable, commandUnavailableMsg(kind))
			return
		}
		if err == nil && !utf8.Valid(value) {
			err = errNotUTF8
		}
		if err != nil {
			denied := rows[i]
			denied.Outcome, denied.Error = OutcomeUnresolved, sanitize(err.Error()) // names the reference, never the value
			b.recordDenied(denied)
			replyErr(w, http.StatusServiceUnavailable, e.Name+": "+denied.Error)
			return
		}
		reply.Tokens[i] = hosthelper.Token{Value: string(value), Env: e.Env, ConfigEnv: e.ConfigEnv}
		if e.ConfigEnv == nil {
			reply.Tokens[i].ConfigEnv = map[string]string{}
		}
	}
	if r.Context().Err() != nil {
		return // the client left while its project or a value was read: nothing is given, so no row says so
	}
	// Then the rows, before any value leaves (fail closed). When a later one cannot
	// be written, the ones before it say more than was given; never less.
	for _, given := range rows {
		given.Outcome = OutcomeFetched
		if err := b.rec.Record(given); err != nil {
			log.Printf("broker: audit write failed (%v); the tokens a command asked of project %q are withheld", err, project)
			replyErr(w, http.StatusServiceUnavailable, "CuliBox could not audit this token fetch, so it was not issued; retry shortly")
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(reply)
}

// errNotUTF8 refuses a value that the reply cannot hold: JSON puts another
// character where the bytes are not UTF-8, and the command would get a key that
// is not the one saved.
var errNotUTF8 = errors.New("its value is not UTF-8 text, so it cannot be passed on; save it again")

// commandUnavailableMsg is what `culibox env` says when the store gives no value.
// It is boxUnavailableMsg for the user at a terminal of this machine, who is the
// operator and can act. The path and the reason are what culibox doctor shows.
func commandUnavailableMsg(k secretstore.UnavailableKind) string {
	switch k {
	case secretstore.KindAccess:
		return "the store's key could not be read from the macOS Keychain; unlock the login keychain, or click Allow when macOS asks about CuliBox, then run the command again"
	case secretstore.KindKeyLost:
		return "the store's key is lost, so its values cannot be read; run: culibox doctor"
	}
	return "CuliBox cannot read its store; run: culibox doctor"
}

// readCommandRequest reads exactly one well-formed CommandRequest. An unknown
// field is refused: a "project" misspelled by some other client would else fall
// back to the folder's.
func readCommandRequest(w http.ResponseWriter, r *http.Request) (req CommandRequest, ok bool) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCommandBody))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(&struct{}{}) != io.EOF { // one object, nothing after it
		return req, false
	}
	if len(req.Names) == 0 || len(req.Names) > maxCommandNames || req.Project == "" && !filepath.IsAbs(req.Cwd) {
		return req, false
	}
	seen := map[string]bool{}
	for _, n := range req.Names {
		if !config.ValidTokenName(n) || seen[n] {
			return req, false
		}
		seen[n] = true
	}
	return req, true
}

// tokenNames is the names of ts as a message lists them.
func tokenNames(ts []config.StaticToken) string {
	names := make([]string, len(ts))
	for i, t := range ts {
		names[i] = t.Name
	}
	return strings.Join(names, ", ")
}
