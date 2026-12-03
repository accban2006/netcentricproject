package client

import (
	"context"

	"github.com/rivo/tview"
)

// KeepSignIn makes sign-ins survive a restart of this client under the same slot
// name, until Ctrl+Q. Call before Run. An empty slot keeps nothing.
func (a *App) KeepSignIn(slot string) { a.sessionSlot = slot }

// resumeSignIn runs before the event loop starts. A saved token is used only
// after the server accepts it, so a server restarted with a new JWT secret
// shows the login page again.
func (a *App) resumeSignIn() {
	s, found, err := a.local.SignIn(a.sessionSlot)
	if err != nil {
		a.loginMsg.SetText("[red]" + tview.Escape(err.Error()))
		return
	}
	if !found {
		return
	}
	a.busy = true
	a.loginMsg.SetText("[yellow]Restoring session...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*httpTimeout)
		defer cancel()
		_, err := getLibrary(ctx, a.client, a.serverURL, s.Token)
		a.ui(func() {
			a.busy = false
			if err != nil {
				a.loginMsg.SetText("[red]Session not restored (" + tview.Escape(err.Error()) + "). Please sign in.")
				return
			}
			a.enterSession(s.Username, s.Token)
			a.loginMsg.SetText("[green]Session restored.")
		})
	}()
}
