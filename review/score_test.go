package review

import "testing"

// findings builds a list of open Findings with the given severities.
func findings(sev ...string) []Finding {
	out := make([]Finding, len(sev))
	for i, s := range sev {
		out[i] = Finding{Severity: s}
	}
	return out
}

func TestScore(t *testing.T) {
	cases := []struct {
		name       string
		open       []Finding
		round      int
		score      int
		gate       bool
		p0, p1, p2 int
	}{
		{"none", nil, 1, 5, true, 0, 0, 0},
		{"one P2 round 1", findings("P2"), 1, 4, true, 0, 0, 1},
		{"two P2 round 2", findings("P2", "P2"), 2, 5, true, 0, 0, 2},
		{"one P1", findings("P1"), 1, 4, false, 0, 1, 0},
		{"P1 and P2 round 3", findings("P1", "P2"), 3, 4, false, 0, 1, 1},
		{"two P1", findings("P1", "P1"), 1, 3, false, 0, 2, 0},
		{"three P1", findings("P1", "P1", "P1"), 1, 2, false, 0, 3, 0},
		{"four P1", findings("P1", "P1", "P1", "P1"), 1, 2, false, 0, 4, 0},
		{"one P0", findings("P0"), 1, 1, false, 1, 0, 0},
		{"P0 P1 P2 round 5", findings("P0", "P1", "P2"), 5, 1, false, 1, 1, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Score(c.open, c.round); got != c.score {
				t.Errorf("Score = %d, want %d", got, c.score)
			}
			if got := GateOpen(c.open); got != c.gate {
				t.Errorf("GateOpen = %v, want %v", got, c.gate)
			}
			p0, p1, p2 := Count(c.open)
			if p0 != c.p0 || p1 != c.p1 || p2 != c.p2 {
				t.Errorf("Count = %d,%d,%d, want %d,%d,%d", p0, p1, p2, c.p0, c.p1, c.p2)
			}
		})
	}
}
