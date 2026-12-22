package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"clam/host/sandbox"
)

// keptRow is one kept sandbox as `clam list` shows it.
type keptRow struct {
	name, created, size, verb, from, branch, missing string
	empty                                            bool // made with neither -dir nor -repo
	when                                             int64
}

// keptRows are kept's rows, newest first.
func keptRows(kept []sandbox.Kept) []keptRow {
	rows := make([]keptRow, 0, len(kept))
	for _, k := range kept {
		var r record
		json.Unmarshal([]byte(k.Record), &r)
		row := keptRow{name: k.Name, size: size(k.Bytes), verb: r.Verb, from: r.Dir, missing: k.Missing}
		if r.Repo != nil {
			row.from, row.branch = r.Repo.Name, r.Repo.Branch
		} else if r.Dir == "" {
			row.from, row.empty = "(empty)", true
		}
		if !r.Created.IsZero() {
			row.created = r.Created.Local().Format("2006-01-02 15:04")
			row.when = r.Created.Unix()
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b keptRow) int {
		return cmp.Or(cmp.Compare(b.when, a.when), strings.Compare(a.name, b.name))
	})
	return rows
}

// keptHeader is the table's header, cell by cell.
var keptHeader = []string{"NAME", "CREATED", "SIZE", "COMMAND", "FROM"}

// table lays rows out under keptHeader, coloured when color is set; a line
// longer than width, when width is not 0, has its FROM cut to fit.
func table(rows []keptRow, color bool, width int) (header string, lines []string) {
	cells := func(r keptRow) []string {
		from := r.from
		if r.branch != "" {
			from += " → " + r.branch
		}
		if r.missing != "" {
			from += " (" + r.missing + " is gone)"
		}
		return []string{r.name, r.created, r.size, r.verb, from}
	}
	widths := make([]int, len(keptHeader))
	for i, h := range keptHeader {
		widths[i] = utf8.RuneCountInString(h)
	}
	for _, r := range rows {
		for i, c := range cells(r)[:len(widths)-1] {
			widths[i] = max(widths[i], utf8.RuneCountInString(c))
		}
	}
	const gap = 2
	fromAt := 0 // where FROM starts
	for _, w := range widths[:len(widths)-1] {
		fromAt += w + gap
	}
	tint := func(code, text string) string {
		if !color || text == "" {
			return text
		}
		return paint(code, text)
	}
	pad := func(text, painted string, w int) string {
		return painted + strings.Repeat(" ", w-utf8.RuneCountInString(text)+gap)
	}
	var h strings.Builder
	for i, c := range keptHeader {
		if i == len(keptHeader)-1 {
			h.WriteString(tint(bold, c))
		} else {
			h.WriteString(pad(c, tint(bold, c), widths[i]))
		}
	}
	for _, r := range rows {
		c := cells(r)
		var b strings.Builder
		b.WriteString(pad(c[0], tint(bold+";36", c[0]), widths[0]))
		b.WriteString(pad(c[1], tint(dim, c[1]), widths[1]))
		b.WriteString(pad(c[2], tint(yellow, c[2]), widths[2]))
		b.WriteString(pad(c[3], tint(green, c[3]), widths[3]))
		if room := width - fromAt; width > 0 && utf8.RuneCountInString(c[4]) > room {
			// Cut from its start, as its end tells most.
			cut := []rune(c[4])
			b.WriteString("…" + string(cut[len(cut)-max(room-1, 0):]))
			lines = append(lines, b.String())
			continue
		}
		if r.empty {
			b.WriteString(tint(dim, r.from))
		} else {
			b.WriteString(r.from)
		}
		if r.branch != "" {
			b.WriteString(tint(dim, " → ") + tint(cyan, r.branch))
		}
		if r.missing != "" {
			b.WriteString(tint(red, " ("+r.missing+" is gone)"))
		}
		lines = append(lines, b.String())
	}
	return h.String(), lines
}

// listTo prints the kept sandboxes to w, coloured when w is a terminal that
// takes colours.
func listTo(w io.Writer, kept []sandbox.Kept, getenv func(string) string) error {
	return writeList(w, kept, colorful(w, getenv))
}

// writeList prints the kept sandboxes as a table, newest first, coloured when
// color is set, or says there are none.
func writeList(stdout io.Writer, kept []sandbox.Kept, color bool) error {
	if len(kept) == 0 {
		_, err := fmt.Fprintln(stdout, "No kept sandboxes. `clam run`, `clam shell`, `clam claude` and `clam antigravity` keep one when they end.")
		return err
	}
	header, lines := table(keptRows(kept), color, 0)
	_, err := fmt.Fprintln(stdout, header+"\n"+strings.Join(lines, "\n"))
	return err
}
