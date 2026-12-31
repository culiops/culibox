// Package servers is this CuliBox's list of the person's other CuliBox machines:
// where each one is and the status key it gave (internal/web, server-status),
// which reads three counts there and opens nothing else. The page asks the other
// machines, never this process. The list is a plain file under the data root
// that only CuliBox writes; every change is audited before it is saved.
package servers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/culiops/culibox/internal/datacompat"
)

// FileName is the list, under the data root. It holds the keys in the clear (the
// page needs them), so it is 0600 and in no backup or bug report.
const FileName = "servers.json"

const (
	fileVersion = 1
	maxServers  = 10
	maxName     = 40
	maxHost     = 253
)

var (
	// ErrRefused: the address or the key is not one of a CuliBox link.
	ErrRefused = errors.New("not a server link")
	// ErrDuplicate: a server with that address or that key is in the list.
	ErrDuplicate = errors.New("that server is already in the list")
	// ErrCap: the list is full.
	ErrCap = errors.New("too many servers")
	// ErrNotFound: Remove or Rename found no server with that id.
	ErrNotFound = errors.New("no such server")
	// ErrCorrupt: servers.json exists but cannot be used. It is never rewritten.
	ErrCorrupt = errors.New("servers.json is damaged")
)

// newerError is a file from a newer CuliBox: ErrCorrupt for a caller that only
// asks "can I use it", with the datacompat message.
type newerError struct{ err error }

func (e newerError) Error() string        { return e.err.Error() }
func (e newerError) Unwrap() error        { return e.err }
func (e newerError) Is(target error) bool { return target == ErrCorrupt }

// Server is one other CuliBox.
type Server struct {
	ID    string    `json:"id"`
	URL   string    `json:"url"`             // origin only, lower case, no trailing slash
	Key   string    `json:"key"`             // its status key
	Name  string    `json:"name"`            // what it called itself when added
	Label string    `json:"label,omitempty"` // the person's own name for it, shown instead of the one it gives
	Color string    `json:"color"`           // #rrggbb or ""
	Added time.Time `json:"added"`
}

type fileFormat struct {
	Version int      `json:"version"`
	Servers []Server `json:"servers"`
}

var (
	hostRe  = regexp.MustCompile(`\A[a-z0-9]([a-z0-9._-]*[a-z0-9])?\z`)
	keyRe   = regexp.MustCompile(`\Acbs_[0-9a-zA-Z]{28}\z`)
	colorRe = regexp.MustCompile(`\A#[0-9a-fA-F]{6}\z`)
	cgnat   = netip.MustParsePrefix("100.64.0.0/10")
)

// CleanURL is the origin of raw the way a browser writes it, or ErrRefused. The
// key travels to that address and a click opens it, so only https is taken, or
// http to this machine or a private network (a tailnet included). There is no
// user name, path, query or fragment. static/serversmodel.js has the same rule.
func CleanURL(raw string) (string, error) {
	refuse := func(why string) (string, error) { return "", fmt.Errorf("%w: %s", ErrRefused, why) }
	if strings.ContainsAny(raw, "@?#\\%") {
		return refuse("the address has more than a host and a port")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return refuse("not an address")
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Opaque != "" {
		return refuse("not https or http")
	}
	if u.Path != "" && u.Path != "/" {
		return refuse("the address has a path")
	}
	host := strings.ToLower(u.Hostname())
	ip, ipErr := netip.ParseAddr(host)
	if ipErr == nil {
		if ip.Is4In6() || ip.IsUnspecified() {
			return refuse("not an address to open")
		}
		host = ip.String()
		if ip.Is6() {
			host = "[" + host + "]"
		}
	} else if len(host) > maxHost || !hostRe.MatchString(host) {
		return refuse("not a host name")
	}
	if u.Scheme == "http" && host != "localhost" && !(ipErr == nil && nearby(ip)) {
		return refuse("http is for this machine or a private network")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return refuse("not a port")
		}
		if (u.Scheme != "https" || n != 443) && (u.Scheme != "http" || n != 80) {
			host += ":" + strconv.Itoa(n)
		}
	}
	return u.Scheme + "://" + host, nil
}

func nearby(ip netip.Addr) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || cgnat.Contains(ip)
}

// cleanName is a name to show: one line without control or format characters
// (the ones that turn text around are among them), 40 characters at most.
func cleanName(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.C, r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, s))
	if r := []rune(s); len(r) > maxName {
		s = string(r[:maxName])
	}
	return s
}

func cleanColor(s string) string {
	if colorRe.MatchString(s) {
		return s
	}
	return ""
}

// Service is the audited list. Each call reads the file, so an edit by hand is
// seen without a restart; the page asks once per load.
type Service struct {
	dir   string
	audit func(action, url string) error
	now   func() time.Time
	mu    sync.Mutex
}

// NewService returns a Service over dataDir. audit is called with "added",
// "renamed" or "removed" and the address before each save, and its error stops the change;
// it never gets the key. audit and now may be nil.
func NewService(dataDir string, audit func(action, url string) error, now func() time.Time) *Service {
	if audit == nil {
		audit = func(string, string) error { return nil }
	}
	if now == nil {
		now = time.Now
	}
	return &Service{dir: dataDir, audit: audit, now: now}
}

// List is the servers in the order they were added.
func (s *Service) List() ([]Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return load(s.dir)
}

// Add puts a server at the end of the list. name and color are what that machine
// said, so they are cleaned, not refused.
func (s *Service) Add(rawURL, key, name, color string) (Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := load(s.dir)
	if err != nil {
		return Server{}, err
	}
	addr, err := CleanURL(rawURL)
	if err != nil {
		return Server{}, err
	}
	if !keyRe.MatchString(key) {
		return Server{}, fmt.Errorf("%w: the key has another shape", ErrRefused)
	}
	// One key is one machine, whatever the address in front of it.
	if slices.ContainsFunc(list, func(v Server) bool { return v.URL == addr || v.Key == key }) {
		return Server{}, ErrDuplicate
	}
	if len(list) >= maxServers {
		return Server{}, ErrCap
	}
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return Server{}, err
	}
	v := Server{ID: hex.EncodeToString(id), URL: addr, Key: key, Name: cleanName(name), Color: cleanColor(color), Added: s.now()}
	if err := s.audit("added", addr); err != nil {
		return Server{}, err
	}
	return v, save(s.dir, append(list, v))
}

// Remove takes the server with that id off the list. The key stays valid on the
// other machine until it is removed there.
func (s *Service) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := load(s.dir)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(v Server) bool { return v.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	if err := s.audit("removed", list[i].URL); err != nil {
		return err
	}
	return save(s.dir, slices.Delete(list, i, i+1))
}

// Rename sets the person's own name for the server with that id; "" goes back to
// the name that machine gives. Only this list changes.
func (s *Service) Rename(id, label string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := load(s.dir)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(v Server) bool { return v.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	label = cleanName(label)
	if label == list[i].Label {
		return nil
	}
	if err := s.audit("renamed", list[i].URL); err != nil {
		return err
	}
	list[i].Label = label
	return save(s.dir, list)
}

// load reads the list; a missing file is an empty one. A row this build would
// not have written makes the file damaged: the page sends the key to that
// address. An error never holds a key.
func load(dir string) ([]Server, error) {
	path := filepath.Join(dir, FileName)
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []Server{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(FileName)
	if errors.Is(err, fs.ErrNotExist) {
		return []Server{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	corrupt := func(why string) error { return fmt.Errorf("%w: %s: %s", ErrCorrupt, path, why) }
	// The version first: a newer CuliBox may have changed the other fields' types.
	var probe struct{ Version int }
	if json.Unmarshal(b, &probe) == nil && probe.Version > fileVersion {
		return nil, newerError{datacompat.Newer(path, fmt.Sprintf("version %d, this build understands %d", probe.Version, fileVersion))}
	}
	var ff fileFormat
	if err := json.Unmarshal(b, &ff); err != nil {
		return nil, corrupt(err.Error())
	}
	if ff.Version != fileVersion {
		return nil, corrupt(fmt.Sprintf("unknown version %d", ff.Version))
	}
	out := make([]Server, 0, len(ff.Servers))
	for i, v := range ff.Servers {
		if u, err := CleanURL(v.URL); err != nil || u != v.URL || v.ID == "" || !keyRe.MatchString(v.Key) {
			return nil, corrupt(fmt.Sprintf("server %d has no usable id, address or key", i+1))
		}
		if slices.ContainsFunc(out, func(o Server) bool { return o.ID == v.ID || o.URL == v.URL }) {
			return nil, corrupt(fmt.Sprintf("server %d is in the list twice", i+1))
		}
		v.Name, v.Label, v.Color = cleanName(v.Name), cleanName(v.Label), cleanColor(v.Color)
		out = append(out, v)
	}
	return out, nil
}

// save writes the list atomically, through os.Root with an O_EXCL temp file so a
// symlink planted in the data folder is never followed (as linktrust.Save).
func save(dir string, list []Server) error {
	b, err := json.Marshal(fileFormat{Version: fileVersion, Servers: list})
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tmp := fmt.Sprintf("%s.tmp.%d", FileName, os.Getpid())
	_ = root.Remove(tmp) // left by a write that crashed under this pid
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, FileName)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}
