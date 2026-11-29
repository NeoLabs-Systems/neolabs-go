// Package landing sends signed-in visitors from a NeoLabs server's landing page
// (/) straight to the web app (/app/), and keeps a way back: /?home=1 serves the
// landing page as it is.
//
// The redirect is a plain same-site 302 to a fixed address. It carries no
// account data; the app only learns, from ?from=landing, that it may offer the
// way back.
package landing

import (
	"net/http"
	"strings"
	"time"
)

const (
	// AppURL is where a signed-in visitor of / goes.
	AppURL = "/app/?from=landing"
	// HomeParam set to "1" on / shows the landing page without the redirect.
	HomeParam = "home"
	// HomeCookie remembers HomeParam for a while, so links back to / inside the
	// landing site do not bounce into the app again.
	HomeCookie = "neolabs.home"
	// homeCookieAge is how long HomeCookie lasts.
	homeCookieAge = 30 * time.Minute
)

// RedirectSignedIn wraps the handler that serves the landing site. A GET or
// HEAD of exactly / from a visitor for whom signedIn reports true is redirected
// to AppURL; everything else, and every visitor who asked for the landing page
// with HomeParam, goes to next unchanged.
//
// signedIn must check that a live account session exists (the session is
// stored and its account still exists), not merely that a cookie is present. It
// runs only for requests of /.
func RedirectSignedIn(signedIn func(r *http.Request) bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			next.ServeHTTP(w, r)
			return
		}
		// The same address answers differently per visitor.
		w.Header().Add("Vary", "Cookie")
		if r.URL.Query().Get(HomeParam) == "1" {
			http.SetCookie(w, &http.Cookie{
				Name:     HomeCookie,
				Value:    "1",
				Path:     "/",
				MaxAge:   int(homeCookieAge / time.Second),
				HttpOnly: true,
				Secure:   secureRequest(r),
				SameSite: http.SameSiteLaxMode,
			})
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie(HomeCookie); err == nil && c.Value == "1" {
			next.ServeHTTP(w, r)
			return
		}
		if signedIn == nil || !signedIn(r) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, AppURL, http.StatusFound)
	})
}

// TokenCookie is for apps whose web client holds a bearer session token rather
// than a cookie session: the client hands its token to the server once (see
// Set), and RedirectSignedIn's check reads it back with Token and validates it
// like any bearer token.
//
// The cookie is HttpOnly and SameSite=Lax. It must be read only for the
// landing redirect: an API that went on accepting bearer tokens from the
// Authorization header alone gains no cross-site request risk from it.
type TokenCookie struct {
	// Name of the cookie, for example "neorouter.sid".
	Name string
}

// Set stores token in the cookie until expires.
func (c TokenCookie) Set(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     c.Name,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   max(int(time.Until(expires)/time.Second), 1),
		HttpOnly: true,
		Secure:   secureRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
}

// Clear removes the cookie.
func (c TokenCookie) Clear(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     c.Name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secureRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
}

// Token is the token the cookie carries, or "".
func (c TokenCookie) Token(r *http.Request) string {
	cookie, err := r.Cookie(c.Name)
	if err != nil {
		return ""
	}
	return cookie.Value
}

// secureRequest reports whether r arrived over HTTPS, directly or through a
// proxy that says so. A forged header only makes the cookie Secure, so it is
// never sent back over plain HTTP.
func secureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}
