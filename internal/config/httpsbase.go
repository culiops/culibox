package config

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// HTTPSBase parses an https URL into its host, its port (0 for 443) and the
// base URL to hand a program: scheme, host, optional port and path, no
// trailing slash. Credentials, a query and a fragment are refused.
func HTTPSBase(raw string) (host string, port int, base string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0, "", errors.New("required")
	}
	u, perr := url.Parse(raw)
	if perr != nil || u.Scheme != "https" || u.Hostname() == "" {
		return "", 0, "", errors.New("must be an https URL such as https://host.example.com")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return "", 0, "", errors.New("must not contain credentials, a query or a fragment")
	}
	host = strings.ToLower(u.Hostname())
	if p := u.Port(); p != "" {
		n, aerr := strconv.Atoi(p)
		if aerr != nil || n < 1 || n > 65535 {
			return "", 0, "", errors.New("invalid port")
		}
		if n != 443 {
			port = n
		}
	}
	base = "https://" + host
	if port != 0 {
		base += ":" + strconv.Itoa(port)
	}
	base += strings.TrimRight(u.EscapedPath(), "/")
	return host, port, base, nil
}
