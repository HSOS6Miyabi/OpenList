package wps

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// nwafuCookieJar is a small RFC 6265-style cookie store used only by the
// headless NWAFU login. It keeps every cookie (including cookies that are
// scoped to individual WPS hosts) so the complete post-login cookie set can
// be captured into the single Cookie header the OpenList driver uses.
type nwafuCookieJar struct {
	mu      sync.Mutex
	order   []string
	cookies map[string]*nwafuStoredCookie
}

type nwafuStoredCookie struct {
	name     string
	value    string
	domain   string // lower-case, without leading dot
	hostOnly bool
	path     string
	secure   bool
	expires  time.Time // zero means session cookie
	seq      int
}

func newNWAFUCookieJar() *nwafuCookieJar {
	return &nwafuCookieJar{cookies: make(map[string]*nwafuStoredCookie)}
}

func nwafuCookieKey(domain, path, name string) string {
	return domain + "\x00" + path + "\x00" + name
}

func nwafuDefaultCookiePath(requestPath string) string {
	if requestPath == "" || requestPath[0] != '/' {
		return "/"
	}
	i := strings.LastIndex(requestPath, "/")
	if i <= 0 {
		return "/"
	}
	return requestPath[:i]
}

func nwafuDomainMatch(host, domain string) bool {
	host = strings.ToLower(host)
	domain = strings.ToLower(domain)
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func nwafuPathMatch(requestPath, cookiePath string) bool {
	if cookiePath == "" {
		cookiePath = "/"
	}
	if requestPath == "" {
		requestPath = "/"
	}
	if requestPath == cookiePath {
		return true
	}
	if !strings.HasPrefix(requestPath, cookiePath) {
		return false
	}
	if strings.HasSuffix(cookiePath, "/") {
		return true
	}
	return len(requestPath) > len(cookiePath) && requestPath[len(cookiePath)] == '/'
}

// SetCookies implements http.CookieJar.
func (j *nwafuCookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if u == nil {
		return
	}
	host := strings.ToLower(u.Hostname())
	now := nwafuNow()
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, c := range cookies {
		if c == nil || c.Name == "" {
			continue
		}
		domain := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		hostOnly := domain == ""
		if hostOnly {
			domain = host
		} else if !nwafuDomainMatch(host, domain) {
			// The response host is not allowed to set this domain cookie.
			continue
		}
		path := c.Path
		if path == "" || path[0] != '/' {
			path = nwafuDefaultCookiePath(u.Path)
		}
		key := nwafuCookieKey(domain, path, c.Name)
		deleteExpired := c.MaxAge < 0
		if c.MaxAge == 0 && c.Value == "" && !c.Expires.IsZero() && c.Expires.Before(now) {
			deleteExpired = true
		}
		if deleteExpired {
			j.removeLocked(key)
			continue
		}
		stored := &nwafuStoredCookie{
			name:     c.Name,
			value:    c.Value,
			domain:   domain,
			hostOnly: hostOnly,
			path:     path,
			secure:   c.Secure,
		}
		if c.MaxAge > 0 {
			stored.expires = now.Add(time.Duration(c.MaxAge) * time.Second)
		} else if !c.Expires.IsZero() {
			if c.Expires.Before(now) {
				j.removeLocked(key)
				continue
			}
			stored.expires = c.Expires
		}
		if existing, ok := j.cookies[key]; ok {
			stored.seq = existing.seq
			j.cookies[key] = stored
			continue
		}
		stored.seq = len(j.order)
		j.cookies[key] = stored
		j.order = append(j.order, key)
	}
}

func (j *nwafuCookieJar) removeLocked(key string) {
	if _, ok := j.cookies[key]; !ok {
		return
	}
	delete(j.cookies, key)
	for i, k := range j.order {
		if k == key {
			j.order = append(j.order[:i], j.order[i+1:]...)
			break
		}
	}
}

// Cookies implements http.CookieJar.
func (j *nwafuCookieJar) Cookies(u *url.URL) []*http.Cookie {
	if u == nil {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	requestPath := u.Path
	if requestPath == "" {
		requestPath = "/"
	}
	now := nwafuNow()
	j.mu.Lock()
	defer j.mu.Unlock()
	var matched []*nwafuStoredCookie
	for _, key := range j.order {
		c := j.cookies[key]
		if c == nil {
			continue
		}
		if !c.expires.IsZero() && !now.Before(c.expires) {
			continue
		}
		if c.hostOnly {
			if host != c.domain {
				continue
			}
		} else if !nwafuDomainMatch(host, c.domain) {
			continue
		}
		if !nwafuPathMatch(requestPath, c.path) {
			continue
		}
		if c.secure && u.Scheme != "https" {
			continue
		}
		matched = append(matched, c)
	}
	// Longer paths are more specific and must come first.
	sort.SliceStable(matched, func(a, b int) bool {
		if len(matched[a].path) != len(matched[b].path) {
			return len(matched[a].path) > len(matched[b].path)
		}
		return matched[a].seq < matched[b].seq
	})
	out := make([]*http.Cookie, 0, len(matched))
	for _, c := range matched {
		out = append(out, &http.Cookie{Name: c.name, Value: c.value, Path: c.path, Secure: c.secure})
	}
	return out
}

// set stores a cookie directly, as JavaScript on the WPS pages does for csrf.
func (j *nwafuCookieJar) set(c *http.Cookie, domain, path string) {
	if c == nil || c.Name == "" {
		return
	}
	if path == "" {
		path = "/"
	}
	domain = strings.ToLower(strings.TrimPrefix(domain, "."))
	key := nwafuCookieKey(domain, path, c.Name)
	j.mu.Lock()
	defer j.mu.Unlock()
	if existing, ok := j.cookies[key]; ok {
		existing.value = c.Value
		return
	}
	seq := len(j.order)
	j.cookies[key] = &nwafuStoredCookie{
		name:   c.Name,
		value:  c.Value,
		domain: domain,
		path:   path,
		seq:    seq,
	}
	j.order = append(j.order, key)
}

// all returns every live cookie in insertion order.
func (j *nwafuCookieJar) all() []*nwafuStoredCookie {
	now := nwafuNow()
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]*nwafuStoredCookie, 0, len(j.cookies))
	for _, key := range j.order {
		c := j.cookies[key]
		if c == nil {
			continue
		}
		if !c.expires.IsZero() && !now.Before(c.expires) {
			continue
		}
		out = append(out, c)
	}
	return out
}

type nwafuCookieCapture struct {
	Header string
	Names  []string
	Values map[string]string
}

// nwafuExcludedCookieDomain reports whether a cookie belongs to the campus
// CAS server rather than to WPS. CAS session cookies (CASTGC, route, ...)
// must never be copied into the WPS Cookie header.
func nwafuExcludedCookieDomain(domain string) bool {
	domain = strings.ToLower(strings.TrimPrefix(domain, "."))
	authHost := ""
	if u, err := url.Parse(nwafuAuthBaseURL); err == nil {
		authHost = strings.ToLower(u.Hostname())
	}
	if domain == "" {
		return false
	}
	if authHost != "" && (domain == authHost || strings.HasSuffix(domain, "."+authHost)) {
		return true
	}
	return domain == "nwafu.edu.cn" || strings.HasSuffix(domain, ".nwafu.edu.cn")
}

// captureWPS cookies builds the Cookie request header for WPS from the
// login jar. It removes duplicates by name, preferring cookies issued for the
// broader WPS domain (for example .wps.cn over a host-only cookie).
func (j *nwafuCookieJar) captureWPS() nwafuCookieCapture {
	all := j.all()
	filtered := make([]*nwafuStoredCookie, 0, len(all))
	for _, c := range all {
		if nwafuExcludedCookieDomain(c.domain) {
			continue
		}
		filtered = append(filtered, c)
	}
	// Broadest domain first (fewest labels), then most specific path, then name.
	sort.SliceStable(filtered, func(a, b int) bool {
		da := strings.Count(filtered[a].domain, ".")
		db := strings.Count(filtered[b].domain, ".")
		if da != db {
			return da < db
		}
		if filtered[a].hostOnly != filtered[b].hostOnly {
			return !filtered[a].hostOnly
		}
		if filtered[a].domain != filtered[b].domain {
			return filtered[a].domain < filtered[b].domain
		}
		if filtered[a].path != filtered[b].path {
			return len(filtered[a].path) > len(filtered[b].path)
		}
		return filtered[a].name < filtered[b].name
	})
	values := make(map[string]string, len(filtered))
	parts := make([]string, 0, len(filtered))
	names := make([]string, 0, len(filtered))
	for _, c := range filtered {
		if _, seen := values[c.name]; seen {
			continue
		}
		values[c.name] = c.value
		names = append(names, c.name)
		parts = append(parts, c.name+"="+c.value)
	}
	sort.Strings(names)
	return nwafuCookieCapture{
		Header: strings.Join(parts, "; "),
		Names:  names,
		Values: values,
	}
}
