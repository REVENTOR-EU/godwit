package dav

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"
	"github.com/emersion/go-webdav/carddav"
	"golang.org/x/net/publicsuffix"
)

// Kind identifies whether a DAV operation targets CalDAV or CardDAV.
type Kind string

const (
	KindCalDAV  Kind = "caldav"
	KindCardDAV Kind = "carddav"
)

var (
	ErrInvalidURL      = errors.New("dav: invalid server URL")
	ErrScheme          = errors.New("dav: server URL must use https")
	ErrAuthFailed      = errors.New("dav: authentication failed (401)")
	ErrNotFound        = errors.New("dav: no CalDAV/CardDAV service discovered")
	ErrNoCollections   = errors.New("dav: no calendars or address books found")
	ErrUntrustedOrigin = errors.New("dav: redirect target outside trusted domain")
)

// AuthRequiredError is returned when a DAV endpoint was discovered, but
// authentication failed with HTTP 401 Unauthorized (e.g., 2FA / App Password required).
type AuthRequiredError struct {
	EndpointURL string
	Method      string
	Err         error
}

func (e *AuthRequiredError) Error() string {
	if e.EndpointURL != "" {
		return fmt.Sprintf("dav: authentication required at %s: %v", e.EndpointURL, e.Err)
	}
	return fmt.Sprintf("dav: authentication required: %v", e.Err)
}

func (e *AuthRequiredError) Unwrap() error {
	return ErrAuthFailed
}

// Credentials holds authentication details for a DAV server.
type Credentials struct {
	Username    string
	Password    string
	BearerToken string
}

// DNSResolver abstracts DNS SRV and TXT lookups for testability.
type DNSResolver interface {
	LookupSRV(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// DiscoverInput configures automatic CalDAV/CardDAV server discovery.
type DiscoverInput struct {
	Kind        Kind
	Email       string
	IMAPHost    string
	OverrideURL string
	Creds       Credentials
}

// DiscoveredCollection describes a calendar or address book found on the server.
type DiscoveredCollection struct {
	Href                string
	Name                string
	Description         string
	Color               string
	ReadOnly            bool
	SupportedComponents []string
}

// DiscoverResult holds the resolved DAV endpoint and enumerated collections.
type DiscoverResult struct {
	Kind          Kind
	EndpointURL   string
	PrincipalPath string
	HomeSetPath   string
	Collections   []DiscoveredCollection
	Method        string // "override", "srv", "well-known-imap", "well-known-domain", "sogo-fallback"
}

// Discoverer performs RFC 6764 cascading CalDAV/CardDAV discovery with Mailcow/SOGo support.
type Discoverer struct {
	Transport http.RoundTripper
	Resolver  DNSResolver
	Timeout   time.Duration
	// Scheme overrides the default "https" scheme (used only in local loopback tests).
	Scheme string
}

// NewDiscoverer creates a Discoverer with sensible defaults.
func NewDiscoverer(transport http.RoundTripper) *Discoverer {
	return &Discoverer{
		Transport: transport,
		Resolver:  net.DefaultResolver,
		Timeout:   20 * time.Second,
		Scheme:    "https",
	}
}

func (d *Discoverer) scheme() string {
	if d.Scheme != "" {
		return d.Scheme
	}
	return "https"
}

func (d *Discoverer) resolver() DNSResolver {
	if d.Resolver != nil {
		return d.Resolver
	}
	return net.DefaultResolver
}

func (d *Discoverer) timeout() time.Duration {
	if d.Timeout > 0 {
		return d.Timeout
	}
	return 20 * time.Second
}

// Discover executes the cascading RFC 6764 discovery chain:
//  1. User-supplied OverrideURL (if provided)
//  2. RFC 6764 DNS SRV (_caldavs._tcp.<domain> / _carddavs._tcp.<domain>) + TXT path=
//  3. RFC 6764 Well-Known URIs on IMAP host and email domain (following 301/302 redirects)
//  4. Mailcow / SOGo direct fallback (/SOGo/dav/<email>/)
//
// Then performs WebDAV PROPFIND to resolve current-user-principal, calendar/addressbook-home-set,
// and enumerates all collections.
func (d *Discoverer) Discover(ctx context.Context, in DiscoverInput) (*DiscoverResult, error) {
	if in.Kind != KindCalDAV && in.Kind != KindCardDAV {
		return nil, fmt.Errorf("dav: unsupported kind %q", in.Kind)
	}

	type candidate struct {
		rawURL string
		method string
	}

	var candidates []candidate
	seen := map[string]struct{}{}
	addCandidate := func(u, method string) {
		u = strings.TrimSpace(u)
		if u == "" {
			return
		}
		if _, ok := seen[u]; ok {
			return
		}
		seen[u] = struct{}{}
		candidates = append(candidates, candidate{rawURL: u, method: method})
	}

	wellKnown := "/.well-known/" + string(in.Kind)
	domain := emailDomain(in.Email)
	imapHost := normalizeHost(in.IMAPHost)

	if strings.TrimSpace(in.OverrideURL) != "" {
		u, err := NormalizeURL(in.OverrideURL)
		if err != nil {
			return nil, err
		}
		if u.Path == "" || u.Path == "/" {
			addCandidate(withPath(u, wellKnown).String(), "override")
		}
		addCandidate(u.String(), "override")
	} else {
		// Step 1: RFC 6764 DNS SRV + TXT lookup.
		if domain != "" {
			for _, u := range d.lookupSRV(ctx, in.Kind, domain) {
				addCandidate(u, "srv")
			}
		}

		// Step 2: RFC 6764 Well-Known URIs (IMAP host first, then email domain).
		if imapHost != "" {
			addCandidate(fmt.Sprintf("%s://%s%s", d.scheme(), imapHost, wellKnown), "well-known-imap")
		}
		if domain != "" && !strings.EqualFold(domain, stripPort(imapHost)) {
			addCandidate(fmt.Sprintf("%s://%s%s", d.scheme(), domain, wellKnown), "well-known-domain")
		}

		// Step 3: Mailcow / SOGo direct fallback.
		if email := strings.TrimSpace(in.Email); email != "" {
			sogoPath := "/SOGo/dav/" + url.PathEscape(email) + "/"
			if imapHost != "" {
				addCandidate(fmt.Sprintf("%s://%s%s", d.scheme(), imapHost, sogoPath), "sogo-fallback")
			}
			if domain != "" && !strings.EqualFold(domain, stripPort(imapHost)) {
				addCandidate(fmt.Sprintf("%s://%s%s", d.scheme(), domain, sogoPath), "sogo-fallback")
			}
		}
	}

	var firstAuthErr *AuthRequiredError
	var lastErr error

	for _, cand := range candidates {
		res, err := d.probeCandidate(ctx, in.Kind, cand.rawURL, cand.method, in.Creds)
		if err == nil {
			return res, nil
		}
		var authErr *AuthRequiredError
		if errors.As(err, &authErr) {
			if firstAuthErr == nil {
				firstAuthErr = authErr
			}
			// If an explicit override or well-known redirect hit 401, stop early
			// when override was given; otherwise try remaining candidates in case
			// a different host accepts the credentials, but preserve firstAuthErr.
			if cand.method == "override" {
				return nil, authErr
			}
			continue
		}
		lastErr = err
	}

	if firstAuthErr != nil {
		return nil, firstAuthErr
	}
	if lastErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotFound, lastErr)
	}
	return nil, ErrNotFound
}

func (d *Discoverer) lookupSRV(ctx context.Context, kind Kind, domain string) []string {
	service := "caldavs"
	if kind == KindCardDAV {
		service = "carddavs"
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	_, srvs, err := d.resolver().LookupSRV(lookupCtx, service, "tcp", domain)
	if err != nil || len(srvs) == 0 {
		return nil
	}

	txtPath := ""
	if txts, err := d.resolver().LookupTXT(lookupCtx, fmt.Sprintf("_%s._tcp.%s", service, domain)); err == nil {
		txtPath = parseSRVPathTXT(txts)
	}

	var out []string
	for _, srv := range srvs {
		target := strings.TrimSuffix(strings.TrimSpace(srv.Target), ".")
		if target == "" {
			continue
		}
		hostPort := target
		if srv.Port != 0 && srv.Port != 443 {
			hostPort = net.JoinHostPort(target, strconv.Itoa(int(srv.Port)))
		}
		if txtPath != "" {
			p := txtPath
			if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			out = append(out, fmt.Sprintf("%s://%s%s", d.scheme(), hostPort, p))
		} else {
			out = append(out, fmt.Sprintf("%s://%s/.well-known/%s", d.scheme(), hostPort, kind))
			out = append(out, fmt.Sprintf("%s://%s/", d.scheme(), hostPort))
		}
	}
	return out
}

func parseSRVPathTXT(records []string) string {
	for _, rec := range records {
		for _, part := range strings.Fields(rec) {
			if val, ok := strings.CutPrefix(part, "path="); ok && val != "" {
				return val
			}
		}
		if val, ok := strings.CutPrefix(strings.TrimSpace(rec), "path="); ok && val != "" {
			return val
		}
	}
	return ""
}

// probeCandidate resolves redirects on rawURL, then performs WebDAV PROPFIND
// for current-user-principal, calendar/addressbook-home-set, and collections.
func (d *Discoverer) probeCandidate(ctx context.Context, kind Kind, rawURL, method string, creds Credentials) (*DiscoverResult, error) {
	startURL, err := NormalizeURL(rawURL)
	if err != nil {
		return nil, err
	}

	resolvedURL, err := d.resolveRedirects(ctx, startURL, creds)
	if err != nil {
		if errors.Is(err, ErrAuthFailed) {
			var authErr *AuthRequiredError
			if errors.As(err, &authErr) {
				authErr.Method = method
				return nil, authErr
			}
			return nil, &AuthRequiredError{EndpointURL: startURL.String(), Method: method, Err: err}
		}
		return nil, err
	}

	httpClient := d.authHTTPClient(resolvedURL, creds)

	switch kind {
	case KindCalDAV:
		return d.discoverCalDAV(ctx, httpClient, resolvedURL, method)
	case KindCardDAV:
		return d.discoverCardDAV(ctx, httpClient, resolvedURL, method)
	default:
		return nil, fmt.Errorf("dav: unsupported kind %q", kind)
	}
}

func (d *Discoverer) discoverCalDAV(ctx context.Context, hc webdav.HTTPClient, resolvedURL *url.URL, method string) (*DiscoverResult, error) {
	client, err := caldav.NewClient(hc, resolvedURL.String())
	if err != nil {
		return nil, err
	}

	principal, err := client.FindCurrentUserPrincipal(ctx)
	if err != nil {
		if isAuthError(err) {
			return nil, &AuthRequiredError{EndpointURL: resolvedURL.String(), Method: method, Err: err}
		}
		// Some SOGo endpoints at /SOGo/dav/<email>/ act as the principal directly.
		principal = resolvedURL.Path
	}
	if principal == "" {
		principal = resolvedURL.Path
	}

	homeSet, err := client.FindCalendarHomeSet(ctx, principal)
	if err != nil {
		if isAuthError(err) {
			return nil, &AuthRequiredError{EndpointURL: resolvedURL.String(), Method: method, Err: err}
		}
		// Fallback: try resolvedURL.Path directly if principal lookup didn't yield a home-set.
		if principal != resolvedURL.Path {
			homeSet, err = client.FindCalendarHomeSet(ctx, resolvedURL.Path)
			if err != nil {
				if isAuthError(err) {
					return nil, &AuthRequiredError{EndpointURL: resolvedURL.String(), Method: method, Err: err}
				}
				return nil, err
			}
		} else {
			return nil, err
		}
	}

	cals, err := client.FindCalendars(ctx, homeSet)
	if err != nil {
		if isAuthError(err) {
			return nil, &AuthRequiredError{EndpointURL: resolvedURL.String(), Method: method, Err: err}
		}
		return nil, err
	}

	cols := make([]DiscoveredCollection, 0, len(cals))
	for _, c := range cals {
		// Include calendars that support VEVENT (or don't declare a restricted set).
		if len(c.SupportedComponentSet) > 0 && !slices.Contains(c.SupportedComponentSet, "VEVENT") {
			continue
		}
		cols = append(cols, DiscoveredCollection{
			Href:                c.Path,
			Name:                c.Name,
			Description:         c.Description,
			Color:               c.Color,
			ReadOnly:            c.ReadOnly,
			SupportedComponents: c.SupportedComponentSet,
		})
	}
	if len(cols) == 0 {
		return nil, ErrNoCollections
	}

	return &DiscoverResult{
		Kind:          KindCalDAV,
		EndpointURL:   resolvedURL.String(),
		PrincipalPath: principal,
		HomeSetPath:   homeSet,
		Collections:   cols,
		Method:        method,
	}, nil
}

func (d *Discoverer) discoverCardDAV(ctx context.Context, hc webdav.HTTPClient, resolvedURL *url.URL, method string) (*DiscoverResult, error) {
	client, err := carddav.NewClient(hc, resolvedURL.String())
	if err != nil {
		return nil, err
	}

	principal, err := client.FindCurrentUserPrincipal(ctx)
	if err != nil {
		if isAuthError(err) {
			return nil, &AuthRequiredError{EndpointURL: resolvedURL.String(), Method: method, Err: err}
		}
		principal = resolvedURL.Path
	}
	if principal == "" {
		principal = resolvedURL.Path
	}

	homeSet, err := client.FindAddressBookHomeSet(ctx, principal)
	if err != nil {
		if isAuthError(err) {
			return nil, &AuthRequiredError{EndpointURL: resolvedURL.String(), Method: method, Err: err}
		}
		if principal != resolvedURL.Path {
			homeSet, err = client.FindAddressBookHomeSet(ctx, resolvedURL.Path)
			if err != nil {
				if isAuthError(err) {
					return nil, &AuthRequiredError{EndpointURL: resolvedURL.String(), Method: method, Err: err}
				}
				return nil, err
			}
		} else {
			return nil, err
		}
	}

	books, err := client.FindAddressBooks(ctx, homeSet)
	if err != nil {
		if isAuthError(err) {
			return nil, &AuthRequiredError{EndpointURL: resolvedURL.String(), Method: method, Err: err}
		}
		return nil, err
	}

	cols := make([]DiscoveredCollection, 0, len(books))
	for _, b := range books {
		cols = append(cols, DiscoveredCollection{
			Href:        b.Path,
			Name:        b.Name,
			Description: b.Description,
		})
	}
	if len(cols) == 0 {
		return nil, ErrNoCollections
	}

	return &DiscoverResult{
		Kind:          KindCardDAV,
		EndpointURL:   resolvedURL.String(),
		PrincipalPath: principal,
		HomeSetPath:   homeSet,
		Collections:   cols,
		Method:        method,
	}, nil
}

// resolveRedirects follows HTTP 301/302/303/307/308 redirects on well-known or
// base URLs using PROPFIND Depth: 0 (standard RFC 6764) so Nginx/SOGo redirects
// like `/.well-known/caldav -> /SOGo/dav/` are resolved cleanly before creating
// the go-webdav client.
func (d *Discoverer) resolveRedirects(ctx context.Context, start *url.URL, creds Credentials) (*url.URL, error) {
	hc := &http.Client{
		Transport: d.Transport,
		Timeout:   d.timeout(),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	cur := start
	const propfindBody = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:current-user-principal/></d:prop></d:propfind>`

	for range 5 {
		req, err := http.NewRequestWithContext(ctx, "PROPFIND", cur.String(), strings.NewReader(propfindBody))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Depth", "0")
		req.Header.Set("Content-Type", "application/xml; charset=utf-8")
		if trustedRedirect(start, cur) {
			applyAuth(req, creds)
		}

		resp, err := hc.Do(req)
		if err != nil {
			return nil, err
		}
		resp.Body.Close()

		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
			http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			loc := resp.Header.Get("Location")
			if loc == "" {
				return nil, fmt.Errorf("dav: redirect without Location header at %s", cur)
			}
			next, err := cur.Parse(loc)
			if err != nil {
				return nil, err
			}
			if !trustedRedirect(start, next) {
				return nil, fmt.Errorf("%w: %s -> %s", ErrUntrustedOrigin, start.Host, next.Host)
			}
			cur = next
			continue
		case http.StatusUnauthorized:
			return nil, &AuthRequiredError{EndpointURL: cur.String(), Err: ErrAuthFailed}
		case http.StatusMultiStatus, http.StatusOK:
			return cur, nil
		default:
			return nil, fmt.Errorf("dav: PROPFIND %s returned HTTP %d", cur.String(), resp.StatusCode)
		}
	}
	return nil, fmt.Errorf("dav: too many redirects from %s", start.String())
}

// authHTTPClient returns a webdav.HTTPClient that injects Basic or Bearer credentials
// and follows same-domain redirects while preserving auth.
func (d *Discoverer) authHTTPClient(base *url.URL, creds Credentials) webdav.HTTPClient {
	hc := &http.Client{
		Transport: d.Transport,
		Timeout:   d.timeout(),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			if !trustedRedirect(base, req.URL) {
				return ErrUntrustedOrigin
			}
			applyAuth(req, creds)
			return nil
		},
	}
	return &authClient{hc: hc, creds: creds}
}

type authClient struct {
	hc    *http.Client
	creds Credentials
}

func (a *authClient) Do(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	applyAuth(clone, a.creds)
	resp, err := a.hc.Do(clone)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		return nil, ErrAuthFailed
	}
	return resp, nil
}

func applyAuth(req *http.Request, creds Credentials) {
	if creds.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+creds.BearerToken)
	} else if creds.Username != "" || creds.Password != "" {
		req.SetBasicAuth(creds.Username, creds.Password)
	}
}

func isAuthError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrAuthFailed) {
		return true
	}
	return strings.Contains(err.Error(), "401")
}

// NormalizeURL parses and validates a DAV server URL.
// Bare hostnames default to https://; http:// is permitted only on loopback.
func NormalizeURL(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, ErrInvalidURL
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, ErrInvalidURL
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return nil, ErrScheme
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u, nil
}

func trustedRedirect(origin, target *url.URL) bool {
	if !strings.EqualFold(origin.Scheme, target.Scheme) {
		// Allow http -> https upgrade, never https -> http downgrade.
		if !(strings.EqualFold(origin.Scheme, "http") && strings.EqualFold(target.Scheme, "https")) {
			return false
		}
	}
	oh := strings.ToLower(origin.Hostname())
	th := strings.ToLower(target.Hostname())
	if oh == th {
		return true
	}
	oe, err1 := publicsuffix.EffectiveTLDPlusOne(oh)
	te, err2 := publicsuffix.EffectiveTLDPlusOne(th)
	return err1 == nil && err2 == nil && strings.EqualFold(oe, te)
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func emailDomain(email string) string {
	_, domain, ok := strings.Cut(strings.TrimSpace(email), "@")
	if !ok {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(domain))
}

func normalizeHost(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	if strings.Contains(h, "://") {
		if u, err := url.Parse(h); err == nil && u.Host != "" {
			return u.Host
		}
	}
	return strings.TrimSuffix(h, "/")
}

func stripPort(hostPort string) string {
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		return h
	}
	return hostPort
}

func withPath(u *url.URL, p string) *url.URL {
	cp := *u
	cp.Path = p
	return &cp
}
