package notify

import (
	"fmt"
	"strconv"
	"strings"
)

// PurgeSummary is the event that tells a retention purge run ended. It is
// built from counts only — how many hidden names of undone copies were
// deleted (a copy on a link-only library has two), the space freed, whether
// the run stopped at a conflict — so it can never carry a path or a title,
// whatever the path setting says. link is a UI link or "".
func PurgeSummary(removed int, freedBytes int64, conflict bool, link string) Event {
	title := "Retention purge: " + strconv.Itoa(removed) + " hidden names deleted"
	if removed == 1 {
		title = "Retention purge: 1 hidden name deleted"
	}
	text := SizeText(freedBytes) + " freed."
	if conflict {
		title += ", stopped at a conflict"
		text += " The run stopped at a name that no longer matched the journal; that name was not removed." +
			" The details are in Settings → Cleanup."
	} else {
		text += " No conflict."
	}
	return Event{Kind: KindPurge, Title: title, Text: text, Link: link}
}

// AutoPurgeSummary is PurgeSummary for a run no person started: the title
// says it was automatic, and the text names the consent it acted on
// ("automatic, consent given <date>"), or, with consent "", says it removed
// only originals a person asked to delete (a library without the consent).
// Still counts only, never a path.
func AutoPurgeSummary(removed int, freedBytes int64, conflict bool, consent, link string) Event {
	e := PurgeSummary(removed, freedBytes, conflict, link)
	e.Title = "Automatic purge" + strings.TrimPrefix(e.Title, "Retention purge")
	if consent != "" {
		e.Text += " No person started it: " + consent + " for that library."
	} else {
		e.Text += " No person started this run: it acted only on originals a person asked to delete" +
			" that could not be deleted at once."
	}
	if conflict {
		e.Text += " No automatic purge runs until you answer its decision."
	}
	return e
}

// SizeText is a byte count in decimal units, as the web page shows them.
func SizeText(b int64) string {
	switch {
	case b < 0:
		b = 0
		fallthrough
	case b < 1000:
		return strconv.FormatInt(b, 10) + " bytes"
	case b < 1e6:
		return fmt.Sprintf("%.1f kB", float64(b)/1e3)
	case b < 1e9:
		return fmt.Sprintf("%.1f MB", float64(b)/1e6)
	}
	return fmt.Sprintf("%.1f GB", float64(b)/1e9)
}
