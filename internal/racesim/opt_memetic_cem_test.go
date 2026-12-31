package racesim

import (
	"math"
	"testing"
)

func testToyProblem() *OptimizerProblem {
	return &OptimizerProblem{
		SPBudget: 350,
		Groups: []SkillGroup{
			{
				GroupId:      1,
				PinnedOption: -1,
				Options: []SkillOption{
					{Tier: 0, Cost: 0},
					{Tier: 1, SkillId: 101, Cost: 100, Rarity: 1, Role: RoleSpeed},
					{Tier: 2, SkillId: 102, Cost: 220, Rarity: 2, Role: RoleSpeed},
				},
			},
			{
				GroupId:      2,
				PinnedOption: -1,
				Options: []SkillOption{
					{Tier: 0, Cost: 0},
					{Tier: 1, SkillId: 201, Cost: 120, Rarity: 1, Role: RoleRecovery},
					{Tier: 2, SkillId: 202, Cost: 240, Rarity: 2, Role: RoleRecovery},
				},
			},
			{
				GroupId:      3,
				PinnedOption: 1, // pinned to tier 1 (cost 80)
				Options: []SkillOption{
					{Tier: 0, Cost: 0},
					{Tier: 1, SkillId: 301, Cost: 80, Rarity: 1, Role: RoleAccel},
				},
			},
			{
				GroupId:      4,
				PinnedOption: -1,
				Excluded:     true,
				Options: []SkillOption{
					{Tier: 0, Cost: 0},
					{Tier: 1, SkillId: 401, Cost: 50, Rarity: 1, Role: RoleOther},
				},
			},
			{
				GroupId:      5,
				PinnedOption: -1,
				Options: []SkillOption{
					{Tier: 0, Cost: 0},
					{Tier: 1, SkillId: 501, Cost: 90, Rarity: 1, Role: RolePassive},
				},
			},
		},
	}
}

func TestMemeticCEMRepairAndFill(t *testing.T) {
	p := testToyProblem()
	m := newCEMModel(p, 42)
	m.seed([]SingleSkillMarginal{
		{GroupIdx: 0, OptIdx: 1, MeanDelta: 400, ScorePerSP: 4.0},
		{GroupIdx: 0, OptIdx: 2, MeanDelta: 900, ScorePerSP: 4.09},
		{GroupIdx: 1, OptIdx: 1, MeanDelta: 300, ScorePerSP: 2.5},
		{GroupIdx: 1, OptIdx: 2, MeanDelta: 800, ScorePerSP: 3.33},
		{GroupIdx: 4, OptIdx: 1, MeanDelta: 250, ScorePerSP: 2.78},
	})

	// Over-budget + violates pin & excluded
	sel := m.repairAndFill(SkillSelection{2, 2, 0, 1, 1}, false)
	if !p.Feasible(sel) {
		t.Fatalf("repairAndFill produced infeasible selection %v (cost %d > %d)", sel, p.Cost(sel), p.SPBudget)
	}
	if sel[2] != 1 {
		t.Fatalf("pinned group not enforced: got %d, want 1", sel[2])
	}
	if sel[3] != 0 {
		t.Fatalf("excluded group not enforced: got %d, want 0", sel[3])
	}
	// Maximal: no affordable free upgrade should remain
	rem := p.SPBudget - p.Cost(sel)
	for _, g := range m.free {
		opts := p.Groups[g].Options
		for tier := sel[g] + 1; tier < len(opts); tier++ {
			if opts[tier].Cost-opts[sel[g]].Cost <= rem {
				t.Fatalf("selection %v not maximal: group %d tier %d fits in remaining %d SP", sel, g, tier, rem)
			}
		}
	}
}

func TestMemeticCEMDistributionUpdateAndFloor(t *testing.T) {
	p := testToyProblem()
	m := newCEMModel(p, 7)
	elites := []SkillSelection{
		{2, 0, 1, 0, 1},
		{2, 0, 1, 0, 1},
		{2, 0, 1, 0, 1},
	}
	for range 10 {
		m.updateDistribution(elites)
	}
	for _, g := range m.free {
		probs := m.prob[m.off[g]:m.off[g+1]]
		sum := 0.0
		for tier, pr := range probs {
			if pr < memeticFloor-1e-9 {
				t.Fatalf("group %d tier %d prob %.4f below floor %.4f", g, tier, pr, memeticFloor)
			}
			sum += pr
		}
		if math.Abs(sum-1.0) > 1e-6 {
			t.Fatalf("group %d probabilities sum to %.6f, want 1", g, sum)
		}
	}
	if m.prob[m.off[0]+2] <= m.prob[m.off[0]+1] {
		t.Fatalf("expected elite tier 2 to dominate group 0: probs=%v", m.prob[m.off[0]:m.off[1]])
	}
}
