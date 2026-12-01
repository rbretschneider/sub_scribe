package vhx

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSite is an httptest stand-in for a VHX site's login flow: /login serves
// a CSRF token, a correct POST earns a session cookie, and /browse shows a
// logout link only to a signed-in request.
type fakeSite struct {
	t          *testing.T
	csrfToken  string
	email      string
	password   string
	sessionID  string
	loginPosts int
}

const fakeLoginPage = `<form id="login-form-password" action="/login" method="post">
<input type="hidden" name="email" id="email" class="hidden-email-password" />
<input type="hidden" name="authenticity_token" value="%s" />
<input type="hidden" name="utf8" value="&#x2713;">
</form>`

func (f *fakeSite) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, fakeLoginPage, f.csrfToken)
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		f.loginPosts++
		if r.FormValue("authenticity_token") != f.csrfToken {
			http.Error(w, "bad csrf", http.StatusUnprocessableEntity)
			return
		}
		if r.FormValue("email") != f.email || r.FormValue("password") != f.password {
			// VHX answers a failed login with a redirect back, not an error status.
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "_session", Value: f.sessionID, Path: "/", HttpOnly: true})
		http.Redirect(w, r, "/browse", http.StatusFound)
	})
	mux.HandleFunc("GET /browse", func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie("_session"); err == nil && cookie.Value == f.sessionID {
			_, _ = fmt.Fprint(w, `<a href="/logout">Sign out</a>`)
			return
		}
		_, _ = fmt.Fprint(w, `<a href="/login">Sign in</a>`)
	})
	return mux
}

// newTestSession builds a Session against a fakeSite, returning both.
func newTestSession(t *testing.T, creds Credentials, cookieFile string) (*Session, *fakeSite) {
	t.Helper()
	site := &fakeSite{t: t, csrfToken: "csrf-123", email: "user@example.com", password: "hunter2", sessionID: "sess-abc"}
	server := httptest.NewServer(site.handler())
	t.Cleanup(server.Close)
	session, err := NewSession(server.URL, creds, cookieFile, server.Client())
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	return session, site
}

func TestEnsureFreshLogsInAndPersistsCookies(t *testing.T) {
	cookieFile := filepath.Join(t.TempDir(), "cookies.txt")
	session, site := newTestSession(t, Credentials{Email: "user@example.com", Password: "hunter2"}, cookieFile)

	if err := session.EnsureFresh(context.Background()); err != nil {
		t.Fatalf("EnsureFresh() error = %v", err)
	}
	if site.loginPosts != 1 {
		t.Errorf("login posts = %d, want 1", site.loginPosts)
	}

	content, err := os.ReadFile(cookieFile)
	if err != nil {
		t.Fatalf("reading persisted cookies: %v", err)
	}
	if !strings.Contains(string(content), "_session\tsess-abc") {
		t.Errorf("cookie file missing session cookie:\n%s", content)
	}
	if strings.Contains(string(content), "hunter2") {
		t.Error("cookie file must never contain the password")
	}
}

func TestEnsureFreshSkipsLoginWhileSessionHolds(t *testing.T) {
	session, site := newTestSession(t, Credentials{Email: "user@example.com", Password: "hunter2"}, filepath.Join(t.TempDir(), "cookies.txt"))

	for i := 0; i < 3; i++ {
		if err := session.EnsureFresh(context.Background()); err != nil {
			t.Fatalf("EnsureFresh() #%d error = %v", i+1, err)
		}
	}
	if site.loginPosts != 1 {
		t.Errorf("login posts = %d, want 1 (session should be reused)", site.loginPosts)
	}
}

func TestEnsureFreshFailsClearlyOnWrongPassword(t *testing.T) {
	session, _ := newTestSession(t, Credentials{Email: "user@example.com", Password: "wrong"}, filepath.Join(t.TempDir(), "cookies.txt"))

	err := session.EnsureFresh(context.Background())
	if err == nil {
		t.Fatal("expected error for wrong password, got nil")
	}
	if !strings.Contains(err.Error(), "email and password") {
		t.Errorf("error should point at credentials, got: %v", err)
	}
}

func TestNewSessionSeedsJarFromPersistedCookies(t *testing.T) {
	cookieFile := filepath.Join(t.TempDir(), "cookies.txt")
	first, site := newTestSession(t, Credentials{Email: "user@example.com", Password: "hunter2"}, cookieFile)
	if err := first.EnsureFresh(context.Background()); err != nil {
		t.Fatalf("EnsureFresh() error = %v", err)
	}

	// A second session (a restart) against the same site reuses the file.
	server := httptest.NewServer(site.handler())
	defer server.Close()
	second, err := NewSession(server.URL, Credentials{Email: "user@example.com", Password: "hunter2"}, cookieFile, server.Client())
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if err := second.EnsureFresh(context.Background()); err != nil {
		t.Fatalf("EnsureFresh() after restart error = %v", err)
	}
	if site.loginPosts != 1 {
		t.Errorf("login posts = %d, want 1 (restart should reuse persisted session)", site.loginPosts)
	}
}

func TestNewSessionRejectsInvalidURL(t *testing.T) {
	if _, err := NewSession("not a url", Credentials{}, "", nil); err == nil {
		t.Fatal("expected error for invalid site url, got nil")
	}
}
