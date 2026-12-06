package egress

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/hostmatch"
)

// Reasons a remote MCP server's url is out of a box's reach (MCPVerdict.Code).
const (
	MCPNotAllowed = "not_allowed" // the host is not on the allowlist
	MCPPort       = "port"        // the port is not one the proxy allows for the host
	MCPHTTP       = "http"        // a box connects over https only
	MCPLocal      = "local"       // an IP literal or a single label: not a public name
	MCPBadURL     = "bad_url"     // the url cannot name a host and port
)

// MCPVerdict says whether a box could reach one remote MCP url, and if not
// why. It carries a host and a port, never any part of the url's path, query
// or userinfo.
type MCPVerdict struct {
	Host      string // normalised host; MCPLocal: the url's host cleaned as deniedName does; "" for MCPBadURL
	Port      int    // the port a box would CONNECT to; 0 for MCPBadURL
	Code      string // "" = kept
	Allowable bool   // Code == MCPNotAllowed && HostAllowable(Host)
}

// MCPReach reports whether a box bound by bs would reach rawURL, the url of a
// remote MCP server. The host and port decision is the proxy's own (admit), so
// the answer cannot drift from what the proxy would do at CONNECT time. When
// several reasons apply, the first of: bad_url, http, local, port, not_allowed.
func MCPReach(bs config.Bindings, rawURL string) MCPVerdict {
	u, err := url.Parse(rawURL)
	if err != nil || u.Opaque != "" || u.Host == "" {
		return MCPVerdict{Code: MCPBadURL}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return MCPVerdict{Code: MCPBadURL}
	}
	port := 443
	portOK := true
	if s := u.Port(); s != "" {
		n, perr := strconv.Atoi(s)
		if perr != nil || n < 1 || n > 65535 || strconv.Itoa(n) != s {
			portOK = false
		} else {
			port = n
		}
	}
	name, normal := hostmatch.Normalize(u.Hostname())
	host := name
	if !normal {
		host = deniedName(u.Hostname(), "", false)
	}
	if scheme == "http" {
		v := MCPVerdict{Host: host, Port: port, Code: MCPHTTP}
		if !portOK {
			v.Port = 0
		}
		return v
	}
	if !portOK {
		return MCPVerdict{Code: MCPBadURL}
	}
	v := MCPVerdict{Host: host, Port: port}
	if !normal {
		v.Code = MCPLocal
		return v
	}
	switch policyFor(bs).admit(name, true, port) {
	case admitPort:
		v.Code = MCPPort
	case admitHost:
		v.Code = MCPNotAllowed
		v.Allowable = HostAllowable(name)
	}
	return v
}
