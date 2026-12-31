package racesim

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"time"
)

const (
	// Cap total surrogate features so Cholesky factorization stays fast (<3 ms in pure Go)
	maxSurrogateFeatures = 220
	// Base PCG stream for StrategySurrogateBO search lobbies, distinct from VerifyStream
	surrogateStreamBase uint64 = 0x53424F00
)

var (
	_ OptimizerStrategy = StrategySurrogateBO{}

	errNotPositiveDefinite = errors.New("surrogate matrix is not positive definite")
)

// StrategySurrogateBO performs Sequential Model-Based Optimization (SMBO) with a mechanism-guided
// pairwise-interaction Bayesian Ridge surrogate, exact Thompson Sampling, and fast quadratic
// multiple-choice knapsack solving.
type StrategySurrogateBO struct{}

// Name returns the display name of the strategy
func (StrategySurrogateBO) Name() string { return "Interaction Surrogate BO" }

type surrogatePresetConfig struct {
	initLobbies       int
	initBatchSize     int
	activeRounds      int
	activeBatchSize   int
	activeLobbies     int
	activeFullCourses bool
}

func surrogatePreset(preset OptimizePreset) surrogatePresetConfig {
	switch preset {
	case PresetQuick:
		return surrogatePresetConfig{
			initLobbies:       6,
			initBatchSize:     48,
			activeRounds:      2,
			activeBatchSize:   48,
			activeLobbies:     8,
			activeFullCourses: false,
		}
	case PresetThorough:
		return surrogatePresetConfig{
			initLobbies:       8,
			initBatchSize:     80,
			activeRounds:      6,
			activeBatchSize:   64,
			activeLobbies:     8,
			activeFullCourses: true,
		}
	default: // PresetBalanced
		return surrogatePresetConfig{
			initLobbies:       8,
			initBatchSize:     64,
			activeRounds:      4,
			activeBatchSize:   64,
			activeLobbies:     8,
			activeFullCourses: true,
		}
	}
}

func surrogateStopped(stop *atomic.Bool) bool {
	return stop != nil && stop.Load()
}

// Optimize runs single-skill screening, space-filling initialization, active Bayesian Ridge +
// Thompson Sampling rounds, and disjoint finalist verification.
func (s StrategySurrogateBO) Optimize(ctx *OptimizeContext) (OptimizeResult, error) {
	started := time.Now()
	p := ctx.Problem
	preset := surrogatePreset(ctx.Preset)
	rng := rand.New(rand.NewPCG(uint64(ctx.Seed)^0x9E3779B97F4A7C15, surrogateStreamBase))
	base := p.BaselineSelection()

	if surrogateStopped(ctx.Stop) {
		return OptimizeResult{}, ErrOptimizeStopped
	}

	reportProgress := func(stage string, bestScore float64) {
		if ctx.Progress != nil {
			ctx.Progress(OptimizeProgress{
				Stage:          stage,
				RacesSimulated: ctx.Eval.RacesSimulated(),
				CurrentBest:    bestScore,
				Elapsed:        time.Since(started),
			})
		}
	}

	// Count free groups; if nothing is purchasable or pins exceed budget, verify baseline directly.
	freeCount := 0
	for g := range p.Groups {
		if !p.Groups[g].Excluded && p.Groups[g].PinnedOption < 0 && len(p.Groups[g].Options) > 1 {
			freeCount++
		}
	}
	if freeCount == 0 || !p.Feasible(base) {
		return p.VerifyFinalists(ctx, nil, nil, s.Name(), started)
	}

	// Round 0a: single-skill screening on subset lobbies
	reportProgress("screen", 0)
	screenLobbies := ctx.Eval.BuildLobbies(preset.initLobbies, surrogateStreamBase+1)
	marginals, err := ctx.Eval.ScreenSingleSkills(screenLobbies)
	if err != nil {
		return OptimizeResult{}, err
	}
	if surrogateStopped(ctx.Stop) {
		return OptimizeResult{}, ErrOptimizeStopped
	}

	screenTrials := countLobbyTrials(screenLobbies)
	observations := make([]surrogateObs, 0, len(marginals)+preset.initBatchSize+preset.activeRounds*preset.activeBatchSize+16)
	observations = append(observations, surrogateObs{
		Sel:    slices.Clone(base),
		Delta:  0,
		Trials: screenTrials,
	})
	for _, m := range marginals {
		sel := slices.Clone(base)
		sel[m.GroupIdx] = m.OptIdx
		observations = append(observations, surrogateObs{
			Sel:    sel,
			Delta:  m.MeanDelta,
			Trials: screenTrials,
		})
	}

	archive := newSurrogateArchive(p)
	// Seed archive with feasible single-skill selections that beat baseline
	for _, m := range marginals {
		sel := slices.Clone(base)
		sel[m.GroupIdx] = m.OptIdx
		if p.Feasible(sel) {
			archive.Record(sel, m.MeanDelta, screenTrials)
		}
	}

	// Round 0b: diverse space-filling maximal loadouts evaluated in one CRN batch with baseline
	reportProgress("init", 0)
	initLobbies := ctx.Eval.BuildLobbies(preset.initLobbies, surrogateStreamBase+2)
	initBatch := generateSpaceFillingBatch(p, marginals, preset.initBatchSize, rng)
	initEvals, err := ctx.Eval.Evaluate(initBatch, initLobbies, false)
	if err != nil {
		return OptimizeResult{}, err
	}
	if surrogateStopped(ctx.Stop) {
		return OptimizeResult{}, ErrOptimizeStopped
	}

	initTrials := countLobbyTrials(initLobbies)
	baseEval := &initEvals[0]
	baseSpurtWeighted := baseEval.FullSpurtRate * float64(initTrials)
	baseHPOutWeighted := baseEval.HPOutRate * float64(initTrials)
	baseTotalTrials := initTrials

	for i := range initBatch {
		delta := initEvals[i].MeanScore - baseEval.MeanScore
		observations = append(observations, surrogateObs{
			Sel:    slices.Clone(initBatch[i]),
			Delta:  delta,
			Trials: initTrials,
		})
		if i > 0 && p.Feasible(initBatch[i]) {
			archive.Record(initBatch[i], delta, initTrials)
		}
	}

	baseFullSpurt := baseSpurtWeighted / float64(baseTotalTrials)
	baseHPOut := baseHPOutWeighted / float64(baseTotalTrials)
	fm := buildSurrogateFeatureMap(p, marginals, baseFullSpurt, baseHPOut)

	// Active rounds 1..R
	var model *bayesianRidge
	lastRoundBest := slices.Clone(base)
	lastBaseScore := baseEval.MeanScore

	for round := 1; round <= preset.activeRounds; round++ {
		if surrogateStopped(ctx.Stop) {
			return OptimizeResult{}, ErrOptimizeStopped
		}

		// Update HP cliff severity from pooled baseline diagnostics
		fm.HPCliffSeverity = computeHPCliffSeverity(
			baseSpurtWeighted/float64(baseTotalTrials),
			baseHPOutWeighted/float64(baseTotalTrials),
		)
		model = fitSurrogateOnObservations(fm, observations, initTrials)

		bestDelta := 0.0
		if top := archive.Top(1); len(top) > 0 && top[0].EmpiricalDelta() > 0 {
			bestDelta = top[0].EmpiricalDelta()
		}
		reportProgress(fmt.Sprintf("round %d/%d", round, preset.activeRounds), lastBaseScore+bestDelta)

		batch := proposeActiveBatch(fm, model, archive, preset.activeBatchSize, rng)
		numLobbies := preset.activeLobbies
		if preset.activeFullCourses {
			numLobbies = max(len(p.Courses), preset.activeLobbies)
		}
		lobbies := ctx.Eval.BuildLobbies(numLobbies, surrogateStreamBase+10+uint64(round))
		evals, err := ctx.Eval.Evaluate(batch, lobbies, false)
		if err != nil {
			return OptimizeResult{}, err
		}
		if surrogateStopped(ctx.Stop) {
			return OptimizeResult{}, ErrOptimizeStopped
		}

		roundTrials := countLobbyTrials(lobbies)
		roundBase := &evals[0]
		lastBaseScore = roundBase.MeanScore
		baseSpurtWeighted += roundBase.FullSpurtRate * float64(roundTrials)
		baseHPOutWeighted += roundBase.HPOutRate * float64(roundTrials)
		baseTotalTrials += roundTrials

		bestRoundDelta := math.Inf(-1)
		for i := range batch {
			delta := evals[i].MeanScore - roundBase.MeanScore
			observations = append(observations, surrogateObs{
				Sel:    slices.Clone(batch[i]),
				Delta:  delta,
				Trials: roundTrials,
			})
			if i > 0 && p.Feasible(batch[i]) {
				archive.Record(batch[i], delta, roundTrials)
				if delta > bestRoundDelta {
					bestRoundDelta = delta
					lastRoundBest = slices.Clone(batch[i])
				}
			}
		}
	}

	// Refit surrogate on all observations to obtain the final posterior-mean argmax
	fm.HPCliffSeverity = computeHPCliffSeverity(
		baseSpurtWeighted/float64(baseTotalTrials),
		baseHPOutWeighted/float64(baseTotalTrials),
	)
	model = fitSurrogateOnObservations(fm, observations, initTrials)
	posteriorBest := solveQuadraticMCKP(fm, model.Weights, rng)

	// Assemble up to MaxVerifyFinalists distinct feasible finalists
	finalists := make([]SkillSelection, 0, MaxVerifyFinalists)
	seen := map[string]bool{p.CanonicalKey(base): true}
	addFinalist := func(sel SkillSelection) {
		if len(finalists) >= MaxVerifyFinalists || !p.Feasible(sel) {
			return
		}
		key := p.CanonicalKey(sel)
		if seen[key] {
			return
		}
		seen[key] = true
		finalists = append(finalists, slices.Clone(sel))
	}

	// Combine top empirical elites, final posterior-mean optimum, and last-round winner
	topElites := archive.Top(MaxVerifyFinalists)
	for i := 0; i < min(len(topElites), MaxVerifyFinalists-2); i++ {
		addFinalist(topElites[i].Sel)
	}
	addFinalist(posteriorBest)
	addFinalist(lastRoundBest)
	for _, entry := range topElites {
		addFinalist(entry.Sel)
	}
	if len(finalists) < MaxVerifyFinalists {
		for _, neighbor := range topSurrogateNeighbors(fm, model.Weights, posteriorBest, MaxVerifyFinalists) {
			addFinalist(neighbor)
		}
	}

	return p.VerifyFinalists(ctx, finalists, marginals, s.Name(), started)
}

func countLobbyTrials(lobbies []H2HLobby) int {
	n := 0
	for i := range lobbies {
		n += len(lobbies[i].Seeds)
	}
	return max(n, 1)
}

func computeHPCliffSeverity(fullSpurtRate, hpOutRate float64) float64 {
	if fullSpurtRate >= 0.95 && hpOutRate <= 0.02 {
		return 0
	}
	s := max(0.0, (0.95-fullSpurtRate)/0.50) + max(0.0, hpOutRate)
	return min(1.0, s)
}

// --- Empirical Archive ---

type surrogateObs struct {
	Sel    SkillSelection
	Delta  float64
	Trials int
}

type surrogateArchiveEntry struct {
	Sel              SkillSelection
	WeightedDeltaSum float64
	TotalTrials      int
	SPUsed           int
}

func (e *surrogateArchiveEntry) EmpiricalDelta() float64 {
	if e.TotalTrials <= 0 {
		return 0
	}
	return e.WeightedDeltaSum / float64(e.TotalTrials)
}

type surrogateArchive struct {
	problem *OptimizerProblem
	entries map[string]*surrogateArchiveEntry
}

func newSurrogateArchive(p *OptimizerProblem) *surrogateArchive {
	return &surrogateArchive{
		problem: p,
		entries: make(map[string]*surrogateArchiveEntry),
	}
}

func (a *surrogateArchive) Record(sel SkillSelection, delta float64, trials int) {
	key := a.problem.CanonicalKey(sel)
	entry, ok := a.entries[key]
	if !ok {
		entry = &surrogateArchiveEntry{
			Sel:    slices.Clone(sel),
			SPUsed: a.problem.Cost(sel),
		}
		a.entries[key] = entry
	}
	entry.WeightedDeltaSum += delta * float64(trials)
	entry.TotalTrials += trials
}

func (a *surrogateArchive) Top(k int) []*surrogateArchiveEntry {
	all := make([]*surrogateArchiveEntry, 0, len(a.entries))
	for _, entry := range a.entries {
		all = append(all, entry)
	}
	slices.SortStableFunc(all, func(x, y *surrogateArchiveEntry) int {
		return cmp.Or(
			cmp.Compare(y.EmpiricalDelta(), x.EmpiricalDelta()),
			cmp.Compare(y.TotalTrials, x.TotalTrials),
			cmp.Compare(x.SPUsed, y.SPUsed),
		)
	})
	if len(all) > k {
		all = all[:k]
	}
	return all
}

// --- Mechanism-Guided Feature Map ---

type surrogateMainOpt struct {
	GroupIdx int
	OptIdx   int
	Cost     int
	Role     SkillRole
	Rarity   int
}

type surrogatePair struct {
	MainA      int
	MainB      int
	IsRecovery bool
}

type surrogateAdjEdge struct {
	OtherGroup int
	OtherOpt   int
	FeatIdx    int
}

// surrogateFeatureMap maps a SkillSelection to a fixed feature vector containing:
// intercept, main-effect indicators per free purchasable option, 3-piece recovery-count cliff
// basis + gold count + total skill count, and mechanism-guided pairwise interaction indicators.
type surrogateFeatureMap struct {
	Problem   *OptimizerProblem
	FreeGroup []int
	MainIdx   [][]int // MainIdx[g][o] = feature index in [1..M], or -1 if option 0 / fixed
	MainOpts  []surrogateMainOpt

	CliffBase int
	PairBase  int
	NumFeats  int

	Pairs []surrogatePair
	Adj   [][]surrogateAdjEdge // Adj[m] lists pairwise interactions incident to MainOpts[m]

	HPCliffSeverity float64
}

func buildSurrogateFeatureMap(p *OptimizerProblem, marginals []SingleSkillMarginal, baseFullSpurt, baseHPOut float64) *surrogateFeatureMap {
	fm := &surrogateFeatureMap{
		Problem:         p,
		MainIdx:         make([][]int, len(p.Groups)),
		HPCliffSeverity: computeHPCliffSeverity(baseFullSpurt, baseHPOut),
	}

	marginalByKey := make(map[[2]int]SingleSkillMarginal, len(marginals))
	for _, m := range marginals {
		marginalByKey[[2]int{m.GroupIdx, m.OptIdx}] = m
	}

	for g := range p.Groups {
		grp := &p.Groups[g]
		fm.MainIdx[g] = make([]int, len(grp.Options))
		for o := range grp.Options {
			fm.MainIdx[g][o] = -1
		}
		if grp.Excluded || grp.PinnedOption >= 0 || len(grp.Options) <= 1 {
			continue
		}
		fm.FreeGroup = append(fm.FreeGroup, g)
		for o := 1; o < len(grp.Options); o++ {
			opt := &grp.Options[o]
			fm.MainIdx[g][o] = 1 + len(fm.MainOpts)
			fm.MainOpts = append(fm.MainOpts, surrogateMainOpt{
				GroupIdx: g,
				OptIdx:   o,
				Cost:     opt.Cost,
				Role:     opt.Role,
				Rarity:   opt.Rarity,
			})
		}
	}

	fm.CliffBase = 1 + len(fm.MainOpts)
	fm.PairBase = fm.CliffBase + 5
	pairBudget := max(0, maxSurrogateFeatures-fm.PairBase)

	// Rank options within each mechanism role using screening marginals
	rankVal := func(mIdx int) float64 {
		mo := fm.MainOpts[mIdx]
		if m, ok := marginalByKey[[2]int{mo.GroupIdx, mo.OptIdx}]; ok {
			score := max(0.0, m.ScorePerSP)*100.0 + m.MeanDelta
			if mo.Role == RoleRecovery {
				score += m.FullSpurtDelta * 2000.0
			}
			return score
		}
		return float64(mo.Rarity*100) - float64(mo.Cost)*0.1
	}

	var recOpts, speedOpts, accelOpts, allOpts []int
	for m := range fm.MainOpts {
		allOpts = append(allOpts, m)
		switch fm.MainOpts[m].Role {
		case RoleRecovery:
			recOpts = append(recOpts, m)
		case RoleSpeed:
			speedOpts = append(speedOpts, m)
		case RoleAccel:
			accelOpts = append(accelOpts, m)
		}
	}
	sortRoleOpts := func(opts []int) {
		slices.SortStableFunc(opts, func(a, b int) int {
			return cmp.Or(
				cmp.Compare(rankVal(b), rankVal(a)),
				cmp.Compare(fm.MainOpts[b].Rarity, fm.MainOpts[a].Rarity),
				cmp.Compare(fm.MainOpts[a].Cost, fm.MainOpts[b].Cost),
				cmp.Compare(a, b),
			)
		})
	}
	sortRoleOpts(recOpts)
	sortRoleOpts(speedOpts)
	sortRoleOpts(accelOpts)
	sortRoleOpts(allOpts)

	// Build candidate pairs in each mechanism category
	seenPair := make(map[[2]int]bool, pairBudget)
	addPair := func(a, b int, isRec bool, limit int) int {
		if len(fm.Pairs) >= pairBudget || limit <= 0 {
			return 0
		}
		if fm.MainOpts[a].GroupIdx == fm.MainOpts[b].GroupIdx {
			return 0
		}
		if a > b {
			a, b = b, a
		}
		key := [2]int{a, b}
		if seenPair[key] {
			return 0
		}
		seenPair[key] = true
		fm.Pairs = append(fm.Pairs, surrogatePair{MainA: a, MainB: b, IsRecovery: isRec})
		return 1
	}

	collectWithin := func(opts []int, isRec bool, quota int) {
		added := 0
		for i := 0; i < len(opts) && added < quota; i++ {
			for j := i + 1; j < len(opts) && added < quota; j++ {
				added += addPair(opts[i], opts[j], isRec, quota-added)
			}
		}
	}
	collectCross := func(optsA, optsB []int, isRec bool, quota int) {
		added := 0
		// Traverse diagonals (i+j) so top-ranked items from both roles pair first
		maxSum := len(optsA) + len(optsB) - 2
		for s := 0; s <= maxSum && added < quota; s++ {
			iStart := max(0, s-(len(optsB)-1))
			iEnd := min(len(optsA)-1, s)
			for i := iStart; i <= iEnd && added < quota; i++ {
				j := s - i
				added += addPair(optsA[i], optsB[j], isRec, quota-added)
			}
		}
	}

	if pairBudget > 0 {
		if len(recOpts)+len(speedOpts)+len(accelOpts) == 0 {
			// Fallback for synthetic problems without annotated skill roles
			collectWithin(allOpts, false, pairBudget)
		} else {
			var qRR, qRS, qRA, qSS, qAA int
			if fm.HPCliffSeverity > 0 {
				qRR = (pairBudget * 35) / 100
				qRS = (pairBudget * 25) / 100
				qRA = (pairBudget * 15) / 100
				qSS = (pairBudget * 15) / 100
				qAA = pairBudget - qRR - qRS - qRA - qSS
			} else {
				qRR = (pairBudget * 15) / 100
				qRS = (pairBudget * 15) / 100
				qRA = (pairBudget * 10) / 100
				qSS = (pairBudget * 35) / 100
				qAA = pairBudget - qRR - qRS - qRA - qSS
			}

			// First pass: allocate each category up to its quota
			collectWithin(recOpts, true, qRR)
			collectCross(recOpts, speedOpts, true, qRS)
			collectCross(recOpts, accelOpts, true, qRA)
			collectWithin(speedOpts, false, qSS)
			collectWithin(accelOpts, false, qAA)

			// Second pass: spill unused budget into remaining mechanism pairs
			if rem := pairBudget - len(fm.Pairs); rem > 0 {
				if fm.HPCliffSeverity > 0 {
					collectWithin(recOpts, true, rem)
					collectCross(recOpts, speedOpts, true, pairBudget-len(fm.Pairs))
					collectCross(recOpts, accelOpts, true, pairBudget-len(fm.Pairs))
					collectWithin(speedOpts, false, pairBudget-len(fm.Pairs))
					collectWithin(accelOpts, false, pairBudget-len(fm.Pairs))
				} else {
					collectWithin(speedOpts, false, rem)
					collectWithin(accelOpts, false, pairBudget-len(fm.Pairs))
					collectCross(recOpts, speedOpts, true, pairBudget-len(fm.Pairs))
					collectCross(recOpts, accelOpts, true, pairBudget-len(fm.Pairs))
					collectWithin(recOpts, true, pairBudget-len(fm.Pairs))
				}
			}
		}
	}

	fm.NumFeats = fm.PairBase + len(fm.Pairs)
	fm.Adj = make([][]surrogateAdjEdge, len(fm.MainOpts))
	for k, pair := range fm.Pairs {
		featIdx := fm.PairBase + k
		a := fm.MainOpts[pair.MainA]
		b := fm.MainOpts[pair.MainB]
		fm.Adj[pair.MainA] = append(fm.Adj[pair.MainA], surrogateAdjEdge{
			OtherGroup: b.GroupIdx,
			OtherOpt:   b.OptIdx,
			FeatIdx:    featIdx,
		})
		fm.Adj[pair.MainB] = append(fm.Adj[pair.MainB], surrogateAdjEdge{
			OtherGroup: a.GroupIdx,
			OtherOpt:   a.OptIdx,
			FeatIdx:    featIdx,
		})
	}
	return fm
}

// PriorLambdas returns per-feature Ridge regularization penalties: light on intercept/main/cliff
// terms, heavier on pairwise interactions, loosened for recovery terms when HP cliff is active.
func (fm *surrogateFeatureMap) PriorLambdas() []float64 {
	lambdas := make([]float64, fm.NumFeats)
	lambdas[0] = 1e-3 // intercept
	for m := range fm.MainOpts {
		lambdas[1+m] = 0.5
	}
	recScale := 1.0 / (1.0 + fm.HPCliffSeverity)
	lambdas[fm.CliffBase+0] = 0.75 * recScale // min(rec, 1)
	lambdas[fm.CliffBase+1] = 0.75 * recScale // min(rec, 2)
	lambdas[fm.CliffBase+2] = 0.75 * recScale // max(0, rec-2)
	lambdas[fm.CliffBase+3] = 2.0             // goldCount
	lambdas[fm.CliffBase+4] = 2.0             // totalSkillCount
	for k, pair := range fm.Pairs {
		if pair.IsRecovery {
			lambdas[fm.PairBase+k] = 4.0 * recScale
		} else {
			lambdas[fm.PairBase+k] = 4.0
		}
	}
	return lambdas
}

// Encode writes phi(sel) into dst (which must have length >= fm.NumFeats).
func (fm *surrogateFeatureMap) Encode(sel SkillSelection, dst []float64) {
	clear(dst[:fm.NumFeats])
	dst[0] = 1.0
	rec, gold, total := 0, 0, 0
	for g, o := range sel {
		if o <= 0 {
			continue
		}
		opt := &fm.Problem.Groups[g].Options[o]
		if opt.Role == RoleRecovery {
			rec++
		}
		if opt.Rarity >= 2 {
			gold++
		}
		total++
		if idx := fm.MainIdx[g][o]; idx >= 0 {
			dst[idx] = 1.0
		}
	}
	cb := fm.CliffBase
	dst[cb+0] = float64(min(rec, 1))
	dst[cb+1] = float64(min(rec, 2))
	dst[cb+2] = float64(max(0, rec-2))
	dst[cb+3] = float64(gold)
	dst[cb+4] = float64(total)
	for k, pair := range fm.Pairs {
		a := fm.MainOpts[pair.MainA]
		b := fm.MainOpts[pair.MainB]
		if sel[a.GroupIdx] == a.OptIdx && sel[b.GroupIdx] == b.OptIdx {
			dst[fm.PairBase+k] = 1.0
		}
	}
}

func (fm *surrogateFeatureMap) aggScore(w []float64, rec, gold, total int) float64 {
	cb := fm.CliffBase
	return w[cb]*float64(min(rec, 1)) +
		w[cb+1]*float64(min(rec, 2)) +
		w[cb+2]*float64(max(0, rec-2)) +
		w[cb+3]*float64(gold) +
		w[cb+4]*float64(total)
}

// Score computes w^T phi(sel) directly without allocating a feature vector.
func (fm *surrogateFeatureMap) Score(w []float64, sel SkillSelection) float64 {
	sum := w[0]
	rec, gold, total := 0, 0, 0
	for g, o := range sel {
		if o <= 0 {
			continue
		}
		opt := &fm.Problem.Groups[g].Options[o]
		if opt.Role == RoleRecovery {
			rec++
		}
		if opt.Rarity >= 2 {
			gold++
		}
		total++
		if idx := fm.MainIdx[g][o]; idx >= 0 {
			sum += w[idx]
		}
	}
	sum += fm.aggScore(w, rec, gold, total)
	for k, pair := range fm.Pairs {
		a := fm.MainOpts[pair.MainA]
		b := fm.MainOpts[pair.MainB]
		if sel[a.GroupIdx] == a.OptIdx && sel[b.GroupIdx] == b.OptIdx {
			sum += w[fm.PairBase+k]
		}
	}
	return sum
}

// --- Pure-Go Cholesky Bayesian Ridge Regression ---

// bayesianRidge holds the posterior of weighted Bayesian Ridge regression:
// A = X^T W X + diag(lambda) = L L^T, w_hat = A^{-1} X^T W y.
type bayesianRidge struct {
	Dim     int
	Weights []float64
	L       []float64 // row-major lower-triangular Cholesky factor (Dim x Dim)
	Sigma   float64
	EffDF   float64
}

func fitBayesianRidge(X [][]float64, y, obsWeights, lambdas []float64) (*bayesianRidge, error) {
	d := len(lambdas)
	if d == 0 {
		return nil, errors.New("bayesian ridge: zero features")
	}
	n := len(X)
	if len(y) != n {
		return nil, errors.New("bayesian ridge: X and y length mismatch")
	}

	a := make([]float64, d*d)
	b := make([]float64, d)

	// Accumulate X^T W X (lower triangle) and X^T W y, skipping zero entries in sparse rows
	nz := make([]int, 0, d)
	for i := range n {
		row := X[i]
		w := 1.0
		if obsWeights != nil && i < len(obsWeights) && obsWeights[i] > 0 {
			w = obsWeights[i]
		}
		wy := w * y[i]
		nz = nz[:0]
		for j := range d {
			if row[j] != 0 {
				nz = append(nz, j)
			}
		}
		for _, j := range nz {
			xj := row[j]
			b[j] += xj * wy
			wxj := w * xj
			base := j * d
			for _, k := range nz {
				if k > j {
					break
				}
				a[base+k] += wxj * row[k]
			}
		}
	}

	for j := range d {
		lam := lambdas[j]
		if lam < 1e-9 {
			lam = 1e-9
		}
		a[j*d+j] += lam
	}

	var (
		l   []float64
		err error
	)
	for _, jitter := range []float64{0, 1e-8, 1e-6, 1e-4, 1e-2} {
		if jitter > 0 {
			for j := range d {
				a[j*d+j] += jitter
			}
		}
		l, err = choleskyDecompose(a, d)
		if err == nil {
			break
		}
	}
	if err != nil {
		return nil, err
	}

	u := solveLower(l, b, d)
	wHat := solveUpperT(l, u, d)

	// Effective degrees of freedom: effDF = d - sum_j lambda_j * (A^{-1})_{jj}
	diagInv := diagInvFromCholesky(l, d)
	penaltyTrace := 0.0
	for j := range d {
		penaltyTrace += max(lambdas[j], 1e-9) * diagInv[j]
	}
	effDF := max(0.0, float64(d)-penaltyTrace)

	// Weighted residual sum of squares
	rss := 0.0
	for i := range n {
		row := X[i]
		pred := 0.0
		for j := range d {
			if row[j] != 0 {
				pred += row[j] * wHat[j]
			}
		}
		res := y[i] - pred
		w := 1.0
		if obsWeights != nil && i < len(obsWeights) && obsWeights[i] > 0 {
			w = obsWeights[i]
		}
		rss += w * res * res
	}

	dof := max(1.0, float64(n)-effDF)
	sigma := math.Sqrt(max(0.0, rss/dof))

	return &bayesianRidge{
		Dim:     d,
		Weights: wHat,
		L:       l,
		Sigma:   sigma,
		EffDF:   effDF,
	}, nil
}

// SampleWeights draws w_sample = w_hat + scale * sigma * L^{-T} z with z ~ N(0, I).
func (m *bayesianRidge) SampleWeights(rng *rand.Rand, scale float64) []float64 {
	z := make([]float64, m.Dim)
	s := scale * m.Sigma
	for j := range m.Dim {
		z[j] = s * rng.NormFloat64()
	}
	delta := solveUpperT(m.L, z, m.Dim)
	out := make([]float64, m.Dim)
	for j := range m.Dim {
		out[j] = m.Weights[j] + delta[j]
	}
	return out
}

// Predict returns the posterior predictive mean and epistemic standard deviation at phi.
func (m *bayesianRidge) Predict(phi []float64) (mean, std float64) {
	for j := range m.Dim {
		mean += m.Weights[j] * phi[j]
	}
	v := solveLower(m.L, phi, m.Dim)
	normSq := 0.0
	for j := range m.Dim {
		normSq += v[j] * v[j]
	}
	return mean, m.Sigma * math.Sqrt(max(0.0, normSq))
}

func choleskyDecompose(a []float64, n int) ([]float64, error) {
	l := make([]float64, n*n)
	for i := range n {
		rowI := l[i*n:]
		for j := range i + 1 {
			rowJ := l[j*n:]
			sum := a[i*n+j]
			for k := range j {
				sum -= rowI[k] * rowJ[k]
			}
			if i == j {
				if sum <= 1e-12 || math.IsNaN(sum) || math.IsInf(sum, 0) {
					return nil, errNotPositiveDefinite
				}
				rowI[j] = math.Sqrt(sum)
			} else {
				rowI[j] = sum / rowJ[j]
			}
		}
	}
	return l, nil
}

func solveLower(l, b []float64, n int) []float64 {
	x := make([]float64, n)
	for i := range n {
		row := l[i*n:]
		sum := b[i]
		for k := range i {
			sum -= row[k] * x[k]
		}
		x[i] = sum / row[i]
	}
	return x
}

func solveUpperT(l, b []float64, n int) []float64 {
	x := make([]float64, n)
	for i := n - 1; i >= 0; i-- {
		sum := b[i]
		for k := i + 1; k < n; k++ {
			sum -= l[k*n+i] * x[k]
		}
		x[i] = sum / l[i*n+i]
	}
	return x
}

func diagInvFromCholesky(l []float64, n int) []float64 {
	diag := make([]float64, n)
	col := make([]float64, n)
	for j := range n {
		col[j] = 1.0 / l[j*n+j]
		sumSq := col[j] * col[j]
		for i := j + 1; i < n; i++ {
			row := l[i*n:]
			s := 0.0
			for k := j; k < i; k++ {
				s -= row[k] * col[k]
			}
			v := s / row[i]
			col[i] = v
			sumSq += v * v
		}
		diag[j] = sumSq
	}
	return diag
}

func fitSurrogateOnObservations(fm *surrogateFeatureMap, obs []surrogateObs, refTrials int) *bayesianRidge {
	n := len(obs)
	X := make([][]float64, n)
	y := make([]float64, n)
	weights := make([]float64, n)
	buf := make([]float64, n*fm.NumFeats)
	ref := float64(max(refTrials, 1))
	for i := range n {
		row := buf[i*fm.NumFeats : (i+1)*fm.NumFeats]
		fm.Encode(obs[i].Sel, row)
		X[i] = row
		y[i] = obs[i].Delta
		weights[i] = float64(max(obs[i].Trials, 1)) / ref
	}
	model, err := fitBayesianRidge(X, y, weights, fm.PriorLambdas())
	if err != nil {
		// Degenerate fallback: zero weights with prior identity covariance
		lam := fm.PriorLambdas()
		l := make([]float64, fm.NumFeats*fm.NumFeats)
		for j := range fm.NumFeats {
			l[j*fm.NumFeats+j] = math.Sqrt(max(lam[j], 1e-6))
		}
		return &bayesianRidge{
			Dim:     fm.NumFeats,
			Weights: make([]float64, fm.NumFeats),
			L:       l,
			Sigma:   100.0,
		}
	}
	return model
}

// --- Fast Quadratic Multiple-Choice Knapsack Solver ---

type qmkpState struct {
	fm    *surrogateFeatureMap
	w     []float64
	sel   SkillSelection
	cost  int
	rec   int
	gold  int
	total int
	score float64
}

func newQMKPState(fm *surrogateFeatureMap, w []float64, sel SkillSelection) qmkpState {
	st := qmkpState{
		fm:  fm,
		w:   w,
		sel: slices.Clone(sel),
	}
	for g, o := range st.sel {
		opt := &fm.Problem.Groups[g].Options[o]
		st.cost += opt.Cost
		if o > 0 {
			if opt.Role == RoleRecovery {
				st.rec++
			}
			if opt.Rarity >= 2 {
				st.gold++
			}
			st.total++
		}
	}
	st.score = fm.Score(w, st.sel)
	return st
}

// moveDelta returns the exact change in w^T phi(sel) and cost for changing free group g to newOpt.
func (st *qmkpState) moveDelta(g, newOpt int) (deltaScore float64, deltaCost int) {
	oldOpt := st.sel[g]
	if oldOpt == newOpt {
		return 0, 0
	}
	grp := &st.fm.Problem.Groups[g]
	oldO := &grp.Options[oldOpt]
	newO := &grp.Options[newOpt]
	deltaCost = newO.Cost - oldO.Cost

	newRec, newGold, newTotal := st.rec, st.gold, st.total
	if oldOpt > 0 {
		if oldO.Role == RoleRecovery {
			newRec--
		}
		if oldO.Rarity >= 2 {
			newGold--
		}
		newTotal--
		if idx := st.fm.MainIdx[g][oldOpt]; idx >= 0 {
			deltaScore -= st.w[idx]
			for _, edge := range st.fm.Adj[idx-1] {
				if st.sel[edge.OtherGroup] == edge.OtherOpt {
					deltaScore -= st.w[edge.FeatIdx]
				}
			}
		}
	}
	if newOpt > 0 {
		if newO.Role == RoleRecovery {
			newRec++
		}
		if newO.Rarity >= 2 {
			newGold++
		}
		newTotal++
		if idx := st.fm.MainIdx[g][newOpt]; idx >= 0 {
			deltaScore += st.w[idx]
			for _, edge := range st.fm.Adj[idx-1] {
				if st.sel[edge.OtherGroup] == edge.OtherOpt {
					deltaScore += st.w[edge.FeatIdx]
				}
			}
		}
	}
	deltaScore += st.fm.aggScore(st.w, newRec, newGold, newTotal) - st.fm.aggScore(st.w, st.rec, st.gold, st.total)
	return deltaScore, deltaCost
}

func (st *qmkpState) apply(g, newOpt int, deltaScore float64, deltaCost int) {
	oldOpt := st.sel[g]
	if oldOpt == newOpt {
		return
	}
	grp := &st.fm.Problem.Groups[g]
	if oldOpt > 0 {
		oldO := &grp.Options[oldOpt]
		if oldO.Role == RoleRecovery {
			st.rec--
		}
		if oldO.Rarity >= 2 {
			st.gold--
		}
		st.total--
	}
	if newOpt > 0 {
		newO := &grp.Options[newOpt]
		if newO.Role == RoleRecovery {
			st.rec++
		}
		if newO.Rarity >= 2 {
			st.gold++
		}
		st.total++
	}
	st.sel[g] = newOpt
	st.cost += deltaCost
	st.score += deltaScore
}

func (st *qmkpState) greedyFill(rng *rand.Rand, noiseScale float64) {
	budget := st.fm.Problem.SPBudget
	for {
		bestG, bestO := -1, -1
		bestRatio := 0.0
		bestDelta := 0.0
		bestDCost := 0
		for _, g := range st.fm.FreeGroup {
			cur := st.sel[g]
			opts := st.fm.Problem.Groups[g].Options
			for o := cur + 1; o < len(opts); o++ {
				ds, dc := st.moveDelta(g, o)
				if st.cost+dc > budget || ds <= 0 {
					continue
				}
				ratio := ds / float64(max(dc, 1))
				if noiseScale > 0 {
					ratio *= math.Max(0.1, 1.0+noiseScale*rng.NormFloat64())
				}
				if ratio > bestRatio {
					bestRatio = ratio
					bestG, bestO = g, o
					bestDelta, bestDCost = ds, dc
				}
			}
		}
		if bestG < 0 {
			break
		}
		st.apply(bestG, bestO, bestDelta, bestDCost)
	}
}

func (st *qmkpState) localSearch() {
	budget := st.fm.Problem.SPBudget
	free := st.fm.FreeGroup
	const eps = 1e-9

	for range 64 {
		bestDelta := eps
		bestType := 0 // 1 = single move, 2 = swap move
		bG1, bO1, bG2, bO2 := -1, -1, -1, -1
		bDC1, bDS1, bDC2, bDS2 := 0, 0.0, 0, 0.0

		// 1. All feasible single-group changes (add, drop, upgrade, downgrade)
		for _, g := range free {
			cur := st.sel[g]
			nOpts := len(st.fm.Problem.Groups[g].Options)
			for o := range nOpts {
				if o == cur {
					continue
				}
				ds, dc := st.moveDelta(g, o)
				if st.cost+dc <= budget && ds > bestDelta {
					bestDelta = ds
					bestType = 1
					bG1, bO1, bDS1, bDC1 = g, o, ds, dc
				}
			}
		}

		// 2. All feasible 1-swaps: drop/downgrade one active group, add/upgrade another
		for _, g1 := range free {
			cur1 := st.sel[g1]
			if cur1 == 0 {
				continue
			}
			for n1 := 0; n1 < cur1; n1++ {
				origScore := st.score
				ds1, dc1 := st.moveDelta(g1, n1)
				st.apply(g1, n1, ds1, dc1)
				for _, g2 := range free {
					if g2 == g1 {
						continue
					}
					cur2 := st.sel[g2]
					nOpts2 := len(st.fm.Problem.Groups[g2].Options)
					for n2 := cur2 + 1; n2 < nOpts2; n2++ {
						ds2, dc2 := st.moveDelta(g2, n2)
						if st.cost+dc2 <= budget && ds1+ds2 > bestDelta {
							bestDelta = ds1 + ds2
							bestType = 2
							bG1, bO1, bDS1, bDC1 = g1, n1, ds1, dc1
							bG2, bO2, bDS2, bDC2 = g2, n2, ds2, dc2
						}
					}
				}
				st.apply(g1, cur1, -ds1, -dc1)
				st.score = origScore
			}
		}

		// 3. Pair-addition moves for positive synergy pairs that fit in remaining SP
		for k, pair := range st.fm.Pairs {
			if st.w[st.fm.PairBase+k] <= 0 {
				continue
			}
			a := st.fm.MainOpts[pair.MainA]
			b := st.fm.MainOpts[pair.MainB]
			if st.sel[a.GroupIdx] == a.OptIdx || st.sel[b.GroupIdx] == b.OptIdx {
				continue
			}
			origScore := st.score
			oldA := st.sel[a.GroupIdx]
			ds1, dc1 := st.moveDelta(a.GroupIdx, a.OptIdx)
			st.apply(a.GroupIdx, a.OptIdx, ds1, dc1)
			ds2, dc2 := st.moveDelta(b.GroupIdx, b.OptIdx)
			if st.cost+dc2 <= budget && ds1+ds2 > bestDelta {
				bestDelta = ds1 + ds2
				bestType = 2
				bG1, bO1, bDS1, bDC1 = a.GroupIdx, a.OptIdx, ds1, dc1
				bG2, bO2, bDS2, bDC2 = b.GroupIdx, b.OptIdx, ds2, dc2
			}
			st.apply(a.GroupIdx, oldA, -ds1, -dc1)
			st.score = origScore
		}

		switch bestType {
		case 1:
			st.apply(bG1, bO1, bDS1, bDC1)
		case 2:
			st.apply(bG1, bO1, bDS1, bDC1)
			st.apply(bG2, bO2, bDS2, bDC2)
		default:
			st.score = st.fm.Score(st.w, st.sel)
			return
		}
	}
	st.score = st.fm.Score(st.w, st.sel)
}

// solveQuadraticMCKP maximizes w^T phi(x) over feasible selections using multi-start greedy
// (linear, recovery-quota, top positive-synergy pairs, and randomized greedy) plus steepest-ascent
// 1-change, tier-swap, and 1-swap local search.
func solveQuadraticMCKP(fm *surrogateFeatureMap, w []float64, rng *rand.Rand) SkillSelection {
	p := fm.Problem
	base := p.BaselineSelection()
	if !p.Feasible(base) || len(fm.FreeGroup) == 0 {
		return base
	}

	best := newQMKPState(fm, w, base)
	consider := func(st *qmkpState) {
		st.localSearch()
		if st.score > best.score || (math.Abs(st.score-best.score) <= 1e-9 && st.cost < best.cost) {
			best = *st
			best.sel = slices.Clone(st.sel)
		}
	}

	// Seed 1: deterministic incremental greedy
	s1 := newQMKPState(fm, w, base)
	s1.greedyFill(rng, 0)
	consider(&s1)

	// Seed 2: recovery-quota starts (1 and 2 recoveries) when recovery skills exist
	hasRec := false
	for _, mo := range fm.MainOpts {
		if mo.Role == RoleRecovery {
			hasRec = true
			break
		}
	}
	if hasRec {
		for _, quota := range []int{1, 2} {
			st := newQMKPState(fm, w, base)
			for range quota {
				bestG, bestO := -1, -1
				bestRatio := math.Inf(-1)
				bestDS, bestDC := 0.0, 0
				for _, g := range fm.FreeGroup {
					if st.sel[g] != 0 {
						continue
					}
					for o := 1; o < len(p.Groups[g].Options); o++ {
						if p.Groups[g].Options[o].Role != RoleRecovery {
							continue
						}
						ds, dc := st.moveDelta(g, o)
						if st.cost+dc > p.SPBudget {
							continue
						}
						ratio := ds / float64(max(dc, 1))
						if ratio > bestRatio {
							bestRatio = ratio
							bestG, bestO = g, o
							bestDS, bestDC = ds, dc
						}
					}
				}
				if bestG < 0 {
					break
				}
				st.apply(bestG, bestO, bestDS, bestDC)
			}
			st.greedyFill(rng, 0)
			consider(&st)
		}
	}

	// Seed 3: top positive-synergy pair starts (escapes linear-knapsack traps where neither
	// skill looks strong alone, or where a 2-for-2 swap is needed)
	type scoredPair struct {
		idx      int
		valPerSP float64
		totalVal float64
	}
	var posPairs []scoredPair
	baseSt := newQMKPState(fm, w, base)
	for k, pair := range fm.Pairs {
		pw := w[fm.PairBase+k]
		if pw <= 0 {
			continue
		}
		a := fm.MainOpts[pair.MainA]
		b := fm.MainOpts[pair.MainB]
		pairCost := a.Cost + b.Cost
		if baseSt.cost+pairCost > p.SPBudget {
			continue
		}
		ds1, dc1 := baseSt.moveDelta(a.GroupIdx, a.OptIdx)
		baseSt.apply(a.GroupIdx, a.OptIdx, ds1, dc1)
		ds2, _ := baseSt.moveDelta(b.GroupIdx, b.OptIdx)
		baseSt.apply(a.GroupIdx, 0, -ds1, -dc1)
		totalVal := ds1 + ds2
		posPairs = append(posPairs, scoredPair{
			idx:      k,
			valPerSP: totalVal / float64(max(pairCost, 1)),
			totalVal: totalVal,
		})
	}
	seedPair := func(pairIdx int) {
		pair := fm.Pairs[pairIdx]
		a := fm.MainOpts[pair.MainA]
		b := fm.MainOpts[pair.MainB]
		st := newQMKPState(fm, w, base)
		ds1, dc1 := st.moveDelta(a.GroupIdx, a.OptIdx)
		st.apply(a.GroupIdx, a.OptIdx, ds1, dc1)
		ds2, dc2 := st.moveDelta(b.GroupIdx, b.OptIdx)
		if st.cost+dc2 <= p.SPBudget {
			st.apply(b.GroupIdx, b.OptIdx, ds2, dc2)
			st.greedyFill(rng, 0)
			consider(&st)
		}
	}
	seededPairs := make(map[int]bool, 5)
	slices.SortStableFunc(posPairs, func(x, y scoredPair) int {
		return cmp.Compare(y.valPerSP, x.valPerSP)
	})
	for i := 0; i < min(len(posPairs), 3); i++ {
		seededPairs[posPairs[i].idx] = true
		seedPair(posPairs[i].idx)
	}
	slices.SortStableFunc(posPairs, func(x, y scoredPair) int {
		return cmp.Compare(y.totalVal, x.totalVal)
	})
	for i, added := 0, 0; i < len(posPairs) && added < 2; i++ {
		if !seededPairs[posPairs[i].idx] {
			seededPairs[posPairs[i].idx] = true
			seedPair(posPairs[i].idx)
			added++
		}
	}

	// Seed 4: randomized greedy starts for broad basin coverage
	for range 3 {
		st := newQMKPState(fm, w, base)
		st.greedyFill(rng, 0.35)
		consider(&st)
	}

	return best.sel
}

// --- Space-Filling Initial Design & Active Batch Proposal ---

func generateSpaceFillingBatch(p *OptimizerProblem, marginals []SingleSkillMarginal, batchSize int, rng *rand.Rand) []SkillSelection {
	base := p.BaselineSelection()
	batch := []SkillSelection{slices.Clone(base)}
	seen := map[string]bool{p.CanonicalKey(base): true}
	add := func(sel SkillSelection) bool {
		if len(batch) >= batchSize || !p.Feasible(sel) {
			return false
		}
		key := p.CanonicalKey(sel)
		if seen[key] {
			return false
		}
		seen[key] = true
		batch = append(batch, slices.Clone(sel))
		return true
	}

	var freeGroups []int
	var recGroups []int
	for g := range p.Groups {
		grp := &p.Groups[g]
		if grp.Excluded || grp.PinnedOption >= 0 || len(grp.Options) <= 1 {
			continue
		}
		freeGroups = append(freeGroups, g)
		for o := 1; o < len(grp.Options); o++ {
			if grp.Options[o].Role == RoleRecovery {
				recGroups = append(recGroups, g)
				break
			}
		}
	}
	if len(freeGroups) == 0 {
		return batch
	}

	marginalByKey := make(map[[2]int]SingleSkillMarginal, len(marginals))
	for _, m := range marginals {
		marginalByKey[[2]int{m.GroupIdx, m.OptIdx}] = m
	}

	optScore := func(g, o int) float64 {
		if m, ok := marginalByKey[[2]int{g, o}]; ok {
			return m.ScorePerSP
		}
		return 0
	}

	// Fill remaining SP greedily using noisy screening value per SP
	fillNoisyGreedy := func(sel SkillSelection, noiseStd float64, allowNonPositive bool) SkillSelection {
		cost := p.Cost(sel)
		for {
			bestG, bestO := -1, -1
			bestVal := math.Inf(-1)
			bestDC := 0
			for _, g := range freeGroups {
				cur := sel[g]
				opts := p.Groups[g].Options
				for o := cur + 1; o < len(opts); o++ {
					dc := opts[o].Cost - opts[cur].Cost
					if cost+dc > p.SPBudget {
						continue
					}
					v := optScore(g, o)
					if noiseStd > 0 {
						v += noiseStd * rng.NormFloat64()
					}
					if !allowNonPositive && v <= 0 {
						continue
					}
					if v > bestVal {
						bestVal = v
						bestG, bestO = g, o
						bestDC = dc
					}
				}
			}
			if bestG < 0 {
				break
			}
			sel[bestG] = bestO
			cost += bestDC
		}
		return sel
	}

	// Random maximal loadout
	randomMaximal := func() SkillSelection {
		sel := slices.Clone(base)
		cost := p.Cost(sel)
		order := slices.Clone(freeGroups)
		rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
		for _, g := range order {
			opts := p.Groups[g].Options
			var affordable []int
			for o := 1; o < len(opts); o++ {
				if cost+opts[o].Cost <= p.SPBudget {
					affordable = append(affordable, o)
				}
			}
			if len(affordable) > 0 {
				pick := affordable[rng.IntN(len(affordable))]
				sel[g] = pick
				cost += opts[pick].Cost
			}
		}
		return sel
	}

	// Estimate typical marginal scale for meaningful noise perturbations
	scaleSum, scaleN := 0.0, 0
	for _, m := range marginals {
		scaleSum += math.Abs(m.ScorePerSP)
		scaleN++
	}
	baseNoise := 0.5
	if scaleN > 0 && scaleSum > 0 {
		baseNoise = max(0.05, scaleSum/float64(scaleN))
	}

	// 1. Clean linear MCKP builds (pure ScorePerSP and pure MeanDelta)
	add(fillNoisyGreedy(slices.Clone(base), 0, false))
	add(fillNoisyGreedy(slices.Clone(base), 0, true))

	// 2. Recovery-quota maximal loadouts (quotas 0..3)
	recTarget := min(batchSize, len(batch)+max(4, (batchSize*30)/100))
	if len(recGroups) > 0 {
		for attempt := 0; attempt < batchSize*6 && len(batch) < recTarget; attempt++ {
			quota := attempt % min(4, len(recGroups)+1)
			sel := slices.Clone(base)
			cost := p.Cost(sel)
			order := slices.Clone(recGroups)
			rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
			picked := 0
			for _, g := range order {
				if picked >= quota {
					break
				}
				var recOpts []int
				for o := 1; o < len(p.Groups[g].Options); o++ {
					opt := &p.Groups[g].Options[o]
					if opt.Role == RoleRecovery && cost+opt.Cost <= p.SPBudget {
						recOpts = append(recOpts, o)
					}
				}
				if len(recOpts) > 0 {
					o := recOpts[rng.IntN(len(recOpts))]
					sel[g] = o
					cost += p.Groups[g].Options[o].Cost
					picked++
				}
			}
			// Fill remaining SP with non-recovery skills (for quota == 0) or all skills
			if quota == 0 {
				nonRec := slices.Clone(freeGroups)
				rng.Shuffle(len(nonRec), func(i, j int) { nonRec[i], nonRec[j] = nonRec[j], nonRec[i] })
				for _, g := range nonRec {
					opts := p.Groups[g].Options
					var afford []int
					for o := 1; o < len(opts); o++ {
						if opts[o].Role != RoleRecovery && cost+opts[o].Cost <= p.SPBudget {
							afford = append(afford, o)
						}
					}
					if len(afford) > 0 {
						o := afford[rng.IntN(len(afford))]
						sel[g] = o
						cost += opts[o].Cost
					}
				}
			} else {
				sel = fillNoisyGreedy(sel, baseNoise*0.8, true)
			}
			add(sel)
		}
	}

	// 3. Noisy screening-guided maximal loadouts
	guidedTarget := min(batchSize, (batchSize*75)/100)
	for attempt := 0; attempt < batchSize*8 && len(batch) < guidedTarget; attempt++ {
		noise := baseNoise * (0.3 + 1.2*rng.Float64())
		add(fillNoisyGreedy(slices.Clone(base), noise, attempt%2 == 0))
	}

	// 4. Uniform random maximal loadouts to fill remaining slots
	for attempt := 0; attempt < batchSize*12 && len(batch) < batchSize; attempt++ {
		add(randomMaximal())
	}

	return batch
}

func proposeActiveBatch(fm *surrogateFeatureMap, model *bayesianRidge, archive *surrogateArchive, batchSize int, rng *rand.Rand) []SkillSelection {
	p := fm.Problem
	base := p.BaselineSelection()
	batch := []SkillSelection{slices.Clone(base)}
	seen := map[string]bool{p.CanonicalKey(base): true}
	add := func(sel SkillSelection) bool {
		if len(batch) >= batchSize || !p.Feasible(sel) {
			return false
		}
		key := p.CanonicalKey(sel)
		if seen[key] {
			return false
		}
		seen[key] = true
		batch = append(batch, slices.Clone(sel))
		return true
	}

	// Anchor current empirical incumbent in the CRN batch
	topElites := archive.Top(3)
	if len(topElites) > 0 {
		add(topElites[0].Sel)
	}

	nTS := max(1, int(math.Round(0.60*float64(batchSize))))
	nExploit := max(1, int(math.Round(0.20*float64(batchSize))))

	// 1. ~60% Thompson Sampling with varied exploration scales [0.7 .. 1.5]
	tsTarget := min(batchSize, len(batch)+nTS)
	for k := 0; k < nTS*3 && len(batch) < tsTarget; k++ {
		frac := float64(k%nTS) / float64(max(nTS-1, 1))
		scale := 0.7 + 0.8*frac
		if k >= nTS {
			scale += 0.35 * float64(k/nTS)
		}
		wSample := model.SampleWeights(rng, scale)
		cand := solveQuadraticMCKP(fm, wSample, rng)
		if !add(cand) {
			// If posterior samples collapse onto an already-queued build, take its best unseen neighbor
			for _, nb := range topSurrogateNeighbors(fm, wSample, cand, 4) {
				if add(nb) {
					break
				}
			}
		}
	}

	// 2. ~20% Posterior-mean exploitation: posterior argmax + top surrogate-ranked neighbors
	exploitTarget := min(batchSize, len(batch)+nExploit)
	meanOpt := solveQuadraticMCKP(fm, model.Weights, rng)
	add(meanOpt)
	if len(batch) < exploitTarget {
		for _, nb := range topSurrogateNeighbors(fm, model.Weights, meanOpt, exploitTarget-len(batch)+4) {
			if len(batch) >= exploitTarget {
				break
			}
			add(nb)
		}
	}

	// 3. ~20% Incumbent local refinement around top-3 empirical elites (round-robin across elites)
	perElite := make([][]SkillSelection, len(topElites))
	maxLen := 0
	for i, elite := range topElites {
		perElite[i] = topSurrogateNeighbors(fm, model.Weights, elite.Sel, 8)
		maxLen = max(maxLen, len(perElite[i]))
	}
	for step := 0; step < maxLen && len(batch) < batchSize; step++ {
		for i := range perElite {
			if len(batch) >= batchSize {
				break
			}
			if step < len(perElite[i]) {
				add(perElite[i][step])
			}
		}
	}

	// 4. Fill any leftover slots via wider-scale Thompson Sampling
	for attempt := 0; attempt < batchSize*4 && len(batch) < batchSize; attempt++ {
		wSample := model.SampleWeights(rng, 1.5+0.25*float64(attempt%4))
		cand := solveQuadraticMCKP(fm, wSample, rng)
		if !add(cand) {
			for _, nb := range topSurrogateNeighbors(fm, wSample, cand, 3) {
				if add(nb) {
					break
				}
			}
		}
	}

	return batch
}

// topSurrogateNeighbors enumerates feasible 1-change, tier-swap, and 1-swap neighbors of center
// and returns up to limit distinct neighbors ranked by descending w^T phi(x).
func topSurrogateNeighbors(fm *surrogateFeatureMap, w []float64, center SkillSelection, limit int) []SkillSelection {
	p := fm.Problem
	if limit <= 0 || !p.Feasible(center) || len(fm.FreeGroup) == 0 {
		return nil
	}
	type scoredSel struct {
		sel   SkillSelection
		score float64
	}
	st := newQMKPState(fm, w, center)
	budget := p.SPBudget
	free := fm.FreeGroup
	var cands []scoredSel
	seen := map[string]bool{p.CanonicalKey(center): true}

	record := func(sel SkillSelection, score float64) {
		key := p.CanonicalKey(sel)
		if seen[key] {
			return
		}
		seen[key] = true
		cands = append(cands, scoredSel{sel: sel, score: score})
	}

	// 1-change / tier-swap neighbors
	for _, g := range free {
		cur := st.sel[g]
		for o := range p.Groups[g].Options {
			if o == cur {
				continue
			}
			ds, dc := st.moveDelta(g, o)
			if st.cost+dc <= budget {
				nb := slices.Clone(st.sel)
				nb[g] = o
				record(nb, st.score+ds)
			}
		}
	}

	// 1-swap neighbors: drop/downgrade one active group and add/upgrade another
	for _, g1 := range free {
		cur1 := st.sel[g1]
		if cur1 == 0 {
			continue
		}
		for n1 := 0; n1 < cur1; n1++ {
			ds1, dc1 := st.moveDelta(g1, n1)
			st.apply(g1, n1, ds1, dc1)
			for _, g2 := range free {
				if g2 == g1 {
					continue
				}
				cur2 := st.sel[g2]
				for n2 := cur2 + 1; n2 < len(p.Groups[g2].Options); n2++ {
					ds2, dc2 := st.moveDelta(g2, n2)
					if st.cost+dc2 <= budget {
						nb := slices.Clone(st.sel)
						nb[g2] = n2
						record(nb, st.score+ds2)
					}
				}
			}
			st.apply(g1, cur1, -ds1, -dc1)
		}
	}

	slices.SortStableFunc(cands, func(a, b scoredSel) int {
		return cmp.Compare(b.score, a.score)
	})
	if len(cands) > limit {
		cands = cands[:limit]
	}
	out := make([]SkillSelection, len(cands))
	for i := range cands {
		out[i] = cands[i].sel
	}
	return out
}
