package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

// fakeGauges builds a gauge set whose bars are barW '#'s and whose labels are
// the given texts, every part barred except an optional trailing eta.
func fakeGauges(labels []string, eta string) func(int) gaugeSet {
	return func(barW int) gaugeSet {
		gs := gaugeSet{}
		for _, l := range labels {
			gs.parts = append(gs.parts, strings.Repeat("#", barW)+" "+l)
		}
		gs.barred = len(gs.parts)
		if eta != "" {
			gs.parts = append(gs.parts, eta)
		}
		return gs
	}
}

func sepColumns(line string) []int {
	var cols []int
	w := 0
	for _, r := range line {
		if r == '·' {
			cols = append(cols, w)
		}
		w += lipgloss.Width(string(r))
	}
	return cols
}

func TestFitAlignedGaugeLinesLinesUpColumns(t *testing.T) {
	builds := []func(int) gaugeSet{
		fakeGauges([]string{"5h 0%→7:00p", "burn 0%/h", "wk 68%→Mon", "fable 100%→Mon"}, ""),
		fakeGauges([]string{"5h 77%→3:30p", "burn 24%/h", "wk 28%→Tue", "fable 36%→Tue"}, "empty in 16:56"),
	}
	for _, avail := range []int{200, 120, 90} {
		lines := fitAlignedGaugeLines(builds, avail)
		if len(lines) != 2 {
			t.Fatalf("avail %d: %d lines", avail, len(lines))
		}
		a, b := sepColumns(lines[0]), sepColumns(lines[1])
		for i := 0; i < min(len(a), len(b)); i++ {
			if a[i] != b[i] {
				t.Errorf("avail %d: separator %d at %d vs %d\n%s\n%s", avail, i, a[i], b[i], lines[0], lines[1])
			}
		}
		for _, l := range lines {
			if w := lipgloss.Width(l); w > avail {
				t.Errorf("avail %d: line width %d overflows: %s", avail, w, l)
			}
		}
	}
}
