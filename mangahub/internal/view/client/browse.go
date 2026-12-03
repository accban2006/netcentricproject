package client

import (
	"context"
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"mangahub/internal/model/protocol"
)

// browser is the Manga Browser screen: search field, result list and a
// details panel beside it. Its fields belong to the UI goroutine.
type browser struct {
	input     *tview.InputField
	list      *tview.List
	details   *tview.TextView
	msg       *tview.TextView
	results   []protocol.Manga
	searchSeq int // drops search replies that a newer search superseded
}

func (a *App) newBrowsePage() tview.Primitive {
	b := &a.browse
	b.input = tview.NewInputField().SetLabel("Search: ").
		SetFieldBackgroundColor(tcell.ColorDarkSlateGray)
	panel(b.input.Box, "Search (Enter to search, Tab to results)")
	b.list = tview.NewList().SetSelectedBackgroundColor(accent)
	panel(b.list.Box, "Manga")
	b.details = tview.NewTextView().SetDynamicColors(true).SetWordWrap(true)
	panel(b.details.Box, "Details")
	b.msg = tview.NewTextView().SetDynamicColors(true)

	b.input.SetDoneFunc(func(key tcell.Key) {
		switch key {
		case tcell.KeyEnter:
			a.search(b.input.GetText())
		case tcell.KeyTab, tcell.KeyBacktab:
			a.app.SetFocus(b.list)
		}
	})
	b.list.SetChangedFunc(func(i int, _, _ string, _ rune) {
		if i >= 0 && i < len(b.results) {
			b.details.SetText(detailsText(b.results[i]))
		}
	})
	// Enter re-reads the record through GET /api/manga/:id (gRPC GetManga).
	b.list.SetSelectedFunc(func(i int, _, _ string, _ rune) {
		if i >= 0 && i < len(b.results) {
			a.loadDetails(b.results[i].ID)
		}
	})
	b.list.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyTab || ev.Key() == tcell.KeyBacktab || ev.Rune() == '/' {
			a.app.SetFocus(b.input)
			return nil
		}
		if ev.Rune() == 'a' {
			a.addSelected()
			return nil
		}
		return ev
	})

	body := tview.NewFlex().
		AddItem(b.list, 0, 2, false).
		AddItem(b.details, 0, 3, false)
	return tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(b.input, 3, 0, true).
		AddItem(body, 0, 1, false).
		AddItem(b.msg, 1, 0, false)
}

func detailsText(m protocol.Manga) string {
	return fmt.Sprintf("[::b]%s[::-]\n\nAuthor:    %s\nGenres:    %s\nStatus:    %s\nChapters:  %d\n\n%s",
		tview.Escape(m.Title), tview.Escape(m.Author), tview.Escape(strings.Join(m.Genres, ", ")),
		tview.Escape(m.Status), m.TotalChapters, tview.Escape(m.Description))
}

// search runs on the UI goroutine; the HTTP call runs in a goroutine.
func (a *App) search(query string) {
	b := &a.browse
	b.searchSeq++
	seq := b.searchSeq
	b.msg.SetText("[yellow]Searching...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), httpTimeout)
		defer cancel()
		items, err := searchManga(ctx, a.client, a.serverURL, query)
		a.ui(func() {
			if seq != b.searchSeq {
				return
			}
			b.results = nil
			b.list.Clear()
			b.details.SetText("")
			if err != nil {
				b.msg.SetText("[red]Search failed: " + tview.Escape(err.Error()))
				return
			}
			if len(items) == 0 {
				// Placeholder row; handlers ignore it because b.results is empty.
				b.list.AddItem("No manga found", "", 0, nil)
				b.msg.SetText(fmt.Sprintf("No results for %q.", query))
				return
			}
			// Set results before AddItem: adding the first item fires the changed func.
			b.results = items
			for _, m := range items {
				b.list.AddItem(tview.Escape(m.Title), tview.Escape(m.Author), 0, nil)
			}
			b.msg.SetText(fmt.Sprintf("[green]%d result(s).[-] Up/Down to browse, Enter to reload details, a to add to library.", len(items)))
		})
	}()
}

func (a *App) loadDetails(id string) {
	b := &a.browse
	seq := b.searchSeq
	b.msg.SetText("[yellow]Loading details...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), httpTimeout)
		defer cancel()
		m, err := getManga(ctx, a.client, a.serverURL, id)
		a.ui(func() {
			// A newer search owns the message line now; leave it alone.
			if seq != b.searchSeq {
				return
			}
			// The user may have moved to another row meanwhile.
			if cur := b.list.GetCurrentItem(); cur >= len(b.results) || b.results[cur].ID != id {
				b.msg.SetText("")
				return
			}
			if err != nil {
				b.msg.SetText("[red]Details failed: " + tview.Escape(err.Error()))
				return
			}
			b.details.SetText(detailsText(m))
			b.msg.SetText("[green]Details loaded: " + tview.Escape(m.Title))
		})
	}()
}
