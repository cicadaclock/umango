package racesim

import (
	"errors"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"sync/atomic"
	"testing"
)

// bruteForceMCKP exhaustively enumerates all feasible selections of p (optionally matching
// exactRecoveries when >= 0 and per-group locks when non-nil) to verify exact DP optimality.
func bruteForceMCKP(p *OptimizerProblem, values [][]float64, locks []int, exactRecoveries int) (SkillSelection, float64, bool) {
	bestVal := math.Inf(-1)
	bestCost := math.MaxInt
	var bestSel SkillSelection
	cur := make(SkillSelection, len(p.Groups))

	var dfs func(g, cost, recs int, val float64)
	dfs = func(g, cost, recs int, val float64) {
		if cost > p.SPBudget {
			return
		}
		if g == len(p.Groups) {
			if exactRecoveries >= 0 && recs != exactRecoveries {
				return
			}
			if !p.Feasible(cur) {
				return
			}
			if val > bestVal+1e-12 || (math.Abs(val-bestVal) <= 1e-12 && cost < bestCost) {
				bestVal = val
				bestCost = cost
				bestSel = slices.Clone(cur)
			}
			return
		}
		group := &p.Groups[g]
		for o := range group.Options {
			if group.Excluded && o != 0 {
				continue
			}
			if group.PinnedOption >= 0 && o != group.PinnedOption {
				continue
			}
			if locks != nil && locks[g] >= 0 && o != locks[g] {
				continue
			}
			cur[g] = o
			dr := 0
			if isRecoveryOption(p, g, o) {
				dr = 1
			}
			dfs(g+1, cost+group.Options[o].Cost, recs+dr, val+values[g][o])
		}
	}

	dfs(0, 0, 0, 0)
	if bestSel == nil {
		return nil, math.Inf(-1), false
	}
	return bestSel, bestVal, true
}

func evalValueTable(sel SkillSelection, values [][]float64) float64 {
	total := 0.0
	for g, o := range sel {
		total += values[g][o]
	}
	return total
}

func countBoughtRecoveries(p *OptimizerProblem, sel SkillSelection) int {
	n := 0
	for g, o := range sel {
		if isRecoveryOption(p, g, o) {
			n++
		}
	}
	return n
}

func TestMCKPStrategyName(t *testing.T) {
	var s OptimizerStrategy = StrategyMCKPLS{}
	if got := s.Name(); got != "MCKP + Local Search" {
		t.Fatalf("Name() = %q, want %q", got, "MCKP + Local Search")
	}
}

func TestMCKPSolveExactMultiTierAndConstraints(t *testing.T) {
	// Classic knapsack counterexample where greedy by value/cost is suboptimal,
	// combined with multi-tier choices, pinned group, excluded group, and non-trivial costs.
	p := &OptimizerProblem{
		SPBudget: 430,
		Groups: []SkillGroup{
			{
				GroupId: 1, PinnedOption: -1,
				Options: []SkillOption{
					{Tier: 0, Cost: 0},
					{Tier: 1, SkillId: 101, Cost: 120, Role: RoleSpeed},
					{Tier: 2, SkillId: 102, Cost: 260, Role: RoleSpeed},
				},
			},
			{
				GroupId: 2, PinnedOption: -1,
				Options: []SkillOption{
					{Tier: 0, Cost: 0},
					{Tier: 1, SkillId: 201, Cost: 115, Role: RoleAccel},
					{Tier: 2, SkillId: 202, Cost: 210, Role: RoleAccel},
				},
			},
			{
				GroupId: 3, PinnedOption: -1,
				Options: []SkillOption{
					{Tier: 0, Cost: 0},
					{Tier: 1, SkillId: 301, Cost: 73, Role: RolePassive},
					{Tier: 2, SkillId: 302, Cost: 147, Role: RolePassive},
				},
			},
			{
				GroupId: 4, PinnedOption: 1, // pinned: costs 100 SP
				Options: []SkillOption{
					{Tier: 0, Cost: 0},
					{Tier: 1, SkillId: 401, Cost: 100, Role: RoleSpeed},
					{Tier: 2, SkillId: 402, Cost: 200, Role: RoleSpeed},
				},
			},
			{
				GroupId: 5, PinnedOption: -1, Excluded: true, // excluded despite huge value
				Options: []SkillOption{
					{Tier: 0, Cost: 0},
					{Tier: 1, SkillId: 501, Cost: 50, Role: RoleSpeed},
				},
			},
			{
				GroupId: 6, PinnedOption: -1,
				Options: []SkillOption{
					{Tier: 0, Cost: 0},
					{Tier: 1, SkillId: 601, Cost: 110, Role: RoleOther},
				},
			},
		},
	}
	values := [][]float64{
		{0, 140, 310},
		{0, 130, 260},
		{0, 88, 170},
		{0, 50, 500},
		{0, 9999},
		{0, 128},
	}

	got, ok := solveMCKP(p, values, -1)
	if !ok {
		t.Fatal("solveMCKP failed on feasible problem")
	}
	want, wantVal, wantOK := bruteForceMCKP(p, values, nil, -1)
	if !wantOK {
		t.Fatal("bruteForceMCKP unexpectedly infeasible")
	}
	if !p.Feasible(got) {
		t.Fatalf("selection %v is infeasible (cost %d > budget %d)", got, p.Cost(got), p.SPBudget)
	}
	if got[3] != 1 {
		t.Fatalf("pinned group 3 got option %d, want 1", got[3])
	}
	if got[4] != 0 {
		t.Fatalf("excluded group 4 got option %d, want 0", got[4])
	}
	gotVal := evalValueTable(got, values)
	if math.Abs(gotVal-wantVal) > 1e-9 {
		t.Fatalf("solveMCKP got %v (val=%.4f, cost=%d), want %v (val=%.4f, cost=%d)",
			got, gotVal, p.Cost(got), want, wantVal, p.Cost(want))
	}
	if p.Cost(got) != p.Cost(want) {
		t.Fatalf("solveMCKP cost=%d, want minimal-cost optimal %d", p.Cost(got), p.Cost(want))
	}
}

func TestMCKPSolveRecoveryQuota(t *testing.T) {
	p := &OptimizerProblem{
		SPBudget: 500,
		Groups: []SkillGroup{
			{GroupId: 1, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 11, Cost: 120, Role: RoleRecovery}, {Tier: 2, SkillId: 12, Cost: 240, Role: RoleRecovery}}},
			{GroupId: 2, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 21, Cost: 110, Role: RoleRecovery}}},
			{GroupId: 3, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 31, Cost: 130, Role: RoleRecovery}}},
			{GroupId: 4, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 41, Cost: 160, Role: RoleRecovery}}},
			{GroupId: 5, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 51, Cost: 100, Role: RoleSpeed}, {Tier: 2, SkillId: 52, Cost: 200, Role: RoleSpeed}}},
			{GroupId: 6, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 61, Cost: 90, Role: RoleAccel}}},
			{GroupId: 7, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 71, Cost: 80, Role: RolePassive}}},
		},
	}
	// Include negative-value recovery skills to confirm -Inf DP sentinel handles forced purchases.
	values := [][]float64{
		{0, 60, 150},
		{0, -15},
		{0, -40},
		{0, 10},
		{0, 130, 290},
		{0, 120},
		{0, 95},
	}

	for r := -1; r <= 5; r++ {
		got, ok := solveMCKP(p, values, r)
		want, wantVal, wantOK := bruteForceMCKP(p, values, nil, r)
		if ok != wantOK {
			t.Fatalf("r=%d: solveMCKP ok=%v, want %v (got=%v want=%v)", r, ok, wantOK, got, want)
		}
		if !ok {
			continue
		}
		if !p.Feasible(got) {
			t.Fatalf("r=%d: selection %v infeasible", r, got)
		}
		if r >= 0 && countBoughtRecoveries(p, got) != r {
			t.Fatalf("r=%d: bought recoveries=%d, want %d (sel=%v)", r, countBoughtRecoveries(p, got), r, got)
		}
		gotVal := evalValueTable(got, values)
		if math.Abs(gotVal-wantVal) > 1e-9 {
			t.Fatalf("r=%d: got %v (val=%.4f), want %v (val=%.4f)", r, got, gotVal, want, wantVal)
		}
	}

	// Pinned recovery must make r=0 infeasible and count toward r=1.
	pPinned := &OptimizerProblem{
		SPBudget: 300,
		Groups: []SkillGroup{
			{GroupId: 1, PinnedOption: 1, Options: []SkillOption{{}, {Tier: 1, SkillId: 11, Cost: 120, Role: RoleRecovery}}},
			{GroupId: 2, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 21, Cost: 100, Role: RoleRecovery}}},
			{GroupId: 3, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 31, Cost: 100, Role: RoleSpeed}}},
		},
	}
	vPinned := [][]float64{{0, 40}, {0, 50}, {0, 90}}
	if sel, ok := solveMCKP(pPinned, vPinned, 0); ok {
		t.Fatalf("expected r=0 infeasible with pinned recovery, got %v", sel)
	}
	sel1, ok := solveMCKP(pPinned, vPinned, 1)
	if !ok || !slices.Equal(sel1, SkillSelection{1, 0, 1}) {
		t.Fatalf("r=1 with pinned recovery got %v ok=%v, want [1 0 1]", sel1, ok)
	}

	// Infeasible pinned budget must cleanly return ok=false.
	pOver := &OptimizerProblem{
		SPBudget: 50,
		Groups: []SkillGroup{
			{GroupId: 1, PinnedOption: 1, Options: []SkillOption{{}, {Tier: 1, SkillId: 11, Cost: 120, Role: RoleSpeed}}},
		},
	}
	if sel, ok := solveMCKP(pOver, [][]float64{{0, 100}}, -1); ok {
		t.Fatalf("expected over-budget pinned problem infeasible, got %v", sel)
	}
}

func TestMCKPSolveWithLocks(t *testing.T) {
	p := &OptimizerProblem{
		SPBudget: 360,
		Groups: []SkillGroup{
			{GroupId: 1, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 11, Cost: 100}, {Tier: 2, SkillId: 12, Cost: 200}}},
			{GroupId: 2, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 21, Cost: 110}}},
			{GroupId: 3, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 31, Cost: 120}}},
			{GroupId: 4, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 41, Cost: 140}}},
			{GroupId: 5, PinnedOption: -1, Excluded: true, Options: []SkillOption{{}, {Tier: 1, SkillId: 51, Cost: 50}}},
		},
	}
	values := [][]float64{{0, 90, 210}, {0, 115}, {0, 130}, {0, 155}, {0, 500}}
	locks := []int{0, 1, -1, -1, -1}

	got, ok := solveMCKPWithLocks(p, values, locks, -1)
	want, wantVal, wantOK := bruteForceMCKP(p, values, locks, -1)
	if ok != wantOK || !ok {
		t.Fatalf("solveMCKPWithLocks ok=%v wantOK=%v", ok, wantOK)
	}
	if got[0] != 0 || got[1] != 1 {
		t.Fatalf("locks not respected: got %v", got)
	}
	if math.Abs(evalValueTable(got, values)-wantVal) > 1e-9 {
		t.Fatalf("locked MCKP got %v (%.2f), want %v (%.2f)", got, evalValueTable(got, values), want, wantVal)
	}

	// Conflicting lock on excluded group must fail.
	if _, ok := solveMCKPWithLocks(p, values, []int{-1, -1, -1, -1, 1}, -1); ok {
		t.Fatal("expected lock conflicting with Excluded to fail")
	}
}

func TestMCKPBlendMarginalsAndTables(t *testing.T) {
	m0 := [][]float64{{0, 100, 220}, {0, -20}}
	mCtx := [][]float64{{0, 60, 300}, {0, 40}}

	blended := blendMarginals(m0, mCtx, 0.5)
	want := [][]float64{{0, 80, 260}, {0, 10}}
	for g := range want {
		for o := range want[g] {
			if math.Abs(blended[g][o]-want[g][o]) > 1e-12 {
				t.Fatalf("blended[%d][%d] = %v, want %v", g, o, blended[g][o], want[g][o])
			}
		}
	}

	// Ensure m0 was not mutated and nil mCtx returns a defensive clone of m0.
	cloned := blendMarginals(m0, nil, 0.5)
	cloned[0][1] = -999
	if m0[0][1] != 100 {
		t.Fatal("blendMarginals aliased m0")
	}

	// Verify buildSingleMarginalTables extracts SE from MeanDelta/ZScore and falls back to median.
	p := &OptimizerProblem{
		Groups: []SkillGroup{
			{GroupId: 1, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, Cost: 100}, {Tier: 2, Cost: 200}}},
			{GroupId: 2, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, Cost: 100}}},
		},
	}
	marginals := []SingleSkillMarginal{
		{GroupIdx: 0, OptIdx: 1, MeanDelta: 100, ZScore: 2.0}, // SE = 50
		{GroupIdx: 0, OptIdx: 2, MeanDelta: 180, ZScore: 3.0}, // SE = 60
		{GroupIdx: 1, OptIdx: 1, MeanDelta: 0, ZScore: 0},     // fallback SE = median({50, 60}) = 60
	}
	vals, ses := buildSingleMarginalTables(p, marginals)
	if vals[0][1] != 100 || vals[0][2] != 180 || vals[1][1] != 0 {
		t.Fatalf("unexpected vals: %v", vals)
	}
	if math.Abs(ses[0][1]-50) > 1e-9 || math.Abs(ses[0][2]-60) > 1e-9 || math.Abs(ses[1][1]-60) > 1e-9 {
		t.Fatalf("unexpected ses: %v", ses)
	}
}

func makeRichSyntheticProblem() (*OptimizerProblem, [][]float64, [][]float64) {
	p := &OptimizerProblem{
		SPBudget: 900,
		Groups: []SkillGroup{
			// 4 recovery groups (including multi-tier)
			{GroupId: 1, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 101, Cost: 140, Role: RoleRecovery}, {Tier: 2, SkillId: 102, Cost: 280, Role: RoleRecovery}}},
			{GroupId: 2, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 103, Cost: 150, Role: RoleRecovery}}},
			{GroupId: 3, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 104, Cost: 160, Role: RoleRecovery}}},
			{GroupId: 4, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 105, Cost: 130, Role: RoleRecovery}}},
			// 6 velocity / accel / passive multi-tier and single-tier groups
			{GroupId: 5, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 201, Cost: 120, Role: RoleSpeed}, {Tier: 2, SkillId: 202, Cost: 250, Role: RoleSpeed}}},
			{GroupId: 6, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 203, Cost: 110, Role: RoleSpeed}, {Tier: 2, SkillId: 204, Cost: 230, Role: RoleSpeed}}},
			{GroupId: 7, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 205, Cost: 130, Role: RoleAccel}, {Tier: 2, SkillId: 206, Cost: 270, Role: RoleAccel}}},
			{GroupId: 8, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 207, Cost: 90, Role: RolePassive}, {Tier: 2, SkillId: 208, Cost: 190, Role: RolePassive}}},
			{GroupId: 9, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 209, Cost: 100, Role: RoleSpeed}}},
			{GroupId: 10, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 210, Cost: 95, Role: RoleAccel}}},
			// Pinned & Excluded groups
			{GroupId: 11, PinnedOption: 1, Options: []SkillOption{{}, {Tier: 1, SkillId: 301, Cost: 110, Role: RoleSpeed}}},
			{GroupId: 12, PinnedOption: -1, Excluded: true, Options: []SkillOption{{}, {Tier: 1, SkillId: 302, Cost: 60, Role: RoleSpeed}}},
		},
	}
	v := [][]float64{
		{0, 75, 165},
		{0, 82},
		{0, 70},
		{0, 68},
		{0, 145, 305},
		{0, 130, 265},
		{0, 155, 315},
		{0, 95, 175},
		{0, 118},
		{0, 112},
		{0, 90},
		{0, 999},
	}
	se := [][]float64{
		{0, 35, 50},
		{0, 35},
		{0, 35},
		{0, 35},
		{0, 40, 55},
		{0, 40, 55},
		{0, 45, 60},
		{0, 30, 45},
		{0, 35},
		{0, 35},
		{0, 30},
		{0, 30},
	}
	return p, v, se
}

func TestMCKPSeedGenerationDiversityAndFeasibility(t *testing.T) {
	p, v, se := makeRichSyntheticProblem()
	x0, ok := solveMCKP(p, v, -1)
	if !ok {
		t.Fatal("solveMCKP failed on rich synthetic problem")
	}
	rng := rand.New(rand.NewPCG(42, mckpStreamPerturbRNG))
	seeds := generateMCKPSeeds(p, x0, v, nil, v, se, 32, rng)
	if len(seeds) < 16 {
		t.Fatalf("expected diverse seed set, got only %d seeds", len(seeds))
	}

	seen := make(map[string]bool, len(seeds))
	recSeen := make(map[int]bool)
	hasX0 := false
	x0Key := p.CanonicalKey(x0)

	for i, sel := range seeds {
		if !p.Feasible(sel) {
			t.Fatalf("seed[%d] = %v is infeasible (cost %d > %d)", i, sel, p.Cost(sel), p.SPBudget)
		}
		key := p.CanonicalKey(sel)
		if seen[key] {
			t.Fatalf("duplicate seed %v at index %d", sel, i)
		}
		seen[key] = true
		if key == x0Key {
			hasX0 = true
		}
		recSeen[countBoughtRecoveries(p, sel)] = true
	}
	if !hasX0 {
		t.Fatal("seeds missing exact MCKP anchor X0")
	}
	for r := 0; r <= 3; r++ {
		if !recSeen[r] {
			t.Fatalf("recovery quota r=%d missing from generated seeds (seen counts: %v)", r, recSeen)
		}
	}
}

func TestMCKPNeighborGenerationFeasibilityAndUniqueness(t *testing.T) {
	p, v, _ := makeRichSyntheticProblem()

	// Start 1: 0 recoveries (tests +2 recovery moves, tier upgrades/downgrades, 1-swaps, 2-swaps)
	startNoRec, ok := solveMCKP(p, v, 0)
	if !ok {
		t.Fatal("failed to construct 0-recovery start")
	}
	// Start 2: 3 recoveries (tests -2 recovery moves)
	startThreeRec, ok := solveMCKP(p, v, 3)
	if !ok {
		t.Fatal("failed to construct 3-recovery start")
	}

	// Verify recovery pair moves jump +2 from 0 recoveries and -2 from 3 recoveries.
	addPairNbs := genRecoveryPairNeighbors(p, startNoRec, v, true)
	foundPlus2 := false
	for _, nb := range addPairNbs {
		if !p.Feasible(nb) {
			t.Fatalf("infeasible +2 recovery neighbor %v", nb)
		}
		if countBoughtRecoveries(p, nb) >= 2 {
			foundPlus2 = true
		}
	}
	if !foundPlus2 {
		t.Fatalf("expected +2 recovery pair neighbor from 0-recovery start %v", startNoRec)
	}

	dropPairNbs := genRecoveryPairNeighbors(p, startThreeRec, v, true)
	foundMinus2 := false
	for _, nb := range dropPairNbs {
		if !p.Feasible(nb) {
			t.Fatalf("infeasible -2 recovery neighbor %v", nb)
		}
		if countBoughtRecoveries(p, nb) <= 1 {
			foundMinus2 = true
		}
	}
	if !foundMinus2 {
		t.Fatalf("expected -2 recovery pair neighbor from 3-recovery start %v", startThreeRec)
	}

	// Verify combined generateLSNeighbors respects feasibility, uniqueness, elite exclusion and cap.
	elites := []SkillSelection{startNoRec, startThreeRec}
	prior := map[string]bool{p.CanonicalKey(startNoRec): true}
	rng := rand.New(rand.NewPCG(7, mckpStreamNeighborRNG))

	nbs := generateLSNeighbors(p, elites, elites, v, mckpMaxNeighbors, prior, rng)
	if len(nbs) == 0 || len(nbs) > mckpMaxNeighbors {
		t.Fatalf("neighbor count = %d, want in (0, %d]", len(nbs), mckpMaxNeighbors)
	}
	seen := map[string]bool{
		p.CanonicalKey(startNoRec):    true,
		p.CanonicalKey(startThreeRec): true,
	}
	for i, nb := range nbs {
		if !p.Feasible(nb) {
			t.Fatalf("neighbor[%d] = %v infeasible (cost %d > %d)", i, nb, p.Cost(nb), p.SPBudget)
		}
		if nb[10] != 1 || nb[11] != 0 {
			t.Fatalf("neighbor[%d] = %v violated pinned/excluded constraints", i, nb)
		}
		key := p.CanonicalKey(nb)
		if seen[key] {
			t.Fatalf("neighbor[%d] = %v duplicates an elite or another neighbor", i, nb)
		}
		seen[key] = true
	}
}

func TestMCKPLiveOptimizeQuickAndStop(t *testing.T) {
	if os.Getenv("UMANGO_LIVE_OPT_TEST") != "1" {
		t.Skip("set UMANGO_LIVE_OPT_TEST=1 to run live racesim engine optimization test")
	}

	f := newOptimizerFixture(t)
	defer f.eval.Close()

	// Verify clean cancellation via stop before any work.
	stopped := new(atomic.Bool)
	stopped.Store(true)
	_, err := (StrategyMCKPLS{}).Optimize(&OptimizeContext{
		Problem:      f.problem,
		Eval:         f.eval,
		Preset:       PresetQuick,
		VerifyTrials: 64,
		Seed:         123,
		Stop:         stopped,
	})
	if !errors.Is(err, ErrOptimizeStopped) {
		t.Fatalf("stopped Optimize err = %v, want ErrOptimizeStopped", err)
	}

	// Run Quick preset end-to-end on saved TT round.
	var stages []string
	res, err := (StrategyMCKPLS{}).Optimize(&OptimizeContext{
		Problem:      f.problem,
		Eval:         f.eval,
		Preset:       PresetQuick,
		VerifyTrials: 128,
		Seed:         123,
		Stop:         f.stop,
		Progress: func(pr OptimizeProgress) {
			stages = append(stages, pr.Stage)
		},
	})
	if err != nil {
		t.Fatalf("StrategyMCKPLS.Optimize failed: %v", err)
	}
	if res.StrategyName != "MCKP + Local Search" {
		t.Fatalf("StrategyName = %q", res.StrategyName)
	}
	if !f.problem.Feasible(res.Best.Selection) || res.Best.SPUsed > f.problem.SPBudget {
		t.Fatalf("best selection infeasible: SPUsed=%d SPBudget=%d sel=%v", res.Best.SPUsed, f.problem.SPBudget, res.Best.Selection)
	}
	if res.Best.MeanScore < res.Baseline.MeanScore {
		t.Fatalf("best mean %.1f < baseline %.1f", res.Best.MeanScore, res.Baseline.MeanScore)
	}
	if res.RacesSimulated <= 0 || len(stages) == 0 {
		t.Fatalf("unexpected telemetry: races=%d stages=%v", res.RacesSimulated, stages)
	}
	t.Logf("MCKP+LS Quick: best=%.1f base=%.1f delta=+%.1f (z=%.2f) sp=%d/%d races=%d elapsed=%s stages=%v",
		res.Best.MeanScore, res.Baseline.MeanScore, res.DeltaVsBase.Mean, res.DeltaVsBase.ZScore,
		res.Best.SPUsed, f.problem.SPBudget, res.RacesSimulated, res.Elapsed, stages)
}
