package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"mangahub/internal/model/protocol"
)

const (
	udpRefresh = protocol.SubscriptionTTL / 3 // keeps the subscription alive and re-registers after a server restart
	udpAckWait = 2 * time.Second              // no ack by then: the server is down or the datagram was lost
)

// alerts is the Notifications screen. Its fields belong to the UI goroutine.
type alerts struct {
	list       *tview.List
	info       *tview.TextView
	feed       alertFeed // list renders feed.items
	historyErr string    // why the alert history could not be loaded or saved
	settingErr string    // why the on/off choice could not be saved
}

func alertLines(s savedAlert) (main, secondary string) {
	return tview.Escape(fmt.Sprintf("New chapter: %s - chapter %d", s.Title, s.Chapter)),
		s.At.Format("2006-01-02 15:04:05") + "  manga id " + tview.Escape(s.MangaID)
}

func (a *App) newAlertsPage() tview.Primitive {
	al := &a.alerts
	al.info = tview.NewTextView().SetDynamicColors(true)
	al.list = tview.NewList().SetSelectedBackgroundColor(accent)
	panel(al.list.Box, "Notifications (UDP, newest first)")
	al.list.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyRune && ev.Rune() == 's' {
			a.toggleSubscription()
			return nil
		}
		return ev
	})
	a.renderAlertsInfo()
	return tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(al.list, 0, 1, true).
		AddItem(al.info, 3, 0, false)
}

func (a *App) renderAlertsInfo() {
	on := "[red]off[-]"
	if a.udpWant.Load() {
		on = "[green]on[-]"
	}
	text := fmt.Sprintf(" New-chapter alerts: %s (UDP: %s). Press s to turn them on/off.\n"+
		" UDP is best-effort: alerts missed while off or unreachable are not resent.", on, tview.Escape(a.udpState))
	for _, e := range []string{a.alerts.historyErr, a.alerts.settingErr} {
		if e != "" {
			text += "\n [red]" + tview.Escape(e) + "[-]"
		}
	}
	a.alerts.info.SetText(text)
}

// toggleSubscription runs on the UI goroutine; watchChapters sends the datagram.
func (a *App) toggleSubscription() {
	a.udpWant.Store(!a.udpWant.Load())
	select {
	case a.udpKick <- struct{}{}:
	default: // a kick is already pending; it will read the latest udpWant
	}
	a.alerts.settingErr = ""
	if err := a.local.SaveAlertsOn(a.username, a.udpWant.Load()); err != nil {
		a.alerts.settingErr = err.Error()
	}
	a.renderAlertsInfo()
}

// loadAlertHistory replaces the Notifications list with user's saved alerts.
// It runs on the UI goroutine at sign-in, before any alert can arrive.
func (a *App) loadAlertHistory(user string) {
	al := &a.alerts
	saved, err := a.local.AlertHistory(user)
	al.historyErr = ""
	if err != nil {
		al.historyErr = err.Error()
	}
	al.feed.Load(saved)
	al.list.Clear()
	for _, s := range al.feed.items {
		main, secondary := alertLines(s)
		al.list.AddItem(main, secondary, 0, nil)
	}
}

func (a *App) showAlerts() {
	a.pages.SwitchToPage("alerts")
	a.alerts.feed.MarkRead()
	a.setHeader()
}

// addAlert shows a new_chapter event: in the list, as a header badge, and in
// My Library when the manga is there.
func (a *App) addAlert(ev protocol.NewChapter) {
	al := &a.alerts
	name, _ := a.pages.GetFrontPage()
	s := al.feed.Add(ev, time.Now(), name == "alerts")
	main, secondary := alertLines(s)
	al.list.InsertItem(0, main, secondary, 0, nil)
	for n := al.list.GetItemCount(); n > len(al.feed.items); n-- {
		al.list.RemoveItem(n - 1)
	}
	if err := a.local.SaveAlertHistory(a.username, al.feed.items); err != nil {
		al.historyErr = err.Error()
		a.renderAlertsInfo()
	}
	a.setHeader()
	if i := a.library.state.SetTotal(ev.MangaID, ev.Chapter); i >= 0 {
		a.drawRow(i)
	}
}

func (a *App) setUDPState(state string) {
	a.ui(func() {
		a.udpState = state
		a.renderStatus()
		a.renderAlertsInfo()
	})
}

// watchChapters owns the client's single UDP socket: it sends subscribe or
// unsubscribe from it and readDatagrams receives acks and new_chapter on it.
// It runs off the UI goroutine until ctx ends.
func (a *App) watchChapters(ctx context.Context, token string) {
	var d net.Dialer
	// A connected UDP socket only accepts datagrams from the server.
	conn, err := d.DialContext(ctx, "udp", a.udpAddr)
	if err != nil {
		a.setUDPState("unavailable (" + err.Error() + ")")
		return
	}
	defer conn.Close()
	var ackedAt atomic.Int64 // UnixNano of the last ack, set by readDatagrams
	go a.readDatagrams(conn, &ackedAt)

	// Go on Windows ignores ICMP "port unreachable" for UDP, so a missing ack
	// is the only portable sign that the server is down.
	var sentAt time.Time
	ackCheck := time.NewTimer(udpAckWait)
	defer ackCheck.Stop()
	send := func(typ string) {
		b, err := json.Marshal(protocol.UDPControl{Type: typ, Token: token})
		if err == nil {
			_, err = conn.Write(b)
		}
		if err != nil {
			a.setUDPState("send failed (" + err.Error() + ")")
		}
		sentAt = time.Now()
		ackCheck.Reset(udpAckWait)
	}
	syncWant := func() {
		if a.udpWant.Load() {
			send(protocol.TypeSubscribe)
		} else {
			send(protocol.TypeUnsubscribe)
		}
	}
	syncWant()
	ticker := time.NewTicker(udpRefresh)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if a.udpWant.Load() {
				send(protocol.TypeUnsubscribe) // best effort; the server's TTL covers a lost one
			}
			return
		case <-a.udpKick:
			syncWant()
		case <-ticker.C:
			if a.udpWant.Load() {
				send(protocol.TypeSubscribe)
			}
		case <-ackCheck.C:
			if ackedAt.Load() < sentAt.UnixNano() {
				a.setUDPState("no reply from server (retrying)")
			}
		}
	}
}

// readDatagrams handles one JSON object per datagram until conn is closed.
func (a *App) readDatagrams(conn net.Conn, ackedAt *atomic.Int64) {
	buf := make([]byte, 2*protocol.MaxDatagram)
	for {
		n, err := conn.Read(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			a.setUDPState("server unreachable (retrying)")
			time.Sleep(100 * time.Millisecond) // never spin if the OS keeps returning an error
			continue
		}
		var ctl protocol.UDPControl
		if json.Unmarshal(buf[:n], &ctl) != nil {
			continue // not JSON: ignore it
		}
		switch ctl.Type {
		case protocol.TypeSubscribed, protocol.TypeUnsubscribed, protocol.TypeError:
			ackedAt.Store(time.Now().UnixNano())
		}
		switch ctl.Type {
		case protocol.TypeSubscribed:
			a.setUDPState("subscribed")
		case protocol.TypeUnsubscribed:
			a.setUDPState("not subscribed")
		case protocol.TypeError:
			a.setUDPState("rejected (" + ctl.Error + ")")
		case protocol.TypeNewChapter:
			var ev protocol.NewChapter
			if json.Unmarshal(buf[:n], &ev) != nil {
				continue
			}
			a.ui(func() { a.addAlert(ev) })
		}
	}
}
