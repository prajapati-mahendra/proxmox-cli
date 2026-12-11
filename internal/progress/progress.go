// Package progress draws the step progress bar used while creating VMs (spec §8.2).
//
// Each step has its own 0%–100% lifecycle. On a terminal, every completed step stays
// visible on its own line. When stdout is not a terminal, one plain line per step is printed.
package progress

import (
	"fmt"
	"io"
	"strings"
)

const barWidth = 12

// Bar tracks step-based progress. Each step independently goes from 0% to 100%.
type Bar struct {
	w     io.Writer
	tty   bool
	pct   int
	label string
}

// New creates a progress bar. tty selects the in-place rendering.
func New(w io.Writer, tty bool, _ int) *Bar {
	return &Bar{w: w, tty: tty}
}

// Start shows the first step at 0%.
func (b *Bar) Start(label string) {
	b.label = label
	b.pct = 0
	b.render()
}

// Step marks the current step complete at 100%, moves it to its own line,
// and starts the next step at 0%.
func (b *Bar) Step(nextLabel string) {
	b.pct = 100
	b.render()
	if b.tty {
		fmt.Fprintln(b.w)
	}
	b.label = nextLabel
	b.pct = 0
	b.render()
}

// Finish marks the current step complete and prints the final done line.
func (b *Bar) Finish(doneLabel string) {
	b.pct = 100
	b.render()
	if b.tty {
		fmt.Fprintln(b.w)
	}
	b.label = doneLabel
	b.pct = 100
	b.render()
	if b.tty {
		fmt.Fprintln(b.w)
	}
}

// SetPercent updates the current step's percentage (0–100) and redraws.
func (b *Bar) SetPercent(pct int) {
	if pct < 0 {
		pct = 0
	} else if pct > 100 {
		pct = 100
	}
	if pct != b.pct {
		b.pct = pct
		b.render()
	}
}

// Percent returns the current step's percentage.
func (b *Bar) Percent() int {
	return b.pct
}

func (b *Bar) render() {
	pct := b.pct
	if !b.tty {
		fmt.Fprintf(b.w, "%s... %d%%\n", b.label, pct)
		return
	}
	filled := pct * barWidth / 100
	bar := strings.Repeat("#", filled) + strings.Repeat("-", barWidth-filled)
	fmt.Fprintf(b.w, "\r\033[K%-18s %s> [%s] %3d%%", b.label, strings.Repeat("-", 10), bar, pct)
}
