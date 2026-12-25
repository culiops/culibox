package channel

import (
	"errors"
	"time"
)

// Level is what a channel may do for a project's sessions.
type Level string

const (
	LevelOff    Level = "off"
	LevelName   Level = "name"   // project, session, that it waits
	LevelRead   Level = "read"   // also what the agent said
	LevelAnswer Level = "answer" // also answers
)

var levelRank = map[Level]int{LevelOff: 0, LevelName: 1, LevelRead: 2, LevelAnswer: 3}

// Valid reports whether l is a level.
func (l Level) Valid() bool { _, ok := levelRank[l]; return ok }

// AtLeast reports whether l allows what o allows. An unknown level is Off.
func (l Level) AtLeast(o Level) bool { return levelRank[l] >= levelRank[o] }

// States of a channel, as the settings page shows them.
const (
	StateOff      = "off"      // no bot connected
	StateStore    = "store"    // connected, waits for the encrypted store to be opened
	StateUnpaired = "unpaired" // the bot answers, nobody is paired
	StateOn       = "on"
	StatePaused   = "paused"
)

// Project is one project as the settings page lists it.
type Project struct {
	Name    string `json:"name"`
	MayHost bool   `json:"may_host"` // can start sessions on Host
	// Known: its agent can say that it waits. Nothing is sent for one that cannot.
	Known bool  `json:"known"`
	Apps  []App `json:"apps"` // the apps that are on
}

// App is an app of a project that has something to tell.
type App struct {
	Name  string `json:"name"`
	Title string `json:"title"`
}

// View is everything the settings page shows. No token is in it.
type View struct {
	Channels    []ChannelView `json:"channels"`
	Projects    []Project     `json:"projects"`
	AwayMinutes int           `json:"away_minutes"`
	StoreReady  bool          `json:"store_ready"` // the encrypted store exists
	StoreLocked bool          `json:"store_locked"`
	StoreLocks  bool          `json:"store_locks"` // it can be locked by hand (not on macOS)
}

// ChannelView is one channel on the settings page.
type ChannelView struct {
	Name     string           `json:"name"`
	Title    string           `json:"title"`
	State    string           `json:"state"`
	Trouble  string           `json:"trouble,omitempty"` // a sentence: why it does not work now
	Bot      *About           `json:"bot,omitempty"`
	Person   *Person          `json:"person,omitempty"`
	PairedAt *time.Time       `json:"paired_at,omitempty"`
	Address  string           `json:"address"` // CuliBox's address for the links, "" when not set
	HostOK   bool             `json:"host_ok"` // answers may go to Host sessions
	Levels   map[string]Level `json:"levels"`  // by project; one that is missing is off
	// Lowered: these projects share a box with the project named, whose lower
	// level counts for both now.
	Lowered map[string]string `json:"lowered"`
	// Switches are the apps that may tell, by project and app name.
	Switches map[string]map[string]bool `json:"switches"`
	Stats    Stats                      `json:"stats"`
}

// Stats are the last 28 days.
type Stats struct {
	Sent     int `json:"sent"`
	Answered int `json:"answered"`
	Refused  int `json:"refused"`
}

// PairCode is a one-time link that pairs whoever opens it first.
type PairCode struct {
	Link    string    `json:"link"`
	Expires time.Time `json:"expires"`
}

// Errors of the settings. The web layer gives each its words.
var (
	ErrNoChannel    = errors.New("no such channel")
	ErrNotConnected = errors.New("no bot is connected")
	ErrConnected    = errors.New("a bot is connected already")
	ErrNotPaired    = errors.New("nobody is paired")
	ErrNoStore      = errors.New("the encrypted store is not set up")
	ErrStoreLocked  = errors.New("the encrypted store is locked")
	ErrBadLevel     = errors.New("no such level")
	ErrBadProject   = errors.New("no such project")
	ErrBadAddress   = errors.New("the address must be http:// or https:// with a host name")
	ErrBadAway      = errors.New("away must be 1 to 240 minutes")
	ErrBadToken     = errors.New("this is not a bot token")
	// ErrUnreachable: the bot is connected, but its service has not answered yet.
	ErrUnreachable = errors.New("the service cannot be reached")
)

// StoreState is the encrypted store, as far as a channel needs to know it.
type StoreState struct {
	Ready  bool
	Locked bool
	Until  time.Time // when an open store closes by itself; zero when it does not
	Locks  bool      // it can be locked by hand
}

// Secrets is where the tokens are (*secretstore.Store).
type Secrets interface {
	Get(id string) ([]byte, error)
	Set(id string, value []byte, actor string) error
	Remove(id, actor string) error
}

// Deps is what the service needs.
type Deps struct {
	Path     string // its database file
	Sources  []Source
	Drivers  []Driver
	Secrets  Secrets
	Store    func() StoreState
	Projects func() []Project
	// Audit writes one row before the thing happens; an error stops it. name is
	// the channel's. detail never holds a word of a message.
	Audit func(action, name, actor, detail string) error
	Now   func() time.Time // nil: time.Now
	Logf  func(format string, args ...any)
	Every time.Duration // how often the sources are looked at; 0: 5 s
}

// Audit actions.
const (
	AuditConnected    = "channel_connected"
	AuditPaired       = "channel_paired"
	AuditPaused       = "channel_paused"
	AuditResumed      = "channel_resumed"
	AuditDisconnected = "channel_disconnected"
	AuditLevel        = "channel_level"     // detail "<project> <level>"
	AuditHost         = "channel_host"      // detail "on" or "off"
	AuditSwitch       = "channel_switch"    // detail "<project>/<app> on" or off
	AuditAddress      = "channel_address"   // detail: the address
	AuditSent         = "channel_sent"      // detail "<kind> <ref>"
	AuditAnswered     = "channel_answered"  // detail "<kind> <ref> text|choice|deny|allow"
	AuditRefused      = "channel_refused"   // detail "<why> <ref>"
	AuditStrangers    = "channel_strangers" // detail: how many messages since the last row
)

// SecretID is the name a channel's token has in the encrypted store.
func SecretID(channel string) string { return "channel-" + channel }
