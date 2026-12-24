package review

// Count returns how many open Findings there are at each severity.
func Count(open []Finding) (p0, p1, p2 int) {
	for _, f := range open {
		switch f.Severity {
		case "P0":
			p0++
		case "P1":
			p1++
		case "P2":
			p2++
		}
	}
	return p0, p1, p2
}

// Score is the Confidence Score (1 to 5) for the open Findings in the given
// round (1-based). Only P2 Findings cost a point in round 1 and nothing from
// round 2 on.
func Score(open []Finding, round int) int {
	p0, p1, p2 := Count(open)
	switch {
	case p0 > 0:
		return 1
	case p1 >= 3:
		return 2
	case p1 == 2:
		return 3
	case p1 == 1:
		return 4
	case p2 > 0 && round < 2:
		return 4
	default:
		return 5
	}
}

// GateOpen reports whether the Merge Gate is open: no open P0 and no open P1.
func GateOpen(open []Finding) bool {
	p0, p1, _ := Count(open)
	return p0 == 0 && p1 == 0
}
