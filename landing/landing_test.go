package landing

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func landingPage() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("landing " + r.URL.Path))
	})
}

func serve(h http.Handler, method, target string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestRedirectSignedIn(t *testing.T) {
	session := &http.Cookie{Name: "app.sid", Value: "live"}
	calls := 0
	signedIn := func(r *http.Request) bool {
		calls++
		c, err := r.Cookie("app.sid")
		return err == nil && c.Value == "live"
	}
	h := RedirectSignedIn(signedIn, landingPage())

	t.Run("signed in visitor goes to the app", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := serve(h, method, "/", session)
			if w.Code != http.StatusFound || w.Header().Get("Location") != AppURL {
				t.Fatalf("%s: got %d %q", method, w.Code, w.Header().Get("Location"))
			}
			if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Vary") != "Cookie" {
				t.Fatalf("%s: cache headers %v", method, w.Header())
			}
		}
	})

	t.Run("signed out visitor sees the landing page", func(t *testing.T) {
		for _, cookies := range [][]*http.Cookie{nil, {{Name: "app.sid", Value: "ended"}}} {
			w := serve(h, http.MethodGet, "/", cookies...)
			if w.Code != http.StatusOK || w.Body.String() != "landing /" {
				t.Fatalf("got %d %q", w.Code, w.Body.String())
			}
			if len(w.Result().Cookies()) != 0 {
				t.Fatalf("set cookies %v", w.Result().Cookies())
			}
		}
	})

	t.Run("the way back stays on the landing page", func(t *testing.T) {
		w := serve(h, http.MethodGet, "/?home=1", session)
		if w.Code != http.StatusOK {
			t.Fatalf("got %d", w.Code)
		}
		var home *http.Cookie
		for _, c := range w.Result().Cookies() {
			if c.Name == HomeCookie {
				home = c
			}
		}
		if home == nil || home.Value != "1" || !home.HttpOnly || home.MaxAge <= 0 || home.Path != "/" {
			t.Fatalf("home cookie %+v", home)
		}
		// Later visits of / in the same browser keep the landing page.
		w = serve(h, http.MethodGet, "/", session, home)
		if w.Code != http.StatusOK || w.Body.String() != "landing /" {
			t.Fatalf("with home cookie: %d %q", w.Code, w.Body.String())
		}
	})

	t.Run("other paths and methods are untouched", func(t *testing.T) {
		before := calls
		for _, tc := range []struct{ method, target string }{
			{http.MethodGet, "/index.html"},
			{http.MethodGet, "/pricing"},
			{http.MethodGet, "/app/"},
			{http.MethodPost, "/"},
		} {
			w := serve(h, tc.method, tc.target, session)
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), "landing ") {
				t.Fatalf("%s %s: got %d", tc.method, tc.target, w.Code)
			}
		}
		if calls != before {
			t.Fatalf("session checked %d times for other requests", calls-before)
		}
	})

	t.Run("no check means nobody is signed in", func(t *testing.T) {
		w := serve(RedirectSignedIn(nil, landingPage()), http.MethodGet, "/", session)
		if w.Code != http.StatusOK {
			t.Fatalf("got %d", w.Code)
		}
	})
}

func TestTokenCookie(t *testing.T) {
	c := TokenCookie{Name: "app.sid"}
	r := httptest.NewRequest(http.MethodPut, "https://example.test/api/session/browser", nil)
	w := httptest.NewRecorder()
	c.Set(w, r, "nrs_token", time.Now().Add(time.Hour))
	set := w.Result().Cookies()
	if len(set) != 1 {
		t.Fatalf("cookies %v", set)
	}
	got := set[0]
	if got.Value != "nrs_token" || !got.HttpOnly || !got.Secure || got.SameSite != http.SameSiteLaxMode || got.Path != "/" || got.MaxAge <= 0 {
		t.Fatalf("cookie %+v", got)
	}

	read := httptest.NewRequest(http.MethodGet, "/", nil)
	if c.Token(read) != "" {
		t.Fatal("token without a cookie")
	}
	read.AddCookie(got)
	if c.Token(read) != "nrs_token" {
		t.Fatalf("token %q", c.Token(read))
	}

	w = httptest.NewRecorder()
	c.Clear(w, httptest.NewRequest(http.MethodDelete, "http://example.test/", nil))
	cleared := w.Result().Cookies()
	if len(cleared) != 1 || cleared[0].MaxAge >= 0 || cleared[0].Value != "" || cleared[0].Secure {
		t.Fatalf("cleared %+v", cleared)
	}
}
