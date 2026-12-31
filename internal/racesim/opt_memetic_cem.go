package racesim

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"time"
)

const (
	// Best loadouts of a generation that the next generation runs again on its own races
	memeticElitesKept = 4
	// Best loadouts of a generation that crossover draws parents from, and that neighbor moves start from
	memeticParentPool   = 16
	memeticNeighborPool = 6
	// Smoothing of the sampling distribution toward the elites, and the least chance of any option
	memeticAlpha = 0.65
	memeticFloor = 0.03
	// Smoothing of the running utility of each option toward what a generation observed
	memeticEmpSmoothing = 0.5
	// Share of the first sampling distribution that leans toward options with a high score per point
	memeticSeedBias = 0.4
	// Tries per loadout wanted before a generation gives up looking for new loadouts
	memeticAttempts = 20
	// PCG stream of the full-course promotion lobbies, apart from the generation streams
	memeticPromoteStream uint64 = 1 << 40
)

// Population, generations after the first, screening lobbies per generation and elites promoted to
// the full-course batch of each preset
var memeticPresets = [...]struct{ pop, gens, lobbies, promote int }{
	PresetQuick:    {48, 3, 6, 8},
	PresetBalanced: {80, 6, 8, 12},
	PresetThorough: {96, 9, 10, 16},
}

// StrategyMemeticCEM evolves a population of loadouts that each spend the budget as far as it goes,
// drawing children from a cross-entropy distribution, from crossover of elites and from small moves
// around the best, so that it assumes nothing about how skills add up
type StrategyMemeticCEM struct{}

func (StrategyMemeticCEM) Name() string { return "Memetic GA / CEM" }

// cemModel is the sampling distribution and the running utility of every option, flat over the
// options of every group with group g starting at off[g]
type cemModel struct {
	p   *OptimizerProblem
	rng *rand.Rand
	off []int
	// Chance of each option, and its estimated score over buying nothing in its group
	prob, emp []float64
	// Groups that are neither pinned nor excluded, and those of them with a recovery option
	free, recovery []int
	// Upgrades that fit the budget during a fill
	candG, candT []int
}

func newCEMModel(p *OptimizerProblem, seed int64) *cemModel {
	m := &cemModel{p: p, rng: rand.New(rand.NewPCG(uint64(seed), 0x6d656d65)), off: make([]int, len(p.Groups)+1)}
	for g := range p.Groups {
		group := &p.Groups[g]
		m.off[g+1] = m.off[g] + len(group.Options)
		if group.Excluded || group.PinnedOption >= 0 {
			continue
		}
		m.free = append(m.free, g)
		if slices.ContainsFunc(group.Options[1:], func(o SkillOption) bool { return o.Role == RoleRecovery }) {
			m.recovery = append(m.recovery, g)
		}
	}
	n := m.off[len(p.Groups)]
	m.prob, m.emp = make([]float64, n), make([]float64, n)
	m.candG, m.candT = make([]int, 0, n), make([]int, 0, n)
	for _, g := range m.free {
		for i := m.off[g]; i < m.off[g+1]; i++ {
			m.prob[i] = 1 / float64(m.off[g+1]-m.off[g])
		}
	}
	return m
}

// seed sets each screened option's utility to its single-skill gain and leans the distribution of
// its group toward options that gain more per skill point, keeping most of the mass uniform
func (m *cemModel) seed(marginals []SingleSkillMarginal) {
	weights := make([]float64, len(m.prob))
	for _, mg := range marginals {
		m.emp[m.off[mg.GroupIdx]+mg.OptIdx] = mg.MeanDelta
		weights[m.off[mg.GroupIdx]+mg.OptIdx] = max(mg.ScorePerSP, 0)
	}
	for _, g := range m.free {
		probs, w := m.prob[m.off[g]:m.off[g+1]], weights[m.off[g]:m.off[g+1]]
		sum, k := 0.0, float64(len(probs))
		for _, x := range w {
			sum += x
		}
		for t := range probs {
			lean := 1 / k
			if sum > 0 {
				lean = w[t] / sum
			}
			probs[t] = (1-memeticSeedBias)/k + memeticSeedBias*lean
		}
	}
}

// repairAndFill forces the pinned and excluded groups, steps down the bought tier that loses the
// least utility per point freed until the selection fits the budget, then buys upgrades chosen by
// tournament on utility per point, or at random when exploring, until none fits
func (m *cemModel) repairAndFill(sel SkillSelection, explore bool) SkillSelection {
	p := m.p
	for g := range p.Groups {
		switch {
		case p.Groups[g].Excluded:
			sel[g] = 0
		case p.Groups[g].PinnedOption >= 0:
			sel[g] = p.Groups[g].PinnedOption
		}
	}
	cost := p.Cost(sel)
	for cost > p.SPBudget {
		worst, worstScore := -1, math.Inf(1)
		for _, g := range m.free {
			t, opts := sel[g], p.Groups[g].Options
			if t == 0 {
				continue
			}
			score := (m.emp[m.off[g]+t]-m.emp[m.off[g]+t-1])/float64(max(opts[t].Cost-opts[t-1].Cost, 1)) + 1e-3*m.rng.Float64()
			if score < worstScore {
				worst, worstScore = g, score
			}
		}
		if worst < 0 {
			break
		}
		opts := p.Groups[worst].Options
		cost -= opts[sel[worst]].Cost - opts[sel[worst]-1].Cost
		sel[worst]--
	}
	density := func(c int) float64 {
		g, t := m.candG[c], m.candT[c]
		opts := p.Groups[g].Options
		return (m.emp[m.off[g]+t] - m.emp[m.off[g]+sel[g]]) / float64(max(opts[t].Cost-opts[sel[g]].Cost, 1))
	}
	for {
		m.candG, m.candT = m.candG[:0], m.candT[:0]
		for _, g := range m.free {
			opts := p.Groups[g].Options
			for t := sel[g] + 1; t < len(opts); t++ {
				if opts[t].Cost-opts[sel[g]].Cost <= p.SPBudget-cost {
					m.candG, m.candT = append(m.candG, g), append(m.candT, t)
				}
			}
		}
		if len(m.candG) == 0 {
			return sel
		}
		pick := m.rng.IntN(len(m.candG))
		for range 2 {
			if c := m.rng.IntN(len(m.candG)); !explore && density(c) > density(pick) {
				pick = c
			}
		}
		g, t := m.candG[pick], m.candT[pick]
		cost += p.Groups[g].Options[t].Cost - p.Groups[g].Options[sel[g]].Cost
		sel[g] = t
	}
}

// sample draws each free group's option from the distribution
func (m *cemModel) sample() SkillSelection {
	sel := m.p.BaselineSelection()
	for _, g := range m.free {
		probs, u, t := m.prob[m.off[g]:m.off[g+1]], m.rng.Float64(), 0
		for t < len(probs)-1 && u >= probs[t] {
			u -= probs[t]
			t++
		}
		sel[g] = t
	}
	return sel
}

// crossover takes each free group from either parent alike, then changes it to a random option at a
// rate that changes 1.5 groups of a child on average
func (m *cemModel) crossover(a, b SkillSelection) SkillSelection {
	child, rate := slices.Clone(a), 1.5/float64(len(m.free))
	for _, g := range m.free {
		if m.rng.IntN(2) == 1 {
			child[g] = b[g]
		}
		if m.rng.Float64() < rate {
			child[g] = m.rng.IntN(len(m.p.Groups[g].Options))
		}
	}
	return child
}

// neighbor moves a selection one step: it swaps a bought group for another, steps one group's tier
// up or down, or buys or drops a recovery group at its top recovery tier
func (m *cemModel) neighbor(parent SkillSelection) SkillSelection {
	sel := slices.Clone(parent)
	g := m.free[m.rng.IntN(len(m.free))]
	k := len(m.p.Groups[g].Options)
	switch move := m.rng.IntN(3); {
	case move == 2 && len(m.recovery) > 0:
		r := m.recovery[m.rng.IntN(len(m.recovery))]
		if sel[r] > 0 {
			sel[r] = 0
			break
		}
		for t, o := range m.p.Groups[r].Options {
			if t > 0 && o.Role == RoleRecovery {
				sel[r] = t
			}
		}
	case move == 1:
		if sel[g] == k-1 || (sel[g] > 0 && m.rng.IntN(2) == 0) {
			sel[g]--
		} else {
			sel[g]++
		}
	default:
		bought := 0
		for _, f := range m.free {
			bought += min(sel[f], 1)
		}
		if bought > 0 {
			drop := m.rng.IntN(bought)
			for _, f := range m.free {
				if sel[f] > 0 && drop == 0 {
					sel[f] = 0
					break
				}
				drop -= min(sel[f], 1)
			}
		}
		sel[g] = 1 + m.rng.IntN(k-1)
	}
	return sel
}

// updateDistribution smooths each free group's distribution toward the options of the elites, then
// mixes in the exploration floor so that every option keeps at least memeticFloor
func (m *cemModel) updateDistribution(elites []SkillSelection) {
	for _, g := range m.free {
		probs := m.prob[m.off[g]:m.off[g+1]]
		for t := range probs {
			probs[t] *= 1 - memeticAlpha
		}
		for _, e := range elites {
			probs[e[g]] += memeticAlpha / float64(len(elites))
		}
		for t := range probs {
			probs[t] = memeticFloor + (1-memeticFloor*float64(len(probs)))*probs[t]
		}
	}
}

// updateEmpirical smooths each option's utility toward the mean score of the ranked loadouts that
// hold it minus the mean of those that do not, plus a standard deviation times how much more often
// the top elites hold it than the whole population does. It returns the mean and standard deviation
// of the scores.
func (m *cemModel) updateEmpirical(ranked []LoadoutEval, elites int) (mean, sd float64) {
	n := float64(len(ranked))
	for i := range ranked {
		mean += ranked[i].MeanScore / n
	}
	for i := range ranked {
		sd += (ranked[i].MeanScore - mean) * (ranked[i].MeanScore - mean) / n
	}
	sd = math.Sqrt(sd)
	for _, g := range m.free {
		for t := 1; t < m.off[g+1]-m.off[g]; t++ {
			with, without, nWith, nElite := 0.0, 0.0, 0, 0
			for i := range ranked {
				if ranked[i].Selection[g] != t {
					without += ranked[i].MeanScore
					continue
				}
				with += ranked[i].MeanScore
				nWith++
				if i < elites {
					nElite++
				}
			}
			if nWith == 0 || nWith == len(ranked) {
				continue
			}
			observed := with/float64(nWith) - without/float64(len(ranked)-nWith) +
				sd*(float64(nElite)/float64(elites)-float64(nWith)/n)
			m.emp[m.off[g]+t] += memeticEmpSmoothing * (observed - m.emp[m.off[g]+t])
		}
	}
	return mean, sd
}

func (s StrategyMemeticCEM) Optimize(ctx *OptimizeContext) (OptimizeResult, error) {
	started := time.Now()
	p, preset := ctx.Problem, memeticPresets[ctx.Preset]
	m := newCEMModel(p, ctx.Seed)
	report := func(stage string, best float64) {
		if ctx.Progress != nil {
			ctx.Progress(OptimizeProgress{Stage: stage, RacesSimulated: ctx.Eval.RacesSimulated(), CurrentBest: best, Elapsed: time.Since(started)})
		}
	}
	// Each generation runs a fresh stream on courses spread across the distances, the spread shifted
	// by the golden ratio every generation so that no course is favored
	lobbies := func(gen int) []H2HLobby {
		courses := len(p.Courses)
		if preset.lobbies >= courses {
			return ctx.Eval.BuildLobbies(preset.lobbies, uint64(gen+1))
		}
		full := ctx.Eval.BuildFullCourseLobbies(1, uint64(gen+1))
		phase := math.Mod(float64(gen)*0.6180339887498949, 1)
		subset := make([]H2HLobby, preset.lobbies)
		for i := range subset {
			subset[i] = full[int((float64(i)+phase)*float64(courses)/float64(preset.lobbies))]
		}
		return subset
	}
	byScore := func(a, b LoadoutEval) int {
		return cmp.Or(cmp.Compare(b.MeanScore, a.MeanScore), cmp.Compare(a.SPUsed, b.SPUsed))
	}

	if ctx.Stop.Load() {
		return OptimizeResult{}, ErrOptimizeStopped
	}
	report("screen", 0)
	screen := lobbies(0)
	marginals, err := ctx.Eval.ScreenSingleSkills(screen)
	if err != nil {
		return OptimizeResult{}, err
	}
	if len(m.free) == 0 {
		return p.VerifyFinalists(ctx, nil, marginals, s.Name(), started)
	}
	m.seed(marginals)

	seen := make(map[string]bool, preset.pop)
	population := make([]SkillSelection, 0, preset.pop)
	add := func(sel SkillSelection) {
		if key := p.CanonicalKey(sel); !seen[key] {
			seen[key] = true
			population = append(population, sel)
		}
	}
	explore := func() {
		for i := 0; len(population) < preset.pop && i < preset.pop*memeticAttempts; i++ {
			add(m.repairAndFill(p.BaselineSelection(), true))
		}
	}
	// The first population mixes random loadouts, loadouts bought by utility per point, draws from the
	// leaning distribution, and loadouts that start from every recovery or every gold skill
	for i := 0; len(population) < preset.pop && i < preset.pop*memeticAttempts; i++ {
		sel := p.BaselineSelection()
		switch i % 6 {
		case 4:
			sel = m.sample()
		case 5:
			for _, g := range m.free {
				for t, o := range p.Groups[g].Options {
					if t > 0 && ((i%12 == 5 && o.Role == RoleRecovery) || (i%12 == 11 && o.Rarity == 2)) {
						sel[g] = t
					}
				}
			}
		}
		add(m.repairAndFill(sel, i%6 < 2))
	}
	explore()

	archive := make(map[string]int)
	var archiveSel []SkillSelection
	var archiveZ []float64
	var archiveN []int
	var ranked []LoadoutEval
	best := 0.0
	for gen := 0; gen <= preset.gens; gen++ {
		if ctx.Stop.Load() {
			return OptimizeResult{}, ErrOptimizeStopped
		}
		report(fmt.Sprintf("generation %d/%d", gen, preset.gens), best)
		races := screen
		if gen > 0 {
			races = lobbies(gen)
			clear(seen)
			population = population[:0]
			for _, e := range ranked[:min(memeticElitesKept, len(ranked))] {
				add(e.Selection)
			}
			rest := preset.pop - len(population)
			quotas := [3]int{(rest*45 + 50) / 100, (rest*35 + 50) / 100, 0}
			quotas[2] = rest - quotas[0] - quotas[1]
			parent := func(pool int) SkillSelection {
				return ranked[min(m.rng.IntN(min(pool, len(ranked))), m.rng.IntN(min(pool, len(ranked))))].Selection
			}
			for kind, quota := range quotas {
				target := len(population) + quota
				for i := 0; len(population) < target && i < quota*memeticAttempts; i++ {
					switch kind {
					case 0:
						add(m.repairAndFill(m.sample(), false))
					case 1:
						add(m.repairAndFill(m.crossover(parent(memeticParentPool), parent(memeticParentPool)), false))
					case 2:
						add(m.repairAndFill(m.neighbor(ranked[m.rng.IntN(min(memeticNeighborPool, len(ranked)))].Selection), false))
					}
				}
			}
			explore()
		}
		ranked, err = ctx.Eval.Evaluate(population, races, false)
		if err != nil {
			return OptimizeResult{}, err
		}
		slices.SortStableFunc(ranked, byScore)
		best = ranked[0].MeanScore

		elites := min(max(10, preset.pop/6), len(ranked))
		eliteSel := make([]SkillSelection, elites)
		for i := range eliteSel {
			eliteSel[i] = ranked[i].Selection
		}
		m.updateDistribution(eliteSel)
		mean, sd := m.updateEmpirical(ranked, elites)
		sd = max(sd, 1e-9)
		for i := range ranked {
			key := p.CanonicalKey(ranked[i].Selection)
			k, ok := archive[key]
			if !ok {
				k = len(archiveSel)
				archive[key] = k
				archiveSel, archiveZ, archiveN = append(archiveSel, ranked[i].Selection), append(archiveZ, 0), append(archiveN, 0)
			}
			archiveZ[k] += (ranked[i].MeanScore - mean) / sd
			archiveN[k]++
		}
	}

	// The loadouts with the best mean standard score over the generations they ran in race once on
	// every course, and the best of those go to verification
	if ctx.Stop.Load() {
		return OptimizeResult{}, ErrOptimizeStopped
	}
	report("promote", best)
	order := make([]int, len(archiveSel))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Compare(archiveZ[b]/float64(archiveN[b]), archiveZ[a]/float64(archiveN[a]))
	})
	promoted := make([]SkillSelection, min(preset.promote, len(order)))
	for i := range promoted {
		promoted[i] = archiveSel[order[i]]
	}
	full, err := ctx.Eval.Evaluate(promoted, ctx.Eval.BuildFullCourseLobbies(1, memeticPromoteStream), false)
	if err != nil {
		return OptimizeResult{}, err
	}
	slices.SortStableFunc(full, byScore)
	finalists := make([]SkillSelection, min(MaxVerifyFinalists, len(full)))
	for i := range finalists {
		finalists[i] = full[i].Selection
	}
	return p.VerifyFinalists(ctx, finalists, marginals, s.Name(), started)
}
