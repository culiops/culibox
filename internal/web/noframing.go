package web

import "net/http"

// noFraming says on every answer that no page may show it in a frame, CuliBox's
// own included: nothing in CuliBox frames one of its addresses (an agent's page
// is drawn from text, see pageview.js). Without it, a page on the same site (the
// cookie is SameSite=Lax, and a site ignores the port) could lay a signed-in
// CuliBox under something else and have the person click on it.
//
// Two headers, because a handler that sets a Content-Security-Policy of its own
// (the raw files, "sandbox") replaces the one set here: X-Frame-Options still
// holds there, as browsers leave it out only when a policy has frame-ancestors.
func noFraming(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}
