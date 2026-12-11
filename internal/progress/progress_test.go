package progress

import (
	"bytes"
	"strings"
	"testing"
)

func TestPlainLinesWhenNotATerminal(t *testing.T) {
	var b bytes.Buffer
	bar := New(&b, false, 6)
	bar.Start("Cloning")
	bar.Step("Configuring")
	bar.Step("Resizing disk")
	bar.Finish("Done")
	out := b.String()
	if strings.Contains(out, "\r") || strings.Contains(out, "\033") {
		t.Errorf("control characters in non-tty output: %q", out)
	}
	for _, want := range []string{"Cloning... 0%", "Cloning... 100%", "Configuring... 0%", "Done... 100%"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestTerminalBarHasDashedArrowAndPercent(t *testing.T) {
	var b bytes.Buffer
	bar := New(&b, true, 2)
	bar.Start("Cloning")
	bar.Step("Configuring")
	out := b.String()
	if !strings.Contains(out, "----------> [") {
		t.Errorf("terminal output missing dashed arrow: %q", out)
	}
	if !strings.Contains(out, "100%") {
		t.Errorf("terminal output missing 100%%: %q", out)
	}
}

func TestTerminalEachStepOnOwnLine(t *testing.T) {
	var b bytes.Buffer
	bar := New(&b, true, 3)
	bar.Start("Cloning")
	bar.Step("Configuring")
	bar.Step("Tagging")
	bar.Finish("Done")
	out := b.String()
	newlines := strings.Count(out, "\n")
	if newlines < 3 {
		t.Errorf("expected at least 3 newlines for 3 transitions, got %d; output = %q", newlines, out)
	}
}

func TestEachStepReachesHundredPercent(t *testing.T) {
	var b bytes.Buffer
	bar := New(&b, true, 3)
	bar.Start("Cloning")
	bar.Step("Configuring")
	bar.Step("Starting")
	bar.Finish("Done")
	out := b.String()
	// Every step (Cloning, Configuring, Starting) plus Done should hit 100%
	count := strings.Count(out, "100%")
	if count < 4 {
		t.Errorf("expected at least 4 occurrences of 100%% (one per step + Done), got %d; output = %q", count, out)
	}
}

func TestPercentStartsAtZero(t *testing.T) {
	bar := New(&bytes.Buffer{}, false, 3)
	bar.Start("Cloning")
	if bar.Percent() != 0 {
		t.Errorf("percent after Start = %d, want 0", bar.Percent())
	}
}
