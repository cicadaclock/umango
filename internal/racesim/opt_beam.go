package racesim

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// StrategyBeam builds loadouts a purchase at a time, racing every step's candidates beside their
// parents, then polishes the best complete loadouts with drops, tier changes and swaps
type StrategyBeam struct{}

// Name returns the name of the strategy for display
func (StrategyBeam) Name() string { return "Forward-Backward Beam" }

// beamPreset is the search effort of one OptimizePreset
type beamPreset struct {
	// Loadouts kept from each step, lobbies of each step, most loadouts raced in each step
	width, lobbies, maxCandidates int
	polishRounds                  int
}

var beamPresets = [...]beamPreset{
	PresetQuick:    {width: 3, lobbies: 6, maxCandidates: 96, polishRounds: 1},
	PresetBalanced: {width: 4, lobbies: 8, maxCandidates: 128, polishRounds: 2},
	PresetThorough: {width: 6, lobbies: 10, maxCandidates: 160, polishRounds: 3},
}

const (
	// PCG streams of the screening lobbies, the lobbies of each step and of each polish round
	beamScreenStream uint64 = 1
	beamStepStream   uint64 = 1 << 8
	beamPolishStream uint64 = 1 << 16
	// Share of the median score per skill point of the remaining options that unspent points earn
	beamLookaheadShare = 0.65
	// Full spurt rate below which a state also tries pairs of recovery skills
	beamFullSpurtTarget = 0.98
	// Pairs of recovery skills and pairs of efficient skills that each state tries, and the pools
	// of best moves that they come from
	beamRecoveryPairs, beamRecoveryPool   = 4, 5
	beamEfficientPairs, beamEfficientPool = 6, 6
	// Loadouts kept through the polish rounds, the loadouts that the polish moves start from and
	// the most neighbors raced in each round
	beamElites, beamPolishStarts, beamPolishNeighbors = 8, 3, 64
)

// beamMove buys one group up to tier t at the cost of the tiers above the current one, for the
// screened gain of that change
type beamMove struct {
	g, t, cost int
	gain       float64
}

// eff returns the screened gain per skill point of a move
func (m beamMove) eff() float64 { return m.gain / float64(max(m.cost, 1)) }

// beamState is a loadout of the beam with the full spurt rate it last raced with
type beamState struct {
	sel SkillSelection
	fsr float64
}

// beamGains returns the screened gain of every option of every free group, nil for a pinned or
// excluded group, which no move may change
func beamGains(p *OptimizerProblem, marginals []SingleSkillMarginal) [][]float64 {
	gains := make([][]float64, len(p.Groups))
	for g := range p.Groups {
		if !p.Groups[g].Excluded && p.Groups[g].PinnedOption < 0 {
			gains[g] = make([]float64, len(p.Groups[g].Options))
		}
	}
	for _, m := range marginals {
		gains[m.GroupIdx][m.OptIdx] = m.MeanDelta
	}
	return gains
}

// beamMoves returns every addition and tier upgrade of a free group that fits the unspent points
func beamMoves(p *OptimizerProblem, sel SkillSelection, gains [][]float64) []beamMove {
	rem := p.SPBudget - p.Cost(sel)
	var moves []beamMove
	for g, gain := range gains {
		if gain == nil {
			continue
		}
		opts := p.Groups[g].Options
		for t := sel[g] + 1; t < len(opts); t++ {
			if cost := opts[t].Cost - opts[sel[g]].Cost; cost <= rem {
				moves = append(moves, beamMove{g: g, t: t, cost: cost, gain: gain[t] - gain[sel[g]]})
			}
		}
	}
	return moves
}

// beamPairEff returns the screened gain per skill point of two moves bought together
func beamPairEff(a, b beamMove) float64 { return (a.gain + b.gain) / float64(max(a.cost+b.cost, 1)) }

// beamPairs returns the n most efficient pairs of moves on different groups among the first pool
// moves, which must be in descending order of efficiency, that fit rem points together
func beamPairs(moves []beamMove, rem, pool, n int) [][2]beamMove {
	moves = moves[:min(len(moves), pool)]
	var pairs [][2]beamMove
	for i := range moves {
		for j := i + 1; j < len(moves); j++ {
			if moves[i].g != moves[j].g && moves[i].cost+moves[j].cost <= rem {
				pairs = append(pairs, [2]beamMove{moves[i], moves[j]})
			}
		}
	}
	slices.SortStableFunc(pairs, func(a, b [2]beamMove) int { return cmp.Compare(beamPairEff(b[0], b[1]), beamPairEff(a[0], a[1])) })
	return pairs[:min(len(pairs), n)]
}

// beamChild is a loadout one step past a beam state, with the screened efficiency of its moves
type beamChild struct {
	sel SkillSelection
	eff float64
}

// beamExpand returns the distinct children of every beam state that are not themselves beam
// states: each single move, the best pairs of recovery skills while a state misses full spurts and
// the best pairs of efficient moves. Past room children it keeps the most efficient, a quarter of
// them pairs when there are enough.
func beamExpand(p *OptimizerProblem, beam []beamState, gains [][]float64, room int) []SkillSelection {
	seen := make(map[string]bool)
	for _, s := range beam {
		seen[p.CanonicalKey(s.sel)] = true
	}
	var singles, pairs []beamChild
	add := func(list *[]beamChild, sel SkillSelection, eff float64) {
		if key := p.CanonicalKey(sel); !seen[key] {
			seen[key] = true
			*list = append(*list, beamChild{sel, eff})
		}
	}
	for _, s := range beam {
		moves := beamMoves(p, s.sel, gains)
		slices.SortStableFunc(moves, func(a, b beamMove) int { return cmp.Compare(b.eff(), a.eff()) })
		var recovery, efficient []beamMove
		for _, m := range moves {
			child := slices.Clone(s.sel)
			child[m.g] = m.t
			add(&singles, child, m.eff())
			if s.fsr < beamFullSpurtTarget && p.Groups[m.g].Options[m.t].Role == RoleRecovery {
				recovery = append(recovery, m)
			}
			if m.gain > 0 {
				efficient = append(efficient, m)
			}
		}
		rem := p.SPBudget - p.Cost(s.sel)
		for _, pair := range append(beamPairs(recovery, rem, beamRecoveryPool, beamRecoveryPairs), beamPairs(efficient, rem, beamEfficientPool, beamEfficientPairs)...) {
			child := slices.Clone(s.sel)
			child[pair[0].g], child[pair[1].g] = pair[0].t, pair[1].t
			add(&pairs, child, beamPairEff(pair[0], pair[1]))
		}
	}
	byEff := func(a, b beamChild) int { return cmp.Compare(b.eff, a.eff) }
	slices.SortStableFunc(singles, byEff)
	slices.SortStableFunc(pairs, byEff)
	nPairs := min(len(pairs), room/4)
	nSingles := min(len(singles), room-nPairs)
	nPairs = min(len(pairs), room-nSingles)
	children := make([]SkillSelection, 0, nSingles+nPairs)
	for _, c := range append(singles[:nSingles], pairs[:nPairs]...) {
		children = append(children, c.sel)
	}
	return children
}

// beamLookahead returns the score that the unspent points of a selection are expected to earn: a
// share of the median screened gain per point of the remaining positive moves, which tapers to 0
// as the unspent points fall to the cost of the cheapest of them
func beamLookahead(p *OptimizerProblem, sel SkillSelection, gains [][]float64) float64 {
	rem := p.SPBudget - p.Cost(sel)
	var effs []float64
	cheapest := math.MaxInt
	for _, m := range beamMoves(p, sel, gains) {
		if m.gain > 0 {
			effs = append(effs, m.eff())
			cheapest = min(cheapest, m.cost)
		}
	}
	if len(effs) == 0 {
		return 0
	}
	slices.Sort(effs)
	taper := min(1, max(0, float64(rem)/float64(max(cheapest, 1))-1))
	return beamLookaheadShare * effs[len(effs)/2] * taper * float64(rem)
}

// beamDiff returns the number of groups at which two selections differ
func beamDiff(a, b SkillSelection) int {
	n := 0
	for g := range a {
		if a[g] != b[g] {
			n++
		}
	}
	return n
}

// beamPick returns up to width loadouts in ranked order, first those that differ from every
// loadout already picked in two groups or more, then any others
func beamPick(ranked []LoadoutEval, width int) []LoadoutEval {
	var picked []LoadoutEval
	for _, minDiff := range []int{2, 1} {
		for _, e := range ranked {
			if len(picked) == width {
				return picked
			}
			if !slices.ContainsFunc(picked, func(q LoadoutEval) bool { return beamDiff(q.Selection, e.Selection) < minDiff }) {
				picked = append(picked, e)
			}
		}
	}
	return picked
}

// beamTopOff buys the move with the best positive screened gain per point until none fits,
// leaving group skip alone
func beamTopOff(p *OptimizerProblem, sel SkillSelection, gains [][]float64, skip int) SkillSelection {
	sel = slices.Clone(sel)
	for {
		best := beamMove{g: -1}
		for _, m := range beamMoves(p, sel, gains) {
			if m.g != skip && m.gain > 0 && (best.g < 0 || m.eff() > best.eff()) {
				best = m
			}
		}
		if best.g < 0 {
			return sel
		}
		sel[best.g] = best.t
	}
}

// beamEstimate returns the summed screened gain of the options of a selection
func beamEstimate(sel SkillSelection, gains [][]float64) float64 {
	sum := 0.0
	for g, gain := range gains {
		if gain != nil {
			sum += gain[sel[g]]
		}
	}
	return sum
}

// beamNeighbors returns up to limit distinct feasible loadouts near the first beamPolishStarts
// elites that are not elites: each tier change of a free group, a drop included, refilled with
// other groups, and each swap of a bought group for an option of a group not bought. Past limit it
// keeps those with the best summed screened gain.
func beamNeighbors(p *OptimizerProblem, elites []SkillSelection, gains [][]float64, limit int) []SkillSelection {
	seen := make(map[string]bool)
	for _, e := range elites {
		seen[p.CanonicalKey(e)] = true
	}
	var out []SkillSelection
	try := func(sel SkillSelection) {
		if key := p.CanonicalKey(sel); !seen[key] && p.Cost(sel) <= p.SPBudget {
			seen[key] = true
			out = append(out, sel)
		}
	}
	for _, e := range elites[:min(len(elites), beamPolishStarts)] {
		for g, gain := range gains {
			if gain == nil {
				continue
			}
			for t := range gain {
				if t == e[g] {
					continue
				}
				changed := slices.Clone(e)
				changed[g] = t
				if p.Cost(changed) <= p.SPBudget {
					try(beamTopOff(p, changed, gains, g))
				}
			}
			if e[g] == 0 {
				continue
			}
			for h, other := range gains {
				if other == nil || e[h] != 0 {
					continue
				}
				for t := 1; t < len(other); t++ {
					swapped := slices.Clone(e)
					swapped[g], swapped[h] = 0, t
					try(swapped)
				}
			}
		}
	}
	slices.SortStableFunc(out, func(a, b SkillSelection) int { return cmp.Compare(beamEstimate(b, gains), beamEstimate(a, gains)) })
	return out[:min(len(out), limit)]
}

// Optimize screens every option alone, grows the beam one step at a time until no state can buy
// more, polishes the best complete loadouts on every course and verifies the elites
func (s StrategyBeam) Optimize(ctx *OptimizeContext) (OptimizeResult, error) {
	started := time.Now()
	p, eval := ctx.Problem, ctx.Eval
	params := beamPresets[ctx.Preset]
	progress := func(stage string, best float64) {
		if ctx.Progress != nil {
			ctx.Progress(OptimizeProgress{Stage: stage, RacesSimulated: eval.RacesSimulated(), CurrentBest: best, Elapsed: time.Since(started)})
		}
	}
	progress("screen", 0)
	marginals, err := eval.ScreenSingleSkills(eval.BuildLobbies(min(6, len(p.Courses)), beamScreenStream))
	if err != nil {
		return OptimizeResult{}, err
	}
	gains := beamGains(p, marginals)

	// The archive holds each parent as last raced and each child that can buy nothing more
	base := p.BaselineSelection()
	archive := []LoadoutEval{{Selection: base}}
	archived := map[string]int{p.CanonicalKey(base): 0}
	keep := func(e LoadoutEval) {
		if i, ok := archived[p.CanonicalKey(e.Selection)]; ok {
			archive[i] = e
			return
		}
		archived[p.CanonicalKey(e.Selection)] = len(archive)
		archive = append(archive, e)
	}
	best := 0.0
	beam := []beamState{{sel: base}}
	for step := 0; len(beam) > 0; step++ {
		if ctx.Stop.Load() {
			return OptimizeResult{}, ErrOptimizeStopped
		}
		children := beamExpand(p, beam, gains, params.maxCandidates-len(beam))
		if len(children) == 0 {
			break
		}
		selections := make([]SkillSelection, 0, len(beam)+len(children))
		for _, st := range beam {
			selections = append(selections, st.sel)
		}
		evals, err := eval.Evaluate(append(selections, children...), eval.BuildLobbies(params.lobbies, beamStepStream+uint64(step)), false)
		if err != nil {
			return OptimizeResult{}, err
		}
		for _, e := range evals[:len(beam)] {
			keep(e)
		}
		type ranked struct {
			eval  LoadoutEval
			score float64
		}
		var open []ranked
		for _, e := range evals[len(beam):] {
			best = max(best, e.MeanScore)
			if len(beamMoves(p, e.Selection, gains)) == 0 {
				keep(e)
				continue
			}
			open = append(open, ranked{e, e.MeanScore + beamLookahead(p, e.Selection, gains)})
		}
		slices.SortStableFunc(open, func(a, b ranked) int { return cmp.Compare(b.score, a.score) })
		order := make([]LoadoutEval, len(open))
		for i := range open {
			order[i] = open[i].eval
		}
		beam = beam[:0]
		for _, e := range beamPick(order, params.width) {
			beam = append(beam, beamState{sel: e.Selection, fsr: e.FullSpurtRate})
		}
		progress("beam", best)
	}

	slices.SortStableFunc(archive, func(a, b LoadoutEval) int { return cmp.Compare(b.MeanScore, a.MeanScore) })
	var elites []SkillSelection
	for _, e := range archive {
		if len(elites) == beamElites {
			break
		}
		if sel := beamTopOff(p, e.Selection, gains, -1); !slices.ContainsFunc(elites, func(q SkillSelection) bool { return slices.Equal(q, sel) }) {
			elites = append(elites, sel)
		}
	}
	for round := range params.polishRounds {
		if ctx.Stop.Load() {
			return OptimizeResult{}, ErrOptimizeStopped
		}
		neighbors := beamNeighbors(p, elites, gains, beamPolishNeighbors)
		evals, err := eval.Evaluate(append(slices.Clone(elites), neighbors...), eval.BuildFullCourseLobbies(1, beamPolishStream+uint64(round)), false)
		if err != nil {
			return OptimizeResult{}, err
		}
		slices.SortStableFunc(evals, func(a, b LoadoutEval) int {
			return cmp.Or(cmp.Compare(b.MeanScore, a.MeanScore), cmp.Compare(a.SPUsed, b.SPUsed))
		})
		elites = elites[:0]
		for _, e := range evals[:min(len(evals), beamElites)] {
			elites = append(elites, e.Selection)
		}
		progress("polish", evals[0].MeanScore)
	}
	return p.VerifyFinalists(ctx, elites, marginals, s.Name(), started)
}
