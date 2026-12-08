package server

import (
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"

	"github.com/i5heu/MentisEterna/pkg/notetype/mastodon"
)

// handleMastodonOAuthCallback finishes the mastodon note's OAuth
// authorization-code login. The frontend opens the instance's authorize
// page in a NEW TAB, and that tab is what the instance redirects here (to
// the app origin + /oauth/mastodon/callback) with ?code=…&state=…; the
// browser carries the app's session cookie, so the route is protected like
// every other one. Success broadcasts notes.changed (reason
// oauth_completed) so the original tab refreshes itself over the live
// event stream — no polling — and renders a small dark completion page in
// this tab; failures render an error page the same way.
func (s *Server) handleMastodonOAuthCallback(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	errDesc := r.URL.Query().Get("error")

	var ferr error
	var noteID int64
	switch {
	case errDesc != "":
		ferr = fmt.Errorf("the instance refused the login: %s", errDesc)
	default:
		res, err := mastodon.CompleteOAuth(r.Context(), s.db.DB, code, state)
		noteID = res.NoteID // set whenever the state matched a note
		if err != nil {
			ferr = err
			break
		}
		// The original tab learns about the stored token through this
		// broadcast (notes.changed, reason oauth_completed) — no polling.
		s.notifyNotesChanged("oauth_completed", res.NoteID)
		s.serveOAuthDonePage(w, res.NoteID, res.Account)
		return
	}

	if ferr == nil {
		ferr = errors.New("unknown OAuth callback failure")
	}
	// A bad-state failure still gets a way back to the app.
	s.serveOAuthErrorPage(w, ferr, noteID)
}

// oauthPageStyle is the shared minimal dark page style (app theme tokens).
const oauthPageStyle = `<style>
body{background:#021219;color:#cbe8dc;font-family:ui-monospace,'JetBrains Mono',monospace;
display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0;padding:1rem}
.panel{background:#041019;border:1px solid #143c46;border-radius:4px;max-width:34rem;padding:2rem}
h1{font-size:1rem;text-transform:uppercase;letter-spacing:.08em;color:#3fe0cf;margin:0 0 1rem}
p{margin:0 0 1.5rem;line-height:1.5;word-break:break-word}
a{color:#3fe0cf}
</style>`

// serveOAuthDonePage renders the success page for the OAuth tab: it names
// the connected account, tells the user the tab can be closed, and links
// back to the note as a fallback.
func (s *Server) serveOAuthDonePage(w http.ResponseWriter, noteID int64, acct mastodon.Account) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	who := strings.TrimSpace(acct.Acct)
	if who == "" {
		who = acct.DisplayName
	}
	if who == "" {
		who = "your account"
	} else {
		who = "@" + strings.TrimPrefix(who, "@")
	}
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Mastodon login complete</title>
%s</head>
<body><div class="panel">
<h1>Mastodon login complete</h1>
<p>Logged in as %s — you can close this tab.</p>
<a href="/note/%d">Open the Mastodon note</a>
</div></body></html>`, oauthPageStyle, html.EscapeString(who), noteID)
}

// oauthErrorPage renders a minimal dark error page (app theme tokens) for a
// failed OAuth login. noteID links back to the mastodon note when known.
func (s *Server) serveOAuthErrorPage(w http.ResponseWriter, err error, noteID int64) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusBadRequest)
	back := "/"
	if noteID > 0 {
		back = fmt.Sprintf("/note/%d", noteID)
	}
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Mastodon login failed</title>
%s</head>
<body><div class="panel">
<h1>Mastodon login failed</h1>
<p>%s</p>
<a href="%s">&larr; Back to MentisEterna</a>
</div></body></html>`, oauthPageStyle, html.EscapeString(err.Error()), back)
}
