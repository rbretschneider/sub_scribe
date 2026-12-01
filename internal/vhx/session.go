package vhx

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"sub_scribe/internal/cookies"
)

// Credentials is a VHX site login. The password is held only in memory and is
// never logged or persisted; what is persisted is the session cookie it earns.
type Credentials struct {
	Email    string
	Password string
}

// sessionCookieTTL is the expiry stamped onto persisted session cookies. VHX
// issues its session cookie without a client-visible expiry; persisting it with
// a generous one keeps it usable across restarts, and EnsureFresh re-logs-in
// whenever the site stops honoring it regardless of what the file claims.
const sessionCookieTTL = 60 * 24 * time.Hour

// loginPath, browsePath and logoutMarker are the fixed VHX site routes the
// session logic relies on: where to sign in, where to probe, and the hallmark
// of a signed-in page.
const (
	loginPath    = "/login"
	browsePath   = "/browse"
	logoutMarker = `"/logout"`
)

// authenticityTokenPattern extracts the CSRF token the login POST must echo.
// The login page carries one per form; the first belongs to the password form.
var authenticityTokenPattern = regexp.MustCompile(`name="authenticity_token" value="([^"]+)"`)

// Session owns the signed-in state for one VHX site: it logs in with the
// configured credentials when needed, keeps the session cookies in a jar, and
// mirrors them to a cookies.txt file for yt-dlp. It is safe for concurrent use
// by multiple download workers.
type Session struct {
	base       *url.URL
	creds      Credentials
	cookieFile string
	client     *http.Client

	mu sync.Mutex
}

// NewSession builds a session for the site at siteURL (scheme and host; any
// path is ignored), persisting cookies at cookieFile. A nil client uses a
// default with a sane timeout; any previously persisted cookies are loaded so
// a restart does not force a fresh login.
func NewSession(siteURL string, creds Credentials, cookieFile string, client *http.Client) (*Session, error) {
	base, err := url.Parse(siteURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("vhx: invalid site url %q", siteURL)
	}
	base.Path = ""
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	if client.Jar == nil {
		jar, err := cookiejar.New(nil)
		if err != nil {
			return nil, fmt.Errorf("vhx: creating cookie jar: %w", err)
		}
		client.Jar = jar
	}
	s := &Session{base: base, creds: creds, cookieFile: cookieFile, client: client}
	s.loadPersistedCookies()
	return s, nil
}

// CookieFile is the cookies.txt yt-dlp should be pointed at for this site.
func (s *Session) CookieFile() string {
	return s.cookieFile
}

// EnsureFresh makes sure the session is signed in, logging in again when the
// site no longer honors the stored cookies, and persists the result. It is the
// one method callers need before handing CookieFile to yt-dlp.
func (s *Session) EnsureFresh(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isSignedIn(ctx) {
		return nil
	}
	if err := s.login(ctx); err != nil {
		return err
	}
	if !s.isSignedIn(ctx) {
		return fmt.Errorf("vhx: login to %s did not produce a signed-in session; check the configured email and password", s.base.Host)
	}
	return s.persistCookies()
}

// FetchPage GETs a page on the site with the session's cookies and returns its
// body. It does not itself trigger a login; metadata pages render anonymously.
func (s *Session) FetchPage(ctx context.Context, pageURL string) (string, error) {
	return s.get(ctx, pageURL)
}

// isSignedIn probes the browse page for the signed-in hallmark (a logout link).
func (s *Session) isSignedIn(ctx context.Context) bool {
	body, err := s.get(ctx, s.base.String()+browsePath)
	return err == nil && strings.Contains(body, logoutMarker)
}

// login performs the VHX password sign-in: fetch the login page for its CSRF
// token, then POST the credential form. Success is judged by the caller's
// probe, not the POST's response, because VHX answers both outcomes with a
// redirect.
func (s *Session) login(ctx context.Context) error {
	loginURL := s.base.String() + loginPath
	page, err := s.get(ctx, loginURL)
	if err != nil {
		return fmt.Errorf("vhx: fetching login page: %w", err)
	}
	match := authenticityTokenPattern.FindStringSubmatch(page)
	if match == nil {
		return fmt.Errorf("vhx: login page at %s carries no authenticity token; the site's login flow may have changed", s.base.Host)
	}
	form := url.Values{
		"utf8":               {"✓"},
		"authenticity_token": {match[1]},
		"email":              {s.creds.Email},
		"password":           {s.creds.Password},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, loginURL, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("vhx: building login request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", requestUserAgent)
	req.Header.Set("Referer", loginURL)
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("vhx: posting login: %w", err)
	}
	defer resp.Body.Close()
	// Drain so the connection is reused; the body itself carries no verdict.
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// get fetches a URL with the session's client and returns the body.
func (s *Session) get(ctx context.Context, pageURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return "", fmt.Errorf("vhx: building request for %q: %w", pageURL, err)
	}
	req.Header.Set("User-Agent", requestUserAgent)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("vhx: %q answered status %d", pageURL, resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("vhx: reading %q: %w", pageURL, err)
	}
	return string(body), nil
}

// persistCookies mirrors the jar's cookies for the site into the cookies.txt
// file yt-dlp reads. The file carries session secrets, so it is written with
// owner-only permissions.
func (s *Session) persistCookies() error {
	if s.cookieFile == "" {
		return nil
	}
	jar := s.exportJar()
	var buf strings.Builder
	if err := cookies.Write(&buf, jar); err != nil {
		return fmt.Errorf("vhx: rendering cookie file: %w", err)
	}
	if err := os.WriteFile(s.cookieFile, []byte(buf.String()), 0o600); err != nil {
		return fmt.Errorf("vhx: writing cookie file: %w", err)
	}
	return nil
}

// exportJar converts the HTTP jar's cookies for the site into cookie-file rows.
// The jar does not expose each cookie's own expiry, so rows are stamped with
// sessionCookieTTL; see that constant for why this is safe.
func (s *Session) exportJar() cookies.Jar {
	var jar cookies.Jar
	expires := time.Now().Add(sessionCookieTTL).UTC()
	for _, cookie := range s.client.Jar.Cookies(s.base) {
		jar = append(jar, cookies.Cookie{
			Domain:  s.base.Hostname(),
			Path:    "/",
			Secure:  s.base.Scheme == "https",
			Expires: expires,
			Name:    cookie.Name,
			Value:   cookie.Value,
		})
	}
	return jar
}

// loadPersistedCookies seeds the jar from a previous run's cookie file, if one
// exists and parses. Failures are deliberately silent: the worst outcome is a
// fresh login, which EnsureFresh performs anyway.
func (s *Session) loadPersistedCookies() {
	if s.cookieFile == "" {
		return
	}
	file, err := os.Open(s.cookieFile)
	if err != nil {
		return
	}
	defer file.Close()
	jar, err := cookies.Parse(file)
	if err != nil {
		return
	}
	var httpCookies []*http.Cookie
	for _, cookie := range jar {
		if !cookie.IsSession() && cookie.Expires.Before(time.Now()) {
			continue
		}
		httpCookies = append(httpCookies, &http.Cookie{Name: cookie.Name, Value: cookie.Value})
	}
	s.client.Jar.SetCookies(s.base, httpCookies)
}
