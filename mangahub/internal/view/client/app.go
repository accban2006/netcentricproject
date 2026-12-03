// Package client is the MangaHub terminal client. It talks to the server only
// (HTTP, TCP, UDP and WebSocket), never to the catalog.
package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"mangahub/internal/model/protocol"
)

const (
	accent         = tcell.ColorTeal
	healthInterval = 5 * time.Second
	httpTimeout    = 3 * time.Second
)

const helpText = `MangaHub terminal client.

Global keys (work on every screen)
  F1      Help / Connection Status (this screen)
  F2      Manga Browser (Login screen while signed out)
  F3      My Library (after signing in)
  F4      Discussion: room chat (after signing in)
  F5      Notifications: new-chapter alerts (after signing in)
  Esc     Leave Help, Library, Chat or Alerts for the Manga Browser
  Ctrl+Q  Quit

Common keys
  Tab / Shift+Tab   Next / previous field, list or button
  Enter             Submit a field or press the focused button
  Up/Down           Move in a list; scroll a text panel
  PgUp/PgDn         Scroll a page; Home/End jump to the top/bottom
  Ctrl+U            Clear the focused text field
  Mouse             Click to focus or select; wheel scrolls lists and text;
                    click a footer label (F1 Help ... Ctrl+Q Quit) to press that key

Login / Register
  Tab / Shift+Tab   Move between Username, Password, Login and Register
  Enter             In a field: next field. On a button: sign in/register
  Usernames are 3-32 letters, digits or underscores; passwords 6-72 chars.

Manga Browser (F2)
  Search field:  part of a title, or a whole author name word, genre or
                 status (ongoing, completed).
                 Enter searches (empty = whole catalog);
                 Tab moves to the result list
  Result list:   Up/Down   preview the manga in the Details panel
                 Enter     reload the details from the catalog
                 a         add the selected manga to My Library
                 Tab or /  back to the search field

My Library (F3)
  List:    Up/Down selects a manga and shows its details
           Enter opens the Update Chapter form; Esc goes to the Browser
  Form:    Chapter  digits only, 0..total chapters
           Status   Enter opens the list, Up/Down picks, Enter confirms
           Save     Enter saves the progress
           Tab / Shift+Tab move between fields; Esc returns to the list
  Other signed-in sessions of the same account receive the change over
  TCP and update at once.

Discussion (F4)
  Message field:  type text, Enter sends it to everyone in the room
  Room field:     type a room name (a-z, 0-9, -, _), Enter leaves the
                  current room and joins that one
  Tab             switch between Message and Room
  Mouse wheel     scroll the chat log
  After sign-in the client joins room "general" over WebSocket.

Notifications (F5)
  Up/Down  move through the alerts (newest first)
  s        turn new-chapter alerts off or on (UDP unsubscribe/subscribe)
  A release shows up in the list, as a badge in the header and as the new
  chapter count in My Library. UDP is best-effort: alerts are not resent.

Help (F1)
  Up/Down, PgUp/PgDn, Home/End scroll this page; Esc leaves it.

Status bar
  HTTP     server REST API at %s
  Catalog  catalog gRPC service, as reported by the server
  TCP      progress sync session at %s (reconnects with backoff)
  UDP      new-chapter alerts from %s (renewed every %v)
  WS       chat at %s (reconnects with backoff)`

// App fields below the client are owned by the tview event loop goroutine;
// network goroutines change them only through ui.
type App struct {
	app       *tview.Application
	pages     *tview.Pages
	header    *tview.TextView
	status    *tview.TextView
	help      *tview.TextView // Connection Status / Help page
	helpBody  string          // static part of the help page
	client    *http.Client
	serverURL string
	tcpAddr   string
	udpAddr   string
	wsURL     string
	ctx       context.Context // ends when quitting starts; stops background loops
	stop      context.CancelFunc
	uiMu      sync.RWMutex  // held shared by each ui call; quit takes it to wait for them
	loopDone  chan struct{} // closed when the tview event loop has returned
	quitOnce  sync.Once

	loginForm *tview.Form
	loginMsg  *tview.TextView
	busy      bool   // an auth request is in flight
	token     string // JWT of the signed-in user; empty when signed out
	username  string
	sessionID string // TCP session ID from the auth ack; empty while disconnected
	// sessionSlot names the saved sign-in (one per ttyd tab URL); empty saves nothing.
	sessionSlot string
	headerNote  string // warning shown after the user name
	quitErr     error  // returned by Run; set before quit by Ctrl+Q

	netStatus string // HTTP and catalog part of the status bar
	tcpState  string
	udpState  string
	wsState   string

	// udpWant is the subscription the user asked for; watchChapters reads it
	// when kicked through udpKick, so they are safe across goroutines.
	udpWant atomic.Bool
	udpKick chan struct{}
	local   localState // sign-in, alerts on/off and alert history kept on disk
	// chatOut carries messages from the UI goroutine to the WebSocket session goroutine.
	chatOut chan protocol.ChatMessage

	browse  browser
	library library
	alerts  alerts
	chat    chat
}

func New(serverURL, tcpAddr, udpAddr string) *App {
	a := &App{
		app:       tview.NewApplication().EnableMouse(true),
		pages:     tview.NewPages(),
		client:    &http.Client{Timeout: httpTimeout},
		serverURL: serverURL,
		tcpAddr:   tcpAddr,
		udpAddr:   udpAddr,
		wsURL:     "ws" + strings.TrimPrefix(serverURL, "http") + "/ws", // http->ws, https->wss
		netStatus: statusLine("connecting...", "unknown"),
		tcpState:  "off", // short until sign-in so the bar fits 80 columns
		udpState:  "off",
		wsState:   "off",
		chatOut:   make(chan protocol.ChatMessage, 32),
		udpKick:   make(chan struct{}, 1),
		loopDone:  make(chan struct{}),
		local:     localState{root: os.UserConfigDir},
	}
	a.udpWant.Store(true)
	a.ctx, a.stop = context.WithCancel(context.Background())

	a.header = tview.NewTextView().SetDynamicColors(true)
	a.header.SetTextColor(accent)
	a.setHeader()

	a.help = tview.NewTextView().SetDynamicColors(true)
	a.helpBody = tview.Escape(fmt.Sprintf(helpText, serverURL, tcpAddr, udpAddr, udpRefresh, a.wsURL))
	panel(a.help.Box, "Connection Status / Help (Up/Down scrolls)")
	a.pages.AddPage("login", a.newLoginPage(), true, true)
	a.pages.AddPage("browse", a.newBrowsePage(), true, false)
	a.pages.AddPage("library", a.newLibraryPage(), true, false)
	a.pages.AddPage("alerts", a.newAlertsPage(), true, false)
	a.pages.AddPage("chat", a.newChatPage(), true, false)
	a.pages.AddPage("help", a.help, true, false)

	a.status = tview.NewTextView()
	a.renderStatus()
	labels := make([]string, len(footerKeys))
	for i, fk := range footerKeys {
		labels[i] = fk.label
	}
	footer := tview.NewTextView().SetText(strings.Join(labels, footerGap))
	footer.SetTextColor(accent)

	root := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.header, 1, 0, false).
		AddItem(a.pages, 0, 1, true).
		AddItem(a.status, 2, 0, false).
		AddItem(footer, 1, 0, false)

	keys := func(ev *tcell.EventKey) *tcell.EventKey {
		switch ev.Key() {
		case tcell.KeyCtrlQ:
			// Only an explicit quit signs out; a closed or reloaded tab keeps the saved sign-in.
			a.quitErr = a.local.ForgetSignIn(a.sessionSlot)
			go a.quit() // quit waits for the event loop, so it cannot run on it
			return nil
		case tcell.KeyF1:
			a.pages.SwitchToPage("help")
			return nil
		case tcell.KeyF2:
			a.pages.SwitchToPage(a.homePage())
			return nil
		case tcell.KeyF3:
			if a.token != "" {
				a.pages.SwitchToPage("library")
				a.loadLibrary()
			}
			return nil
		case tcell.KeyF4:
			if a.token != "" {
				a.showChat()
			}
			return nil
		case tcell.KeyF5:
			if a.token != "" {
				a.showAlerts()
			}
			return nil
		case tcell.KeyEscape:
			if name, _ := a.pages.GetFrontPage(); name == "help" || name == "alerts" || name == "chat" || name == "library" && !a.library.form.HasFocus() {
				a.pages.SwitchToPage(a.homePage())
				return nil
			}
		}
		return ev
	}
	a.app.SetRoot(root, true).SetInputCapture(keys)
	// A click on a footer label acts like pressing its key. Every mouse event
	// on the footer is swallowed so a click never moves focus onto it.
	footer.SetMouseCapture(func(action tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		if !footer.InRect(ev.Position()) {
			return action, ev
		}
		// tview reports a second click within 500ms as a double click, e.g. F1 then F3 quickly.
		if action == tview.MouseLeftClick || action == tview.MouseLeftDoubleClick {
			x, _ := ev.Position()
			fx, _, _, _ := footer.GetInnerRect()
			if k, ok := footerKeyAt(x - fx); ok {
				keys(tcell.NewEventKey(k, 0, tcell.ModNone))
			}
		}
		return tview.MouseConsumed, nil
	})
	return a
}

const footerGap = "  "

// footerKeys are the footer labels in display order and the key each stands for.
var footerKeys = []struct {
	label string
	key   tcell.Key
}{
	{"F1 Help", tcell.KeyF1}, {"F2 Browse", tcell.KeyF2}, {"F3 Library", tcell.KeyF3},
	{"F4 Chat", tcell.KeyF4}, {"F5 Alerts", tcell.KeyF5}, {"Esc Back", tcell.KeyEscape},
	{"Ctrl+Q Quit", tcell.KeyCtrlQ},
}

// footerKeyAt returns the key whose footer label covers column col (0 = first
// footer column). Clicks on the gaps between labels match nothing.
func footerKeyAt(col int) (tcell.Key, bool) {
	start := 0
	for _, fk := range footerKeys {
		end := start + len(fk.label)
		if col >= start && col < end {
			return fk.key, true
		}
		start = end + len(footerGap)
	}
	return 0, false
}

func panel(b *tview.Box, title string) {
	b.SetBorder(true).SetTitle(" " + title + " ").SetBorderColor(accent).SetTitleColor(accent)
}

func (a *App) setHeader() {
	who := "not signed in"
	if a.username != "" {
		who = "signed in as " + a.username + a.headerNote
	}
	badge := ""
	if f := a.alerts.feed; f.unread > 0 {
		badge = fmt.Sprintf("  |  [black:yellow] %d new alert(s) [-:-] %s (F5)", f.unread, tview.Escape(f.last))
	}
	a.header.SetText("[::b]MangaHub[::-]  |  " + tview.Escape(who) + badge)
}

// homePage is where Esc returns to: Login until signed in.
func (a *App) homePage() string {
	if a.token == "" {
		return "login"
	}
	return "browse"
}

func (a *App) newLoginPage() tview.Primitive {
	a.loginMsg = tview.NewTextView().SetDynamicColors(true).
		SetText("Enter your username and password.")
	a.loginForm = tview.NewForm().
		AddInputField("Username", "", 32, nil, nil).
		AddPasswordField("Password", "", 32, '*', nil).
		AddButton("Login", func() { a.submitAuth(false) }).
		AddButton("Register", func() { a.submitAuth(true) })
	a.loginForm.SetButtonBackgroundColor(accent).SetFieldBackgroundColor(tcell.ColorDarkSlateGray)

	box := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.loginForm, 7, 0, true).
		AddItem(a.loginMsg, 2, 0, false)
	panel(box.Box, "Login / Register")
	// Center a fixed-size box on screen.
	return tview.NewFlex().
		AddItem(nil, 0, 1, false).
		AddItem(tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(nil, 0, 1, false).
			AddItem(box, 11, 0, true).
			AddItem(nil, 0, 1, false), 50, 0, true).
		AddItem(nil, 0, 1, false)
}

// submitAuth runs on the UI goroutine; the HTTP calls run in a goroutine.
func (a *App) submitAuth(register bool) {
	if a.busy {
		return
	}
	user := a.loginForm.GetFormItemByLabel("Username").(*tview.InputField).GetText()
	pass := a.loginForm.GetFormItemByLabel("Password").(*tview.InputField).GetText()
	a.busy = true
	if register {
		a.loginMsg.SetText("[yellow]Creating account...")
	} else {
		a.loginMsg.SetText("[yellow]Signing in...")
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*httpTimeout)
		defer cancel()
		token, err := authenticate(ctx, a.client, a.serverURL, user, pass, register)
		a.ui(func() {
			a.busy = false
			if err != nil {
				a.loginMsg.SetText("[red]" + tview.Escape(err.Error()))
				return
			}
			if err := a.local.SaveSignIn(a.sessionSlot, savedSignIn{user, token}); err != nil {
				a.headerNote = " (not kept on reload: " + err.Error() + ")"
			}
			a.enterSession(user, token)
			a.loginForm.GetFormItemByLabel("Password").(*tview.InputField).SetText("")
			a.loginMsg.SetText("[green]Signed in.")
		})
	}()
}

// enterSession runs on the UI goroutine once token is known to be good.
func (a *App) enterSession(user, token string) {
	a.token, a.username = token, user
	a.setHeader()
	a.pages.SwitchToPage(a.homePage())
	a.search("")
	a.loadLibrary()
	a.tcpState = "connecting..."
	a.udpWant.Store(a.local.AlertsOn(user))
	a.loadAlertHistory(user)
	a.udpState = "subscribing..."
	a.wsState = "connecting..."
	a.renderStatus()
	a.renderAlertsInfo()
	go a.syncProgress(a.ctx, token)
	go a.watchChapters(a.ctx, token)
	go a.chatLoop(a.ctx, token)
}

// ui runs f on the event loop and redraws; only background goroutines call
// it. tview's QueueUpdate waits forever once the loop has stopped, so ui does
// nothing after quit has started and stops waiting when the loop is gone.
func (a *App) ui(f func()) {
	a.uiMu.RLock()
	defer a.uiMu.RUnlock()
	if a.ctx.Err() != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		a.app.QueueUpdateDraw(f)
		close(done)
	}()
	select {
	case <-done:
	case <-a.loopDone:
		// shortcut: the loop stopped without quit (tview stops itself on a terminal error), so f never runs and the goroutine above stays blocked; the process exits right after Run anyway.
	}
}

// quit ends background work while the event loop still serves pending ui
// calls, then stops the loop, so no goroutine is left blocked on it.
func (a *App) quit() {
	a.quitOnce.Do(func() {
		a.stop()
		a.uiMu.Lock() // returns once every in-flight ui call has run; later ones see ctx done
		a.app.Stop()
		a.uiMu.Unlock()
	})
}

// Run blocks until the user quits. The health poller, TCP sync, UDP alerts and chat stop with it.
func (a *App) Run() error {
	defer a.stop()
	go a.pollHealth(a.ctx)
	a.resumeSignIn()
	err := a.app.Run()
	close(a.loopDone)
	if err != nil {
		return err
	}
	return a.quitErr
}

// pollHealth runs off the UI goroutine and touches widgets only via ui.
func (a *App) pollHealth(ctx context.Context) {
	ticker := time.NewTicker(healthInterval)
	defer ticker.Stop()
	for {
		line := fetchStatus(ctx, a.client, a.serverURL)
		if ctx.Err() != nil {
			return
		}
		a.ui(func() {
			a.netStatus = line
			a.renderStatus()
		})
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// fetchStatus calls GET /api/health and renders the HTTP and catalog part of the status bar.
func fetchStatus(ctx context.Context, client *http.Client, serverURL string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, serverURL+"/api/health", nil)
	if err != nil {
		return statusLine("bad URL", "unknown")
	}
	resp, err := client.Do(req)
	if err != nil {
		return statusLine("disconnected", "unknown")
	}
	defer resp.Body.Close()
	var body struct {
		Catalog string `json:"catalog"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&body) != nil {
		return statusLine(fmt.Sprintf("error (%d)", resp.StatusCode), "unknown")
	}
	return statusLine("connected", body.Catalog)
}

// statusSep is two spaces, not " | ", to keep status rows short.
const statusSep = "  "

func statusLine(httpState, catalogState string) string {
	return "HTTP: " + httpState + statusSep + "Catalog: " + catalogState
}

// renderStatus redraws the status bar and the live block of the F1 page.
func (a *App) renderStatus() {
	line := strings.Join([]string{a.netStatus, "TCP: " + a.tcpState, "UDP: " + a.udpState, "WS: " + a.wsState}, statusSep)
	// The bar drops the "(reason)" part so its two rows fit 80 columns in every state; F1 shows it in full.
	short := func(s string) string { s, _, _ = strings.Cut(s, " ("); return s }
	a.status.SetText(" " + a.netStatus + "\n " +
		strings.Join([]string{"TCP: " + short(a.tcpState), "UDP: " + short(a.udpState), "WS: " + short(a.wsState)}, statusSep))
	a.help.SetText("[::b]Connection status (live)[::-]\n  " +
		tview.Escape(strings.ReplaceAll(line, statusSep, "\n  ")) + "\n\n" + a.helpBody)
}
