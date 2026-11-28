package main

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

func selectedGauges(gs gaugeSet, kept []int) string {
	parts := make([]string, 0, len(kept))
	for _, i := range kept {
		parts = append(parts, gs.parts[i])
	}
	return strings.Join(parts, " · ")
}

// Drop from the end while preserving the credit replacement in its original
// meter slot. Keeping indexes lets widened bars use the same selection.
func fitGaugeIndexes(gs gaugeSet, avail int) []int {
	kept := make([]int, len(gs.parts))
	for i := range kept {
		kept[i] = i
	}
	for len(kept) > 1 && lipgloss.Width(selectedGauges(gs, kept)) > avail {
		for i := len(kept) - 1; i >= 0; i-- {
			if gs.bars != nil && kept[i] == gs.creditIndex {
				continue
			}
			kept = append(kept[:i], kept[i+1:]...)
			break
		}
	}
	return kept
}

func fitGaugeLine(build func(int) gaugeSet, avail int) string {
	gs := build(defaultBarW)
	kept := fitGaugeIndexes(gs, avail)
	line := selectedGauges(gs, kept)
	if barCount := keptBarCount(gs, kept); barCount > 0 {
		if grow := (avail - lipgloss.Width(line)) / barCount; grow > 0 {
			wide := selectedGauges(build(defaultBarW+grow), kept)
			if lipgloss.Width(wide) <= avail {
				line = wide
			}
		}
	}
	return line
}

// keptBarCount is how many of the kept gauges carry a bar.
func keptBarCount(gs gaugeSet, kept []int) int {
	n := 0
	for _, i := range kept {
		if gs.bars != nil {
			if gs.bars[i] {
				n++
			}
		} else if i < gs.barred {
			n++
		}
	}
	return n
}

// dropLastGauge removes the last kept gauge that fitGaugeIndexes may drop (never
// a credit replacement). ok is false when nothing could go.
func dropLastGauge(gs gaugeSet, kept []int) ([]int, bool) {
	for i := len(kept) - 1; i >= 0; i-- {
		if gs.bars != nil && kept[i] == gs.creditIndex {
			continue
		}
		return append(kept[:i:i], kept[i+1:]...), true
	}
	return kept, false
}

// alignGauges renders each row's kept gauges with gauge k padded to the
// widest k-th gauge across the rows, so the rows read as one grid.
func alignGauges(sets []gaugeSet, kept [][]int) []string {
	var colW []int
	for r, k := range kept {
		for c, i := range k {
			if c == len(colW) {
				colW = append(colW, 0)
			}
			colW[c] = max(colW[c], lipgloss.Width(sets[r].parts[i]))
		}
	}
	lines := make([]string, len(kept))
	for r, k := range kept {
		var b strings.Builder
		for c, i := range k {
			p := sets[r].parts[i]
			if c > 0 {
				b.WriteString(" · ")
			}
			b.WriteString(p)
			if c < len(k)-1 {
				b.WriteString(strings.Repeat(" ", colW[c]-lipgloss.Width(p)))
			}
		}
		lines[r] = b.String()
	}
	return lines
}

func widestLine(lines []string) int {
	w := 0
	for _, l := range lines {
		w = max(w, lipgloss.Width(l))
	}
	return w
}

// fitAlignedGaugeLines is fitGaugeLine for several meter rows drawn one under
// another (the lobby's per-account rows). Fitted one by one, a longer label on
// one row ("77%→3:30p" against "0%→7:00p") and a different bar growth shifted
// every later gauge, so the rows did not line up. Here the rows share one bar
// width and each gauge is padded to the widest of its column; when the grid
// overflows, the rows holding the most gauges drop their last one, the same
// order fitGaugeLine drops in.
func fitAlignedGaugeLines(builds []func(int) gaugeSet, avail int) []string {
	sets := make([]gaugeSet, len(builds))
	kept := make([][]int, len(builds))
	for r, build := range builds {
		sets[r] = build(defaultBarW)
		kept[r] = fitGaugeIndexes(sets[r], avail)
	}
	for widestLine(alignGauges(sets, kept)) > avail {
		most := 0
		for _, k := range kept {
			most = max(most, len(k))
		}
		if most <= 1 {
			break
		}
		dropped := false
		for r, k := range kept {
			if len(k) == most {
				var ok bool
				if kept[r], ok = dropLastGauge(sets[r], k); ok {
					dropped = true
				}
			}
		}
		if !dropped {
			break
		}
	}
	lines := alignGauges(sets, kept)
	bars := 0
	for r, k := range kept {
		bars = max(bars, keptBarCount(sets[r], k))
	}
	if bars > 0 {
		if grow := (avail - widestLine(lines)) / bars; grow > 0 {
			wide := make([]gaugeSet, len(builds))
			for r, build := range builds {
				wide[r] = build(defaultBarW + grow)
			}
			if wl := alignGauges(wide, kept); widestLine(wl) <= avail {
				lines = wl
			}
		}
	}
	return lines
}
