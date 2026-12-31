package racesim

import (
	"slices"
	"testing"
)

func TestBeamExpandAndLookahead(t *testing.T) {
	p := testToyProblem()
	marginals := []SingleSkillMarginal{
		{GroupIdx: 0, OptIdx: 1, MeanDelta: 450, ScorePerSP: 4.5},
		{GroupIdx: 0, OptIdx: 2, MeanDelta: 900, ScorePerSP: 4.09},
		{GroupIdx: 1, OptIdx: 1, MeanDelta: 300, ScorePerSP: 2.5},
		{GroupIdx: 1, OptIdx: 2, MeanDelta: 840, ScorePerSP: 3.5},
		{GroupIdx: 4, OptIdx: 1, MeanDelta: 360, ScorePerSP: 4.0},
	}
	gains := beamGains(p, marginals)
	if gains[2] != nil || gains[3] != nil {
		t.Fatalf("pinned or excluded group should have nil gains")
	}

	base := p.BaselineSelection()
	children := beamExpand(p, []beamState{{sel: base, fsr: 0.70}}, gains, 32)
	if len(children) == 0 {
		t.Fatalf("expected children from baseline")
	}
	seen := map[string]bool{p.CanonicalKey(base): true}
	hasPair := false
	for _, c := range children {
		if !p.Feasible(c) {
			t.Fatalf("infeasible child %v (cost %d > %d)", c, p.Cost(c), p.SPBudget)
		}
		k := p.CanonicalKey(c)
		if seen[k] {
			t.Fatalf("duplicate child %v", c)
		}
		seen[k] = true
		if beamDiff(base, c) == 2 {
			hasPair = true
		}
	}
	if !hasPair {
		t.Fatalf("expected at least one pair-addition child when SP allows")
	}

	// Lookahead should reward leaving SP available over spending it on a low-efficiency skill
	cheap := slices.Clone(base)
	cheap[4] = 1 // 90 SP -> 180 SP remaining
	expensive := slices.Clone(base)
	expensive[1] = 2 // 240 SP -> 30 SP remaining
	if beamLookahead(p, cheap, gains) <= beamLookahead(p, expensive, gains) {
		t.Fatalf("expected higher lookahead with more remaining SP: cheap=%.1f expensive=%.1f",
			beamLookahead(p, cheap, gains), beamLookahead(p, expensive, gains))
	}

	// Neighbors from top-off must all stay feasible and unique
	elites := []SkillSelection{beamTopOff(p, base, gains, -1)}
	neighbors := beamNeighbors(p, elites, gains, 32)
	for _, n := range neighbors {
		if !p.Feasible(n) {
			t.Fatalf("infeasible neighbor %v", n)
		}
	}
}
