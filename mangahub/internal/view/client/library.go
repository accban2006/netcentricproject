package client

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"mangahub/internal/model/protocol"
)

var statuses = []string{protocol.StatusPlanToRead, protocol.StatusReading, protocol.StatusCompleted}

// library is the My Library screen: entries on the left, details and the
// Update Chapter form on the right. Its fields belong to the UI goroutine.
type library struct {
	list    *tview.List
	details *tview.TextView
	form    *tview.Form
	msg     *tview.TextView
	state   librarySync
	loadSeq int // drops library replies that a newer load superseded
}

func (a *App) newLibraryPage() tview.Primitive {
	l := &a.library
	l.list = tview.NewList().SetSelectedBackgroundColor(accent)
	panel(l.list.Box, "My Library (Enter to edit)")
	l.details = tview.NewTextView().SetDynamicColors(true).SetWordWrap(true)
	panel(l.details.Box, "Details")
	l.msg = tview.NewTextView().SetDynamicColors(true)
	l.form = tview.NewForm().
		AddInputField("Chapter", "", 8, tview.InputFieldInteger, nil).
		AddDropDown("Status", statuses, 0, nil).
		AddButton("Save", a.saveProgress)
	l.form.SetButtonBackgroundColor(accent).SetFieldBackgroundColor(tcell.ColorDarkSlateGray)
	panel(l.form.Box, "Update Chapter (Esc to list)")
	l.form.SetCancelFunc(func() { a.app.SetFocus(l.list) })

	l.list.SetChangedFunc(func(i int, _, _ string, _ rune) {
		l.state.Select(i)
		a.showEntry(i)
	})
	l.list.SetSelectedFunc(func(int, string, string, rune) {
		if len(l.state.items) > 0 {
			l.form.SetFocus(0) // start at Chapter, not where the last edit left focus
			a.app.SetFocus(l.form)
		}
	})

	right := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(l.details, 0, 1, false).
		AddItem(l.form, 9, 0, false) // border, padding, 2 fields with spacing and the Save button
	body := tview.NewFlex().
		AddItem(l.list, 0, 2, true).
		AddItem(right, 0, 3, false)
	return tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(body, 0, 1, true).
		AddItem(l.msg, 1, 0, false)
}

func entryTitle(e protocol.LibraryEntry) string {
	if e.Title == "" {
		return e.MangaID // catalog was unavailable when the library loaded
	}
	return e.Title
}

func entryLine(e protocol.LibraryEntry) string {
	total := "?"
	if e.TotalChapters > 0 {
		total = strconv.Itoa(e.TotalChapters)
	}
	return fmt.Sprintf("%s  ch %d/%s  v%d", e.Status, e.CurrentChapter, total, e.Version)
}

func entryDetails(e protocol.LibraryEntry) string {
	return fmt.Sprintf("[::b]%s[::-]\n\nManga ID:  %s\nStatus:    %s\nChapter:   %d of %d\nVersion:   %d\nUpdated:   %s",
		tview.Escape(entryTitle(e)), tview.Escape(e.MangaID), e.Status, e.CurrentChapter, e.TotalChapters, e.Version, e.UpdatedAt)
}

// showEntry renders item i into the details panel and, unless the user is
// editing, into the form.
func (a *App) showEntry(i int) {
	l := &a.library
	if i < 0 || i >= len(l.state.items) {
		l.details.SetText("")
		return
	}
	e := l.state.items[i]
	l.details.SetText(entryDetails(e))
	if !l.form.HasFocus() {
		l.form.GetFormItemByLabel("Chapter").(*tview.InputField).SetText(strconv.Itoa(e.CurrentChapter))
		l.form.GetFormItemByLabel("Status").(*tview.DropDown).SetCurrentOption(max(slices.Index(statuses, e.Status), 0))
	}
}

// drawRow redraws row i from the sync state and, if selected, its details.
func (a *App) drawRow(i int) {
	l := &a.library
	e := l.state.items[i]
	l.list.SetItemText(i, tview.Escape(entryTitle(e)), entryLine(e))
	if l.list.GetCurrentItem() == i {
		a.showEntry(i)
	}
}

// loadLibrary runs on the UI goroutine; the HTTP call runs in a goroutine.
func (a *App) loadLibrary() {
	l := &a.library
	l.loadSeq++
	seq, token := l.loadSeq, a.token
	l.msg.SetText("[yellow]Loading library...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*httpTimeout)
		defer cancel()
		items, err := getLibrary(ctx, a.client, a.serverURL, token)
		a.ui(func() {
			if seq != l.loadSeq {
				return
			}
			if err != nil {
				l.msg.SetText("[red]Library failed: " + tview.Escape(err.Error()))
				return
			}
			// Load before AddItem: adding the first row fires the changed func,
			// which selects row 0; SetCurrentItem then moves back to the selected manga.
			j := l.state.Load(items)
			l.list.Clear()
			for _, e := range items {
				l.list.AddItem(tview.Escape(entryTitle(e)), entryLine(e), 0, nil)
			}
			if j > 0 {
				l.list.SetCurrentItem(j)
			}
			if len(items) == 0 {
				l.details.SetText("")
				l.msg.SetText("Your library is empty. In F2 press a to add the selected manga.")
				return
			}
			l.msg.SetText(fmt.Sprintf("[green]%d manga.[-] Enter edits the chapter; changes sync to your other sessions.", len(items)))
		})
	}()
}

// saveProgress sends the form to PUT /api/library/:mangaId/progress.
func (a *App) saveProgress() {
	l := &a.library
	sel, ok := l.state.Selected()
	if !ok {
		return
	}
	id := sel.MangaID
	chapter, err := strconv.Atoi(l.form.GetFormItemByLabel("Chapter").(*tview.InputField).GetText())
	if err != nil {
		l.msg.SetText("[red]Chapter must be a whole number.")
		return
	}
	_, status := l.form.GetFormItemByLabel("Status").(*tview.DropDown).GetCurrentOption()
	token, session := a.token, a.sessionID
	l.msg.SetText("[yellow]Saving...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*httpTimeout)
		defer cancel()
		e, err := updateProgress(ctx, a.client, a.serverURL, token, session, id, chapter, status)
		a.ui(func() {
			if err != nil {
				l.msg.SetText("[red]Save failed: " + tview.Escape(err.Error()))
				return
			}
			if j, ok := l.state.Accept(e); ok {
				a.drawRow(j)
			}
			l.msg.SetText(fmt.Sprintf("[green]Saved %s: chapter %d, %s (v%d).", tview.Escape(entryTitle(e)), e.CurrentChapter, e.Status, e.Version))
		})
	}()
}

// applyProgress handles a TCP event from another session of this user. An
// event older than what is shown (lower version) is ignored.
func (a *App) applyProgress(ev protocol.ProgressUpdated) {
	l := &a.library
	i, ok := l.state.Apply(ev)
	if i < 0 {
		a.loadLibrary() // added in another session after this one loaded
		return
	}
	if !ok {
		return
	}
	a.drawRow(i)
	e := l.state.items[i]
	l.msg.SetText(fmt.Sprintf("[teal]Synced from another session:[-] %s now at chapter %d (v%d).",
		tview.Escape(entryTitle(e)), e.CurrentChapter, e.Version))
}

// addSelected adds the manga selected in the browser to the library.
func (a *App) addSelected() {
	b := &a.browse
	i := b.list.GetCurrentItem()
	if i < 0 || i >= len(b.results) {
		return
	}
	m, token := b.results[i], a.token
	b.msg.SetText("[yellow]Adding " + tview.Escape(m.Title) + "...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*httpTimeout)
		defer cancel()
		_, err := addToLibrary(ctx, a.client, a.serverURL, token, m.ID)
		a.ui(func() {
			if err != nil {
				b.msg.SetText("[red]Add failed: " + tview.Escape(err.Error()))
				return
			}
			b.msg.SetText("[green]Added " + tview.Escape(m.Title) + " to your library.[-] F3 opens My Library.")
			a.loadLibrary()
		})
	}()
}
