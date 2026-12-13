package musiccheck

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

// OfficialMBHost is the public MusicBrainz web service. Its rule (one call a
// second) is kept for it only: a mirror or caching proxy of the owner's own
// sets its own pace.
const OfficialMBHost = "musicbrainz.org"

// NormalizeMBURL turns what the owner typed into a base URL for the web
// service. Empty means the official server (returned as ""). A bare name
// ("mb.example.lan") gets https://, and a name with no path gets /ws/2.
// Anything that could carry a secret or reach somewhere odd (a login in the
// address, a query, an address written as numbers) is refused; the error
// never repeats what was typed.
func NormalizeMBURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", errors.New("not a web address")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("must start with http:// or https://")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("must be a plain address without a login, query or #")
	}
	h := u.Hostname()
	if _, perr := netip.ParseAddr(h); perr == nil || strings.HasPrefix(u.Host, "[") {
		return "", errors.New("use a host name, not an IP address (HolyArrs only lets plugins reach names)")
	}
	p := strings.TrimRight(u.Path, "/")
	if p == "" {
		p = "/ws/2"
	}
	u.Path, u.RawPath = p, ""
	return u.String(), nil
}

// IsOfficialMB reports whether base (empty, or a URL) is musicbrainz.org.
func IsOfficialMB(base string) bool {
	if base == "" {
		return true
	}
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == OfficialMBHost || strings.HasSuffix(h, "."+OfficialMBHost)
}

// MBHostLabel names the server for logs: the host (and port), never the path.
func MBHostLabel(base string) string {
	if base == "" {
		return OfficialMBHost
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "invalid"
	}
	return u.Host
}
