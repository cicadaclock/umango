package racesim

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"time"
)

// StrategyMCKPLS solves the skill selection problem with exact Multiple-Choice Knapsack DP,
// context marginal re-screening, recovery-quota diversification and CRN local search.
type StrategyMCKPLS struct{}

// Name returns the display name of the strategy.
func (StrategyMCKPLS) Name() string { return "MCKP + Local Search" }

type mckpPreset struct {
	quickLobbies    bool
	doContextScreen bool
	seedCount       int
	lsRounds        int
}

var mckpPresets = [...]mckpPreset{
	PresetQuick:    {quickLobbies: true, doContextScreen: false, seedCount: 32, lsRounds: 1},
	PresetBalanced: {quickLobbies: false, doContextScreen: true, seedCount: 48, lsRounds: 3},
	PresetThorough: {quickLobbies: false, doContextScreen: true, seedCount: 64, lsRounds: 5},
}

const (
	// PCG streams for each stage, disjoint from each other and from VerifyStream (1 << 62)
	mckpStreamScreen          uint64 = 101
	mckpStreamContext         uint64 = 102
	mckpStreamSeeds           uint64 = 103
	mckpStreamLocalSearchBase uint64 = 200
	mckpStreamPerturbRNG      uint64 = 301
	mckpStreamNeighborRNG     uint64 = 400

	// Most courses sampled per batch in PresetQuick
	mckpQuickMaxCourses = 8
	// Blend weight of context marginals vs single-skill marginals
	mckpContextBlend = 0.5
	// Recovery quotas explicitly explored during Stage 4 seed generation (0..3)
	mckpMaxRecoveryQuota = 3
	// Multiplicative Gaussian noise standard deviation for perturbed MCKP seeds
	mckpPerturbRelSigma = 0.25
	// Fallback standard error when a single-skill z-score is near zero
	mckpDefaultSE = 50.0
	// Maximum distinct elites retained across local search rounds
	mckpMaxElites = 8
	// Number of top elites (including incumbent) expanded in each local search round
	mckpExpandElites = 4
	// Maximum new neighbors evaluated beside the elites in each local search round
	mckpMaxNeighbors = 63
)

// Optimize runs the 6-stage Context-Marginal MCKP + CRN Local Search strategy.
func (s StrategyMCKPLS) Optimize(ctx *OptimizeContext) (OptimizeResult, error) {
	started := time.Now()
	p := ctx.Problem
	preset := mckpPresetFor(ctx.Preset)

	if mckpStopped(ctx) {
		return OptimizeResult{}, ErrOptimizeStopped
	}

	// Stage 1: Initial single-skill marginal screen
	mckpReport(ctx, "screen", 0, started)
	screenLobbies := mckpBuildLobbies(ctx, preset, mckpStreamScreen)
	marginals, err := ctx.Eval.ScreenSingleSkills(screenLobbies)
	if err != nil {
		return OptimizeResult{}, err
	}
	if mckpStopped(ctx) {
		return OptimizeResult{}, ErrOptimizeStopped
	}

	m0, se0 := buildSingleMarginalTables(p, marginals)

	// Degenerate case: no free groups or baseline itself exceeds budget
	if !hasFreeGroups(p) || !p.Feasible(p.BaselineSelection()) {
		return p.VerifyFinalists(ctx, nil, marginals, s.Name(), started)
	}

	// Stage 2: Exact MCKP DP on initial marginals -> X0
	x0, ok := solveMCKP(p, m0, -1)
	if !ok {
		return p.VerifyFinalists(ctx, nil, marginals, s.Name(), started)
	}

	// Stage 3: Context screen around X0 (Balanced & Thorough)
	var mCtx [][]float64
	v := cloneValueTable(m0)
	if preset.doContextScreen && p.SPBudget > p.Cost(p.BaselineSelection()) {
		if mckpStopped(ctx) {
			return OptimizeResult{}, ErrOptimizeStopped
		}
		mckpReport(ctx, "context_screen", 0, started)
		ctxLobbies := mckpBuildLobbies(ctx, preset, mckpStreamContext)
		mCtx, err = screenContextMarginals(ctx, x0, ctxLobbies)
		if err != nil {
			return OptimizeResult{}, err
		}
		if mckpStopped(ctx) {
			return OptimizeResult{}, ErrOptimizeStopped
		}
		v = blendMarginals(m0, mCtx, mckpContextBlend)
	}

	// Stage 4: Diverse perturbed & recovery-quota MCKP seeds evaluated in one CRN batch
	if mckpStopped(ctx) {
		return OptimizeResult{}, ErrOptimizeStopped
	}
	mckpReport(ctx, "mckp_seeds", 0, started)
	seedRNG := rand.New(rand.NewPCG(uint64(ctx.Seed), mckpStreamPerturbRNG))
	seeds := generateMCKPSeeds(p, x0, m0, mCtx, v, se0, preset.seedCount, seedRNG)
	seedLobbies := mckpBuildLobbies(ctx, preset, mckpStreamSeeds)
	seedEvals, err := ctx.Eval.Evaluate(seeds, seedLobbies, false)
	if err != nil {
		return OptimizeResult{}, err
	}
	if mckpStopped(ctx) {
		return OptimizeResult{}, ErrOptimizeStopped
	}

	ranked := rankLoadoutEvals(seedEvals)
	incumbent := slices.Clone(ranked[0].Selection)
	incumbentScore := ranked[0].MeanScore
	elites := topSelections(ranked, mckpMaxElites)

	// Stage 5: Iterative CRN local search
	triedNeighbors := make(map[string]bool, preset.seedCount+preset.lsRounds*mckpMaxNeighbors)
	for _, sel := range seeds {
		triedNeighbors[p.CanonicalKey(sel)] = true
	}

	for round := range preset.lsRounds {
		if mckpStopped(ctx) {
			return OptimizeResult{}, ErrOptimizeStopped
		}
		mckpReport(ctx, fmt.Sprintf("local_search_%d", round+1), incumbentScore, started)

		nbRNG := rand.New(rand.NewPCG(uint64(ctx.Seed), mckpStreamNeighborRNG+uint64(round)))
		starts := buildLocalSearchStarts(p, incumbent, elites, mckpExpandElites)
		neighbors := generateLSNeighbors(p, starts, elites, v, mckpMaxNeighbors, triedNeighbors, nbRNG)
		if len(neighbors) == 0 {
			break
		}

		// Evaluate [incumbent, remaining elites..., neighbors...] in one CRN batch
		batch := make([]SkillSelection, 0, len(elites)+len(neighbors))
		batch = append(batch, incumbent)
		incKey := p.CanonicalKey(incumbent)
		for _, el := range elites {
			if p.CanonicalKey(el) != incKey {
				batch = append(batch, el)
			}
		}
		batch = append(batch, neighbors...)

		roundLobbies := mckpBuildLobbies(ctx, preset, mckpStreamLocalSearchBase+uint64(round))
		evals, err := ctx.Eval.Evaluate(batch, roundLobbies, false)
		if err != nil {
			return OptimizeResult{}, err
		}
		if mckpStopped(ctx) {
			return OptimizeResult{}, ErrOptimizeStopped
		}

		for _, nb := range neighbors {
			triedNeighbors[p.CanonicalKey(nb)] = true
		}

		incEval := &evals[0]
		incumbentScore = incEval.MeanScore
		bestIdx := 0
		for i := 1; i < len(evals); i++ {
			if evals[i].MeanScore > evals[bestIdx].MeanScore ||
				(evals[i].MeanScore == evals[bestIdx].MeanScore && evals[i].SPUsed < evals[bestIdx].SPUsed) {
				bestIdx = i
			}
		}
		if bestIdx != 0 {
			delta := PairedDelta(&evals[bestIdx], incEval)
			if delta.ZScore > 1.0 || delta.Mean > 0 {
				incumbent = slices.Clone(evals[bestIdx].Selection)
				incumbentScore = evals[bestIdx].MeanScore
			}
		}

		roundRanked := rankLoadoutEvals(evals)
		elites = mergeElitesWithIncumbent(p, incumbent, roundRanked, mckpMaxElites)
	}

	// Stage 6: Disjoint final verification
	if mckpStopped(ctx) {
		return OptimizeResult{}, ErrOptimizeStopped
	}
	finalists := make([]SkillSelection, 0, mckpMaxElites)
	finalists = append(finalists, incumbent)
	for _, el := range elites {
		if p.CanonicalKey(el) != p.CanonicalKey(incumbent) {
			finalists = append(finalists, el)
		}
	}
	return p.VerifyFinalists(ctx, finalists, marginals, s.Name(), started)
}

func mckpPresetFor(preset OptimizePreset) mckpPreset {
	if int(preset) >= 0 && int(preset) < len(mckpPresets) {
		return mckpPresets[preset]
	}
	return mckpPresets[PresetBalanced]
}

func mckpStopped(ctx *OptimizeContext) bool {
	return ctx.Stop != nil && ctx.Stop.Load()
}

func mckpReport(ctx *OptimizeContext, stage string, best float64, started time.Time) {
	if ctx.Progress != nil {
		ctx.Progress(OptimizeProgress{
			Stage:          stage,
			RacesSimulated: ctx.Eval.RacesSimulated(),
			CurrentBest:    best,
			Elapsed:        time.Since(started),
		})
	}
}

func mckpBuildLobbies(ctx *OptimizeContext, preset mckpPreset, stream uint64) []H2HLobby {
	if preset.quickLobbies {
		n := max(1, min(mckpQuickMaxCourses, len(ctx.Problem.Courses)))
		return ctx.Eval.BuildLobbies(n, stream)
	}
	return ctx.Eval.BuildFullCourseLobbies(1, stream)
}

func isFreeGroup(g *SkillGroup) bool {
	return !g.Excluded && g.PinnedOption < 0 && len(g.Options) > 1
}

func hasFreeGroups(p *OptimizerProblem) bool {
	for i := range p.Groups {
		if isFreeGroup(&p.Groups[i]) {
			return true
		}
	}
	return false
}

func isRecoveryOption(p *OptimizerProblem, g, o int) bool {
	return o > 0 && p.Groups[g].Options[o].Role == RoleRecovery
}

// buildSingleMarginalTables converts ScreenSingleSkills output into dense [group][option]
// marginal and standard-error tables.
func buildSingleMarginalTables(p *OptimizerProblem, marginals []SingleSkillMarginal) (vals, ses [][]float64) {
	vals = make([][]float64, len(p.Groups))
	ses = make([][]float64, len(p.Groups))
	for g := range p.Groups {
		n := len(p.Groups[g].Options)
		vals[g] = make([]float64, n)
		ses[g] = make([]float64, n)
	}
	var observedSE []float64
	for _, m := range marginals {
		if !math.IsNaN(m.MeanDelta) && !math.IsInf(m.MeanDelta, 0) {
			vals[m.GroupIdx][m.OptIdx] = m.MeanDelta
		}
		if math.Abs(m.ZScore) > 1e-6 && !math.IsNaN(m.MeanDelta) {
			se := math.Abs(m.MeanDelta / m.ZScore)
			if se > 0 && !math.IsInf(se, 0) {
				ses[m.GroupIdx][m.OptIdx] = se
				observedSE = append(observedSE, se)
			}
		}
	}
	fallbackSE := mckpDefaultSE
	if len(observedSE) > 0 {
		slices.Sort(observedSE)
		fallbackSE = observedSE[len(observedSE)/2]
	}
	for g := range p.Groups {
		for t := 1; t < len(p.Groups[g].Options); t++ {
			if ses[g][t] <= 0 {
				ses[g][t] = fallbackSE
			}
		}
	}
	return vals, ses
}

func cloneValueTable(src [][]float64) [][]float64 {
	dst := make([][]float64, len(src))
	for g := range src {
		dst[g] = slices.Clone(src[g])
	}
	return dst
}

// blendMarginals computes (1-alpha)*m0 + alpha*mCtx element-wise.
func blendMarginals(m0, mCtx [][]float64, alpha float64) [][]float64 {
	if len(mCtx) == 0 {
		return cloneValueTable(m0)
	}
	out := make([][]float64, len(m0))
	for g := range m0 {
		out[g] = make([]float64, len(m0[g]))
		for t := range m0[g] {
			out[g][t] = (1.0-alpha)*m0[g][t] + alpha*mCtx[g][t]
		}
	}
	return out
}

// screenContextMarginals evaluates X0 and every single-group perturbation of X0 (leave-one-out,
// downgrade, add-one and upgrade-one) in one CRN batch and returns each option's value relative
// to option 0 in the context of X0.
func screenContextMarginals(ctx *OptimizeContext, x0 SkillSelection, lobbies []H2HLobby) ([][]float64, error) {
	p := ctx.Problem
	selections := []SkillSelection{slices.Clone(x0)}
	idx := make([][]int, len(p.Groups))

	for g := range p.Groups {
		n := len(p.Groups[g].Options)
		idx[g] = make([]int, n)
		if !isFreeGroup(&p.Groups[g]) {
			continue
		}
		for t := range n {
			if t == x0[g] {
				idx[g][t] = 0
				continue
			}
			sel := slices.Clone(x0)
			sel[g] = t
			idx[g][t] = len(selections)
			selections = append(selections, sel)
		}
	}

	evals, err := ctx.Eval.Evaluate(selections, lobbies, false)
	if err != nil {
		return nil, err
	}

	mCtx := make([][]float64, len(p.Groups))
	for g := range p.Groups {
		n := len(p.Groups[g].Options)
		mCtx[g] = make([]float64, n)
		if !isFreeGroup(&p.Groups[g]) {
			continue
		}
		zeroEval := &evals[idx[g][0]]
		for t := 1; t < n; t++ {
			delta := PairedDelta(&evals[idx[g][t]], zeroEval)
			if !math.IsNaN(delta.Mean) && !math.IsInf(delta.Mean, 0) {
				mCtx[g][t] = delta.Mean
			}
		}
	}
	return mCtx, nil
}

// solveMCKP solves the exact Multiple-Choice Knapsack Problem over SPBudget.
// It honors Excluded and PinnedOption on every group. When exactRecoveries >= 0,
// the solution is constrained to buy exactly that many RoleRecovery groups (option > 0).
func solveMCKP(p *OptimizerProblem, values [][]float64, exactRecoveries int) (SkillSelection, bool) {
	return solveMCKPWithLocks(p, values, nil, exactRecoveries)
}

// solveMCKPWithLocks solves exact MCKP with optional per-group locks. A group g with
// locks[g] >= 0 is forced to option locks[g] (which must still satisfy Excluded and PinnedOption).
func solveMCKPWithLocks(p *OptimizerProblem, values [][]float64, locks []int, exactRecoveries int) (SkillSelection, bool) {
	if p.SPBudget < 0 || len(values) != len(p.Groups) {
		return nil, false
	}

	sel := make(SkillSelection, len(p.Groups))
	remBudget := p.SPBudget
	remRec := exactRecoveries
	var freeGroups []int

	for g := range p.Groups {
		group := &p.Groups[g]
		if len(group.Options) == 0 || len(values[g]) != len(group.Options) {
			return nil, false
		}
		// Determine whether group g is forced to a single option
		forced := -1
		if group.Excluded {
			if group.PinnedOption > 0 {
				return nil, false
			}
			forced = 0
		} else if group.PinnedOption >= 0 {
			if group.PinnedOption >= len(group.Options) {
				return nil, false
			}
			forced = group.PinnedOption
		}
		if locks != nil && locks[g] >= 0 {
			if locks[g] >= len(group.Options) {
				return nil, false
			}
			if forced >= 0 && forced != locks[g] {
				return nil, false
			}
			forced = locks[g]
		}

		if forced >= 0 {
			cost := group.Options[forced].Cost
			if cost < 0 || cost > remBudget {
				return nil, false
			}
			sel[g] = forced
			remBudget -= cost
			if exactRecoveries >= 0 && isRecoveryOption(p, g, forced) {
				remRec--
			}
		} else {
			freeGroups = append(freeGroups, g)
		}
	}

	if exactRecoveries >= 0 && remRec < 0 {
		return nil, false
	}
	if len(freeGroups) == 0 {
		if exactRecoveries >= 0 && remRec != 0 {
			return nil, false
		}
		return sel, p.Feasible(sel)
	}

	// Exact cost scaling via GCD of remaining budget and all affordable free-group costs
	gCost := remBudget
	for _, g := range freeGroups {
		for _, opt := range p.Groups[g].Options {
			if opt.Cost > 0 && opt.Cost <= remBudget {
				gCost = intGCD(gCost, opt.Cost)
			}
		}
	}
	if gCost <= 0 {
		gCost = 1
	}

	W := remBudget / gCost
	strideW := W + 1
	R := 1
	if exactRecoveries >= 0 {
		R = remRec + 1
	}
	layerSize := R * strideW

	negInf := math.Inf(-1)
	dp := make([]float64, layerSize)
	next := make([]float64, layerSize)
	for i := range dp {
		dp[i] = negInf
	}
	dp[0] = 0

	choice := make([]int16, len(freeGroups)*layerSize)

	for i, g := range freeGroups {
		for j := range next {
			next[j] = negInf
		}
		opts := p.Groups[g].Options
		gVals := values[g]
		choiceBase := i * layerSize

		for r := range R {
			rowBase := r * strideW
			for w := range strideW {
				baseVal := dp[rowBase+w]
				if math.IsInf(baseVal, -1) {
					continue
				}
				for o := range opts {
					cost := opts[o].Cost
					if cost < 0 || cost > remBudget {
						continue
					}
					nw := w + cost/gCost
					if nw > W {
						continue
					}
					nr := r
					if exactRecoveries >= 0 && isRecoveryOption(p, g, o) {
						nr++
						if nr >= R {
							continue
						}
					}
					candVal := baseVal + gVals[o]
					dstIdx := nr*strideW + nw
					if candVal > next[dstIdx] {
						next[dstIdx] = candVal
						choice[choiceBase+dstIdx] = int16(o)
					}
				}
			}
		}
		dp, next = next, dp
	}

	targetR := 0
	if exactRecoveries >= 0 {
		targetR = remRec
	}
	bestW := -1
	bestVal := negInf
	rowBase := targetR * strideW
	for w := range strideW {
		if dp[rowBase+w] > bestVal {
			bestVal = dp[rowBase+w]
			bestW = w
		}
	}
	if bestW < 0 {
		return nil, false
	}

	curR, curW := targetR, bestW
	for i := len(freeGroups) - 1; i >= 0; i-- {
		g := freeGroups[i]
		o := int(choice[i*layerSize+curR*strideW+curW])
		sel[g] = o
		curW -= p.Groups[g].Options[o].Cost / gCost
		if exactRecoveries >= 0 && isRecoveryOption(p, g, o) {
			curR--
		}
	}
	return sel, p.Feasible(sel)
}

func intGCD(a, b int) int {
	if a < 0 {
		a = -a
	}
	if b < 0 {
		b = -b
	}
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// generateMCKPSeeds creates up to targetM unique feasible MCKP solutions covering initial
// marginals, context/blended marginals, efficiency-tilted values, explicit recovery quotas
// (0..3) and Gaussian-perturbed solves.
func generateMCKPSeeds(p *OptimizerProblem, x0 SkillSelection, m0, mCtx, v, se [][]float64, targetM int, rng *rand.Rand) []SkillSelection {
	seeds := make([]SkillSelection, 0, targetM)
	seen := make(map[string]bool, targetM)
	add := func(sel SkillSelection) {
		if len(seeds) >= targetM || sel == nil || !p.Feasible(sel) {
			return
		}
		key := p.CanonicalKey(sel)
		if !seen[key] {
			seen[key] = true
			seeds = append(seeds, sel)
		}
	}

	// Deterministic anchor solutions
	add(slices.Clone(x0))
	if mCtx != nil {
		if sel, ok := solveMCKP(p, mCtx, -1); ok {
			add(sel)
		}
	}
	if sel, ok := solveMCKP(p, v, -1); ok {
		add(sel)
	}

	// Efficiency-tilted MCKP variants (v + bonus * score/SP)
	for _, bonus := range [...]float64{15.0, 40.0} {
		tilted := make([][]float64, len(v))
		for g := range v {
			tilted[g] = make([]float64, len(v[g]))
			for t := 1; t < len(v[g]); t++ {
				cost := max(p.Groups[g].Options[t].Cost, 1)
				tilted[g][t] = v[g][t] + bonus*(v[g][t]/float64(cost))
			}
		}
		if sel, ok := solveMCKP(p, tilted, -1); ok {
			add(sel)
		}
	}

	// Explicit recovery-quota MCKP solves (r = 0..3) to bracket the stamina HP cliff
	for r := 0; r <= mckpMaxRecoveryQuota; r++ {
		if sel, ok := solveMCKP(p, v, r); ok {
			add(sel)
		}
	}
	if mCtx != nil {
		for r := 0; r <= mckpMaxRecoveryQuota; r++ {
			if sel, ok := solveMCKP(p, m0, r); ok {
				add(sel)
			}
		}
	}

	// Gaussian-perturbed MCKP solves
	perturbed := make([][]float64, len(v))
	for g := range v {
		perturbed[g] = make([]float64, len(v[g]))
	}
	maxAttempts := max(targetM*8, 64)
	for attempt := 0; attempt < maxAttempts && len(seeds) < targetM; attempt++ {
		relSigma := mckpPerturbRelSigma
		if attempt >= maxAttempts/2 {
			relSigma = 0.45
		}
		for g := range v {
			perturbed[g][0] = 0
			for t := 1; t < len(v[g]); t++ {
				perturbed[g][t] = v[g][t]*(1.0+rng.NormFloat64()*relSigma) + rng.NormFloat64()*se[g][t]
			}
		}
		recQuota := -1
		if attempt%4 == 3 {
			recQuota = rng.IntN(mckpMaxRecoveryQuota + 1)
		}
		if sel, ok := solveMCKP(p, perturbed, recQuota); ok {
			add(sel)
		}
	}

	if len(seeds) == 0 {
		add(p.BaselineSelection())
	}
	return seeds
}

func rankLoadoutEvals(evals []LoadoutEval) []LoadoutEval {
	ranked := slices.Clone(evals)
	slices.SortStableFunc(ranked, func(a, b LoadoutEval) int {
		return cmp.Or(cmp.Compare(b.MeanScore, a.MeanScore), cmp.Compare(a.SPUsed, b.SPUsed))
	})
	return ranked
}

func topSelections(ranked []LoadoutEval, limit int) []SkillSelection {
	out := make([]SkillSelection, 0, min(len(ranked), limit))
	for i := 0; i < len(ranked) && len(out) < limit; i++ {
		out = append(out, slices.Clone(ranked[i].Selection))
	}
	return out
}

func mergeElitesWithIncumbent(p *OptimizerProblem, incumbent SkillSelection, ranked []LoadoutEval, limit int) []SkillSelection {
	out := make([]SkillSelection, 0, limit)
	seen := make(map[string]bool, limit)
	incKey := p.CanonicalKey(incumbent)
	seen[incKey] = true
	out = append(out, slices.Clone(incumbent))
	for _, ev := range ranked {
		if len(out) >= limit {
			break
		}
		key := p.CanonicalKey(ev.Selection)
		if !seen[key] {
			seen[key] = true
			out = append(out, slices.Clone(ev.Selection))
		}
	}
	return out
}

func buildLocalSearchStarts(p *OptimizerProblem, incumbent SkillSelection, elites []SkillSelection, limit int) []SkillSelection {
	starts := make([]SkillSelection, 0, limit)
	seen := make(map[string]bool, limit)
	add := func(sel SkillSelection) {
		if len(starts) >= limit || sel == nil {
			return
		}
		key := p.CanonicalKey(sel)
		if !seen[key] {
			seen[key] = true
			starts = append(starts, sel)
		}
	}
	add(incumbent)
	for _, el := range elites {
		add(el)
	}
	return starts
}

// generateLSNeighbors produces up to maxNeighbors unique feasible neighbors around starts
// combining 1-swaps + refill, tier upgrades/downgrades + refill, recovery pair-moves, and
// sampled 2-swaps with mini-MCKP refill.
func generateLSNeighbors(
	p *OptimizerProblem,
	starts []SkillSelection,
	elites []SkillSelection,
	v [][]float64,
	maxNeighbors int,
	priorTried map[string]bool,
	rng *rand.Rand,
) []SkillSelection {
	var poolSwap1, poolTier, poolRecPair, poolSwap2 []SkillSelection

	for idx, start := range starts {
		isPrimary := idx == 0
		poolSwap1 = append(poolSwap1, genSwap1Neighbors(p, start, v, isPrimary)...)
		poolTier = append(poolTier, genTierNeighbors(p, start, v, isPrimary)...)
		poolRecPair = append(poolRecPair, genRecoveryPairNeighbors(p, start, v, isPrimary)...)
		poolSwap2 = append(poolSwap2, genSwap2MiniMCKPNeighbors(p, start, v, isPrimary, rng)...)
	}

	excluded := make(map[string]bool, len(elites)+maxNeighbors)
	for _, el := range elites {
		excluded[p.CanonicalKey(el)] = true
	}
	for _, st := range starts {
		excluded[p.CanonicalKey(st)] = true
	}

	neighbors := make([]SkillSelection, 0, maxNeighbors)
	pools := [...][]SkillSelection{poolRecPair, poolTier, poolSwap2, poolSwap1}
	quotas := [...]int{12, 16, 16, 19}
	cursors := [4]int{}

	takeFromPool := func(poolIdx, want int, skipPrior bool) {
		pool := pools[poolIdx]
		added := 0
		for cursors[poolIdx] < len(pool) && added < want && len(neighbors) < maxNeighbors {
			cand := pool[cursors[poolIdx]]
			cursors[poolIdx]++
			if cand == nil || !p.Feasible(cand) {
				continue
			}
			key := p.CanonicalKey(cand)
			if excluded[key] || (skipPrior && priorTried[key]) {
				continue
			}
			excluded[key] = true
			neighbors = append(neighbors, cand)
			added++
		}
	}

	// Pass 1: honor per-family quotas with fresh (untried) neighbors first
	for i := range pools {
		takeFromPool(i, quotas[i], true)
	}
	// Pass 2: spill remaining capacity round-robin across fresh neighbors
	for len(neighbors) < maxNeighbors {
		before := len(neighbors)
		for i := range pools {
			takeFromPool(i, 4, true)
		}
		if len(neighbors) == before {
			break
		}
	}
	// Pass 3: if still below maxNeighbors, allow revisiting previously tried non-elite neighbors
	if len(neighbors) < maxNeighbors {
		cursors = [4]int{}
		for len(neighbors) < maxNeighbors {
			before := len(neighbors)
			for i := range pools {
				takeFromPool(i, 4, false)
			}
			if len(neighbors) == before {
				break
			}
		}
	}
	return neighbors
}

type groupEff struct {
	g   int
	eff float64
}

type optionMove struct {
	g, t, cost int
	gain, eff  float64
}

// greedyRefill buys the highest value-per-SP feasible upgrades/additions until SP is exhausted.
// On its first step it picks the rankOffset-th best move so callers can branch refill choices.
func greedyRefill(p *OptimizerProblem, base SkillSelection, v [][]float64, skipGroups map[int]bool, rankOffset int, excludeRecovery bool) SkillSelection {
	sel := slices.Clone(base)
	firstStep := true
	for {
		rem := p.SPBudget - p.Cost(sel)
		if rem <= 0 {
			break
		}
		var moves []optionMove
		for g := range p.Groups {
			if !isFreeGroup(&p.Groups[g]) || (skipGroups != nil && skipGroups[g]) {
				continue
			}
			cur := sel[g]
			opts := p.Groups[g].Options
			for t := cur + 1; t < len(opts); t++ {
				if excludeRecovery && opts[t].Role == RoleRecovery {
					continue
				}
				cost := opts[t].Cost - opts[cur].Cost
				if cost < 0 || cost > rem {
					continue
				}
				gain := v[g][t] - v[g][cur]
				if gain <= 0 {
					continue
				}
				moves = append(moves, optionMove{
					g:    g,
					t:    t,
					cost: cost,
					gain: gain,
					eff:  gain / float64(max(cost, 1)),
				})
			}
		}
		if len(moves) == 0 {
			break
		}
		slices.SortStableFunc(moves, func(a, b optionMove) int {
			return cmp.Or(cmp.Compare(b.eff, a.eff), cmp.Compare(b.gain, a.gain), cmp.Compare(a.cost, b.cost))
		})
		pick := 0
		if firstStep && rankOffset > 0 {
			if rankOffset >= len(moves) {
				break
			}
			pick = rankOffset
		}
		firstStep = false
		sel[moves[pick].g] = moves[pick].t
	}
	return sel
}

// dropFillersToFit drops or downgrades the lowest value-loss-per-SP non-protected free groups
// until sel fits within SPBudget, returning the fitted selection and the set of modified groups.
func dropFillersToFit(p *OptimizerProblem, base SkillSelection, v [][]float64, protected map[int]bool) (SkillSelection, map[int]bool, bool) {
	sel := slices.Clone(base)
	dropped := make(map[int]bool)
	for p.Cost(sel) > p.SPBudget {
		bestG, bestT := -1, -1
		bestLossPerSP := math.Inf(1)
		bestSaved := 0
		for g := range p.Groups {
			if !isFreeGroup(&p.Groups[g]) || (protected != nil && protected[g]) || sel[g] == 0 {
				continue
			}
			cur := sel[g]
			curCost := p.Groups[g].Options[cur].Cost
			curVal := v[g][cur]
			for t := 0; t < cur; t++ {
				saved := curCost - p.Groups[g].Options[t].Cost
				if saved <= 0 {
					continue
				}
				lossPerSP := (curVal - v[g][t]) / float64(saved)
				if lossPerSP < bestLossPerSP || (lossPerSP == bestLossPerSP && saved > bestSaved) {
					bestLossPerSP = lossPerSP
					bestG, bestT = g, t
					bestSaved = saved
				}
			}
		}
		if bestG < 0 {
			return nil, nil, false
		}
		sel[bestG] = bestT
		dropped[bestG] = true
	}
	return sel, dropped, p.Feasible(sel)
}

func boughtFreeGroupsByEff(p *OptimizerProblem, sel SkillSelection, v [][]float64) []groupEff {
	var bought []groupEff
	for g := range p.Groups {
		if !isFreeGroup(&p.Groups[g]) || sel[g] == 0 {
			continue
		}
		cost := max(p.Groups[g].Options[sel[g]].Cost, 1)
		bought = append(bought, groupEff{g: g, eff: v[g][sel[g]] / float64(cost)})
	}
	slices.SortStableFunc(bought, func(a, b groupEff) int {
		return cmp.Or(cmp.Compare(a.eff, b.eff), cmp.Compare(a.g, b.g))
	})
	return bought
}

// genSwap1Neighbors drops one bought group and tries multiple greedy refill branches.
func genSwap1Neighbors(p *OptimizerProblem, sel SkillSelection, v [][]float64, isPrimary bool) []SkillSelection {
	bought := boughtFreeGroupsByEff(p, sel, v)
	maxRanks := 2
	if isPrimary {
		maxRanks = 3
	}
	var out []SkillSelection
	for _, b := range bought {
		dropped := slices.Clone(sel)
		dropped[b.g] = 0
		skip := map[int]bool{b.g: true}
		for rank := range maxRanks {
			refilled := greedyRefill(p, dropped, v, skip, rank, false)
			out = append(out, refilled)
		}
	}
	return out
}

// genTierNeighbors tries upgrading bought tiers (dropping cheap fillers to fit) and
// downgrading multi-tier selections to free SP for higher-efficiency skills.
func genTierNeighbors(p *OptimizerProblem, sel SkillSelection, v [][]float64, isPrimary bool) []SkillSelection {
	var out []SkillSelection
	maxRanks := 1
	if isPrimary {
		maxRanks = 2
	}

	// Upgrades on already-bought groups (e.g., white -> gold or single -> double circle)
	for g := range p.Groups {
		if !isFreeGroup(&p.Groups[g]) || sel[g] == 0 {
			continue
		}
		opts := p.Groups[g].Options
		for t := sel[g] + 1; t < len(opts); t++ {
			cand := slices.Clone(sel)
			cand[g] = t
			prot := map[int]bool{g: true}
			fitted, dropped, ok := dropFillersToFit(p, cand, v, prot)
			if !ok {
				continue
			}
			skip := map[int]bool{g: true}
			for dg := range dropped {
				skip[dg] = true
			}
			out = append(out, greedyRefill(p, fitted, v, skip, 0, false))
		}
	}

	// Downgrades on multi-tier bought groups (e.g., gold -> white or double -> single circle)
	for g := range p.Groups {
		if !isFreeGroup(&p.Groups[g]) || sel[g] <= 1 {
			continue
		}
		for t := sel[g] - 1; t >= 1; t-- {
			cand := slices.Clone(sel)
			cand[g] = t
			skip := map[int]bool{g: true}
			for rank := range maxRanks {
				out = append(out, greedyRefill(p, cand, v, skip, rank, false))
			}
		}
	}

	// Direct top-tier purchase of high-value unbought multi-tier groups
	var topUnbought []optionMove
	for g := range p.Groups {
		if !isFreeGroup(&p.Groups[g]) || sel[g] != 0 || len(p.Groups[g].Options) <= 2 {
			continue
		}
		t := len(p.Groups[g].Options) - 1
		cost := p.Groups[g].Options[t].Cost
		if cost <= p.SPBudget && v[g][t] > 0 {
			topUnbought = append(topUnbought, optionMove{
				g: g, t: t, cost: cost, gain: v[g][t], eff: v[g][t] / float64(max(cost, 1)),
			})
		}
	}
	slices.SortStableFunc(topUnbought, func(a, b optionMove) int {
		return cmp.Or(cmp.Compare(b.eff, a.eff), cmp.Compare(b.gain, a.gain))
	})
	limit := 3
	if isPrimary {
		limit = 6
	}
	for i := 0; i < min(len(topUnbought), limit); i++ {
		mv := topUnbought[i]
		cand := slices.Clone(sel)
		cand[mv.g] = mv.t
		prot := map[int]bool{mv.g: true}
		fitted, dropped, ok := dropFillersToFit(p, cand, v, prot)
		if !ok {
			continue
		}
		skip := map[int]bool{mv.g: true}
		for dg := range dropped {
			skip[dg] = true
		}
		out = append(out, greedyRefill(p, fitted, v, skip, 0, false))
	}

	return out
}

// genRecoveryPairNeighbors generates simultaneous +2 recovery and -2 recovery moves to cross
// stamina/full-spurt thresholds that single-skill moves cannot bridge.
func genRecoveryPairNeighbors(p *OptimizerProblem, sel SkillSelection, v [][]float64, isPrimary bool) []SkillSelection {
	var out []SkillSelection

	// Best unbought recovery options (one best tier per group)
	var addRecs []optionMove
	var boughtRecs []groupEff
	for g := range p.Groups {
		if !isFreeGroup(&p.Groups[g]) {
			continue
		}
		opts := p.Groups[g].Options
		if isRecoveryOption(p, g, sel[g]) {
			cost := max(opts[sel[g]].Cost, 1)
			boughtRecs = append(boughtRecs, groupEff{g: g, eff: v[g][sel[g]] / float64(cost)})
			continue
		}
		bestT := -1
		bestEff := math.Inf(-1)
		for t := 1; t < len(opts); t++ {
			if opts[t].Role != RoleRecovery {
				continue
			}
			eff := v[g][t] / float64(max(opts[t].Cost, 1))
			if eff > bestEff {
				bestEff = eff
				bestT = t
			}
		}
		if bestT > 0 {
			addRecs = append(addRecs, optionMove{
				g: g, t: bestT, cost: opts[bestT].Cost, gain: v[g][bestT], eff: bestEff,
			})
		}
	}

	slices.SortStableFunc(addRecs, func(a, b optionMove) int {
		return cmp.Or(cmp.Compare(b.eff, a.eff), cmp.Compare(b.gain, a.gain))
	})
	poolLim := 4
	if isPrimary {
		poolLim = 5
	}
	if len(addRecs) > poolLim {
		addRecs = addRecs[:poolLim]
	}

	// Add 2 recoveries simultaneously, dropping lowest-value fillers to fit
	for i := range addRecs {
		for j := i + 1; j < len(addRecs); j++ {
			a, b := addRecs[i], addRecs[j]
			cand := slices.Clone(sel)
			cand[a.g] = a.t
			cand[b.g] = b.t
			prot := map[int]bool{a.g: true, b.g: true}
			fitted, dropped, ok := dropFillersToFit(p, cand, v, prot)
			if !ok {
				continue
			}
			skip := map[int]bool{a.g: true, b.g: true}
			for dg := range dropped {
				skip[dg] = true
			}
			out = append(out, greedyRefill(p, fitted, v, skip, 0, false))
		}
	}

	// Drop 2 recoveries simultaneously, refilling with non-recovery high-efficiency skills
	slices.SortStableFunc(boughtRecs, func(a, b groupEff) int {
		return cmp.Or(cmp.Compare(a.eff, b.eff), cmp.Compare(a.g, b.g))
	})
	if len(boughtRecs) > poolLim {
		boughtRecs = boughtRecs[:poolLim]
	}
	maxRanks := 1
	if isPrimary {
		maxRanks = 2
	}
	for i := range boughtRecs {
		for j := i + 1; j < len(boughtRecs); j++ {
			g1, g2 := boughtRecs[i].g, boughtRecs[j].g
			cand := slices.Clone(sel)
			cand[g1] = 0
			cand[g2] = 0
			skip := map[int]bool{g1: true, g2: true}
			for rank := range maxRanks {
				out = append(out, greedyRefill(p, cand, v, skip, rank, true))
			}
		}
	}

	return out
}

// genSwap2MiniMCKPNeighbors drops pairs of bought free groups and solves exact mini-MCKP over
// the remaining unbought free groups for the freed SP budget.
func genSwap2MiniMCKPNeighbors(p *OptimizerProblem, sel SkillSelection, v [][]float64, isPrimary bool, rng *rand.Rand) []SkillSelection {
	bought := boughtFreeGroupsByEff(p, sel, v)
	if len(bought) < 2 {
		return nil
	}

	type pair struct{ g1, g2 int }
	var pairs []pair
	// Enumerate all pairs when small, otherwise sample biased toward lower-efficiency bought skills
	maxSamples := 8
	if isPrimary {
		maxSamples = 18
	}
	if len(bought)*(len(bought)-1)/2 <= maxSamples {
		for i := range bought {
			for j := i + 1; j < len(bought); j++ {
				pairs = append(pairs, pair{bought[i].g, bought[j].g})
			}
		}
	} else {
		seenPair := make(map[pair]bool, maxSamples)
		for attempt := 0; attempt < maxSamples*4 && len(pairs) < maxSamples; attempt++ {
			i := rng.IntN(len(bought))
			j := rng.IntN(len(bought) - 1)
			if j >= i {
				j++
			}
			g1, g2 := bought[i].g, bought[j].g
			if g1 > g2 {
				g1, g2 = g2, g1
			}
			pr := pair{g1, g2}
			if !seenPair[pr] {
				seenPair[pr] = true
				pairs = append(pairs, pr)
			}
		}
	}

	locks := make([]int, len(p.Groups))
	perturbed := cloneValueTable(v)
	var out []SkillSelection

	for idx, pr := range pairs {
		for g := range p.Groups {
			switch {
			case g == pr.g1 || g == pr.g2:
				locks[g] = 0
			case isFreeGroup(&p.Groups[g]) && sel[g] == 0:
				locks[g] = -1
			default:
				locks[g] = sel[g]
			}
		}
		if cand, ok := solveMCKPWithLocks(p, v, locks, -1); ok {
			out = append(out, cand)
		}
		// Also try a mildly jittered mini-MCKP solve on alternate pairs for extra diversity
		if idx%2 == 1 {
			for g := range v {
				perturbed[g][0] = 0
				for t := 1; t < len(v[g]); t++ {
					perturbed[g][t] = v[g][t] * (1.0 + rng.NormFloat64()*0.15)
				}
			}
			if cand, ok := solveMCKPWithLocks(p, perturbed, locks, -1); ok {
				out = append(out, cand)
			}
		}
	}
	return out
}
