package channel

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	defaultEvery = 5 * time.Second
	defaultAway  = 10 // minutes
	pairFor      = 10 * time.Minute
	ownActor     = "culibox" // the audit actor of what CuliBox does by itself
	awayKey      = "away_minutes"
)

// Service is the core. One mutex guards its memory and every decision; it is
// never held while a channel or a source works on something slow.
type Service struct {
	d      Deps
	db     *store
	here   presence
	gone   forgotten
	ctx    context.Context
	cancel context.CancelFunc
	jobs   sync.WaitGroup // sends and deliveries
	runs   sync.WaitGroup // connections and the loop
	stop   sync.Once
	// sleep waits, or returns false when ctx ends first. Tests replace it.
	sleep func(ctx context.Context, d time.Duration) bool
	// watchEvery is the time between two looks at the rights of an answer that is
	// being delivered.
	watchEvery time.Duration

	admin sync.Mutex // one change of the settings at a time; taken before mu

	mu     sync.Mutex
	closed bool
	away   int
	conns  map[string]*conn         // connections with their token in memory
	ending map[string]chan struct{} // the last connection that was closed, until it is over
	wrong  map[string]string        // why a connected channel has no connection
	codes  map[string]pairing
	misses map[string]int            // item -> ticks without its prompt
	own    map[string]map[int]string // item -> question -> the person's own words
	refs   map[string]*sync.Mutex    // one delivery at a time for each ref
	said   map[string]string         // errors that are in the log already
	purged time.Time
	// The encrypted store when it was last seen open.
	storeOpen  bool
	storeUntil time.Time
}

type pairing struct {
	code    string
	expires time.Time
}

// New opens the database. Nothing runs before Start.
func New(d Deps) (*Service, error) {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logf == nil {
		d.Logf = func(string, ...any) {}
	}
	if d.Every <= 0 {
		d.Every = defaultEvery
	}
	db, err := openStore(d.Path)
	if err != nil {
		return nil, err
	}
	s := &Service{
		d: d, db: db, sleep: sleepReal, watchEvery: time.Second,
		conns: map[string]*conn{}, ending: map[string]chan struct{}{}, wrong: map[string]string{},
		codes: map[string]pairing{}, misses: map[string]int{}, own: map[string]map[int]string{}, refs: map[string]*sync.Mutex{}, said: map[string]string{},
	}
	if s.away, err = db.setting(awayKey, defaultAway); err != nil {
		db.close()
		return nil, err
	}
	// Nobody can say what happened to the store while CuliBox was down: what
	// was sent before it is opened again is not used.
	if st := d.Store(); !st.Ready || st.Locked {
		if err := db.setDropAll(); err != nil {
			db.close()
			return nil, err
		}
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.here.touch(d.Now())
	return s, nil
}

func sleepReal(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Start runs the loop and the connections until ctx ends or Stop.
func (s *Service) Start(ctx context.Context) {
	context.AfterFunc(ctx, s.cancel)
	s.runs.Go(func() {
		for ok := true; ok; ok = s.sleep(s.ctx, s.d.Every) {
			s.tick()
		}
	})
}

// Stop ends everything and waits for it.
func (s *Service) Stop() {
	s.stop.Do(func() {
		s.mu.Lock()
		s.closed = true // no new job or connection from here on
		s.mu.Unlock()
		s.cancel()
		s.runs.Wait()
		s.jobs.Wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.forgetNow()
		s.db.close()
	})
}

// Touch: somebody uses CuliBox.
func (s *Service) Touch() { s.here.touch(s.d.Now()) }

// bg runs a job beside the caller. s.mu is held.
func (s *Service) bg(fn func(ctx context.Context)) {
	if !s.closed {
		s.jobs.Go(func() { fn(s.ctx) })
	}
}

func (s *Service) driver(name string) (Driver, bool) {
	i := slices.IndexFunc(s.d.Drivers, func(d Driver) bool { return d.Name == name })
	if i < 0 {
		return Driver{}, false
	}
	return s.d.Drivers[i], true
}

// connected reads a channel's row, or says what is missing. s.mu is held.
func (s *Service) connected(name string) (channelRow, error) {
	if _, ok := s.driver(name); !ok {
		return channelRow{}, ErrNoChannel
	}
	r, ok, err := s.db.channel(name)
	if err == nil && !ok {
		err = ErrNotConnected
	}
	return r, err
}

func (s *Service) audit(action, name, actor, detail string) error {
	if err := s.d.Audit(action, name, actor, detail); err != nil {
		s.d.Logf("channels: no audit row for %s of %s: %v", action, name, err)
		return err
	}
	return nil
}

// View is everything the settings page shows.
func (s *Service) View() View {
	st := s.d.Store()
	v := View{Channels: []ChannelView{}, Projects: append([]Project{}, s.d.Projects()...), StoreReady: st.Ready, StoreLocked: st.Locked, StoreLocks: st.Locks}
	s.mu.Lock()
	defer s.mu.Unlock()
	v.AwayMinutes = s.away
	for _, d := range s.d.Drivers {
		v.Channels = append(v.Channels, s.channelView(d))
	}
	return v
}

func (s *Service) channelView(d Driver) ChannelView {
	v := ChannelView{Name: d.Name, Title: d.Title, State: StateOff, Levels: map[string]Level{}, Lowered: map[string]string{}, Switches: map[string]map[string]bool{}}
	fail := func(err error) ChannelView {
		s.d.Logf("channels: read %s: %v", d.Name, err)
		v.Trouble = "CuliBox cannot read its record of this channel."
		return v
	}
	var err error
	if v.Stats, err = s.db.stats(d.Name, s.d.Now()); err != nil {
		return fail(err)
	}
	r, ok, err := s.db.channel(d.Name)
	if err != nil {
		return fail(err)
	}
	if !ok {
		return v
	}
	v.Address, v.HostOK, v.Trouble = r.address, r.hostOK, s.wrong[d.Name]
	if r.person.ID != "" {
		v.Person, v.PairedAt = &r.person, &r.pairedAt
	}
	c := s.conns[d.Name]
	if c != nil {
		v.Trouble = c.trouble
		if c.ch != nil {
			about := c.ch.About()
			v.Bot = &about
		}
	}
	switch {
	case c == nil:
		v.State = StateStore
	case r.person.ID == "":
		v.State = StateUnpaired
	case r.paused:
		v.State = StatePaused
	default:
		v.State = StateOn
	}
	if v.Levels, err = s.levels(d.Name); err != nil {
		return fail(err)
	}
	// The sources are asked only when there is something to compare.
	if rt := (rights{levels: v.Levels}); rt.anyOn() {
		v.Lowered = rt.lowered(s.snap())
	}
	sw, err := s.switches(d.Name)
	if err != nil {
		return fail(err)
	}
	for p, apps := range sw {
		v.Switches[p] = map[string]bool{}
		for a := range apps {
			v.Switches[p][a] = true
		}
	}
	return v
}

// Connect connects a bot by its token.
func (s *Service) Connect(ctx context.Context, channel, token, actor string) error {
	s.admin.Lock()
	defer s.admin.Unlock()
	drv, ok := s.driver(channel)
	if !ok {
		return ErrNoChannel
	}
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 256 || strings.ContainsFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return ErrBadToken
	}
	if st := s.d.Store(); !st.Ready {
		return ErrNoStore
	} else if st.Locked {
		return ErrStoreLocked
	}
	s.mu.Lock()
	_, err := s.connected(channel)
	s.mu.Unlock()
	if err == nil {
		return ErrConnected
	} else if !errors.Is(err, ErrNotConnected) {
		return err
	}
	ch, err := drv.Open(ctx, token, cursor{s.db, channel})
	if err != nil {
		return scrub(err, token)
	}
	if err := s.audit(AuditConnected, channel, actor, ""); err != nil {
		return err
	}
	if err := s.d.Secrets.Set(SecretID(channel), []byte(token), actor); err != nil {
		return scrub(err, token)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lookAtStore(); !s.storeOpen {
		return ErrStoreLocked // locked in this very moment
	}
	if err := s.db.addChannel(channel); err != nil {
		return errors.Join(err, s.d.Secrets.Remove(SecretID(channel), actor))
	}
	s.launch(drv, token, ch)
	return nil
}

// scrub makes sure an error does not hold the token.
func scrub(err error, token string) error {
	if token == "" || !strings.Contains(err.Error(), token) {
		return err
	}
	if errors.Is(err, ErrToken) {
		return ErrToken
	}
	return errors.New(strings.ReplaceAll(err.Error(), token, "[token]"))
}

// Pair makes a one-time link. The first private chat that opens it is paired.
func (s *Service) Pair(channel, actor string) (PairCode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.connected(channel)
	if err != nil {
		return PairCode{}, err
	}
	if r.person.ID != "" {
		return PairCode{}, ErrConnected // Disconnect first
	}
	c := s.conns[channel]
	if c == nil {
		return PairCode{}, ErrStoreLocked
	}
	if c.ch == nil {
		return PairCode{}, ErrUnreachable
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return PairCode{}, err
	}
	p := pairing{code: base64.RawURLEncoding.EncodeToString(raw), expires: s.d.Now().Add(pairFor)}
	s.codes[channel] = p
	return PairCode{Link: c.ch.PairLink(p.code), Expires: p.expires}, nil
}

// Test sends a test message.
func (s *Service) Test(ctx context.Context, channel string) error {
	s.mu.Lock()
	r, err := s.connected(channel)
	c := s.conns[channel]
	switch {
	case err != nil:
	case r.person.ID == "":
		err = ErrNotPaired
	case c == nil:
		err = ErrStoreLocked
	case c.ch == nil:
		err = ErrUnreachable
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	_, err = c.send(ctx, r, Message{Line: sayTest, Buttons: c.open(r.address, "/")}, may{paused: true})
	return err
}

// Pause stops everything at once. A pause that cannot be written to the audit
// log still counts: it only takes power away.
func (s *Service) Pause(channel, actor string) error {
	s.admin.Lock()
	defer s.admin.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.connected(channel)
	if err != nil {
		return err
	}
	if r.person.ID == "" {
		return ErrNotPaired
	}
	return s.pause(r, actor)
}

func (s *Service) pause(r channelRow, actor string) error {
	if r.paused {
		return nil
	}
	_ = s.audit(AuditPaused, r.name, actor, "")
	err := s.db.setPaused(r.name, true)
	if c := s.conns[r.name]; c != nil && c.hush != nil {
		c.hush()
	}
	return err
}

// Resume starts a paused channel again. What was sent in between is not used.
func (s *Service) Resume(channel, actor string) error {
	s.admin.Lock()
	defer s.admin.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.connected(channel)
	if err != nil || !r.paused {
		return err
	}
	if err := s.audit(AuditResumed, channel, actor, ""); err != nil {
		return err
	}
	if err := s.db.setPaused(channel, false); err != nil {
		return err
	}
	if c := s.conns[channel]; c != nil {
		c.again() // it clears the queue before it listens
	}
	return nil
}

// Disconnect forgets the bot, the person and what the projects may do.
func (s *Service) Disconnect(channel, actor string) error {
	s.admin.Lock()
	defer s.admin.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.connected(channel)
	if err != nil {
		return err
	}
	if err := s.audit(AuditDisconnected, channel, actor, ""); err != nil {
		return err
	}
	if err := s.db.forget(channel, s.d.Now()); err != nil {
		return err
	}
	delete(s.codes, channel)
	delete(s.wrong, channel)
	if c := s.conns[channel]; c != nil {
		s.drop(c)
		if c.ch != nil && r.person.ID != "" {
			s.bg(func(ctx context.Context) {
				ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				_, _ = c.send(ctx, r, Message{Line: sayBye}, may{ended: true}) // best try
			})
		}
	}
	if err := s.d.Secrets.Remove(SecretID(channel), actor); err != nil {
		if _, gone := s.d.Secrets.Get(SecretID(channel)); gone != nil && !s.d.Store().Locked {
			return nil // it was not there any more
		}
		return fmt.Errorf("the token is still in the encrypted store: %w", err)
	}
	return nil
}

// SetLevels sets what a channel may do for the projects named.
func (s *Service) SetLevels(channel string, levels map[string]Level, actor string) error {
	projects := s.d.Projects()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.connected(channel); err != nil {
		return err
	}
	s.forgetNow() // a new project of the same name starts with nothing
	have, err := s.levels(channel)
	if err != nil {
		return err
	}
	changed := map[string]Level{}
	for p, l := range levels {
		if !l.Valid() {
			return ErrBadLevel
		}
		if projectOf(projects, p) == nil {
			return ErrBadProject
		}
		if now, ok := have[p]; l != now && (ok || l != LevelOff) {
			changed[p] = l
		}
	}
	for p, l := range changed {
		if err := s.audit(AuditLevel, channel, actor, p+" "+string(l)); err != nil {
			return err
		}
	}
	return s.db.setLevels(channel, changed, s.d.Now())
}

func projectOf(all []Project, name string) *Project {
	for i := range all {
		if all[i].Name == name {
			return &all[i]
		}
	}
	return nil
}

// SetHostOK says whether answers may go to Host sessions.
func (s *Service) SetHostOK(channel string, on bool, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.connected(channel)
	if err != nil || r.hostOK == on {
		return err
	}
	if err := s.audit(AuditHost, channel, actor, onOff(on)); err != nil {
		return err
	}
	return s.db.setHostOK(channel, on)
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// SetSwitch says whether an app of a project may tell.
func (s *Service) SetSwitch(channel, project, app string, on bool, actor string) error {
	projects := s.d.Projects()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.connected(channel); err != nil {
		return err
	}
	p := projectOf(projects, project)
	if on && (p == nil || !slices.ContainsFunc(p.Apps, func(a App) bool { return a.Name == app })) {
		return ErrBadProject
	}
	s.forgetNow()
	sw, err := s.switches(channel)
	if err != nil {
		return err
	}
	if _, was := sw[project][app]; was == on {
		return nil
	}
	if err := s.audit(AuditSwitch, channel, actor, project+"/"+app+" "+onOff(on)); err != nil {
		return err
	}
	return s.db.setSwitch(channel, project, app, on, s.d.Now())
}

// SetAddress sets CuliBox's address for the links; "" takes it away.
func (s *Service) SetAddress(channel, address, actor string) error {
	address, err := cleanAddress(address)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.connected(channel)
	if err != nil || r.address == address {
		return err
	}
	if err := s.audit(AuditAddress, channel, actor, address); err != nil {
		return err
	}
	return s.db.setAddress(channel, address)
}

// cleanAddress keeps scheme and host.
func cleanAddress(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", ErrBadAddress
	}
	out := (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
	if len(out) > 200 || clean(out) != out {
		return "", ErrBadAddress
	}
	return out, nil
}

// SetAway sets after how many minutes without a touch the person is away.
func (s *Service) SetAway(minutes int) error {
	if minutes < 1 || minutes > 240 {
		return ErrBadAway
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.db.setSetting(awayKey, minutes); err != nil {
		return err
	}
	s.away = minutes
	return nil
}
