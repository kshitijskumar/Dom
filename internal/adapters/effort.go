package adapters

import (
	"slices"

	"github.com/kshitijskumar/dom/internal/policy"
)

var effortLadder = []policy.Effort{
	policy.EffortLow,
	policy.EffortMedium,
	policy.EffortHigh,
	effortXHigh,
	policy.EffortMax,
}

func effortRank(e policy.Effort) (int, bool) {
	for i, l := range effortLadder {
		if l == e {
			return i, true
		}
	}
	return -1, false
}

// clampEffort selects requested if supported, otherwise the highest supported
// effort at or below requested on the low < medium < high < xhigh < max ladder
// (or the lowest supported ladder effort if all supported efforts are higher).
// Non-ladder values in supported are ignored.
func clampEffort(requested policy.Effort, supported []policy.Effort) policy.Effort {
	if requested == "" {
		return ""
	}
	reqRank, ok := effortRank(requested)
	if !ok {
		return requested
	}
	if slices.Contains(supported, requested) {
		return requested
	}
	var (
		bestBelow     policy.Effort
		bestBelowRank = -1
		lowest        policy.Effort
		lowestRank    = -1
	)
	for _, s := range supported {
		sr, known := effortRank(s)
		if !known {
			continue
		}
		if lowestRank == -1 || sr < lowestRank {
			lowest, lowestRank = s, sr
		}
		if sr <= reqRank && sr > bestBelowRank {
			bestBelow, bestBelowRank = s, sr
		}
	}
	if bestBelowRank >= 0 {
		return bestBelow
	}
	if lowestRank >= 0 {
		return lowest
	}
	return requested
}
