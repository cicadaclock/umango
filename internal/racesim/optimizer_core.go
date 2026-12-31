package racesim

import (
	"cmp"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"time"

	"github.com/cicadaclock/umango/internal/data"
	"github.com/cicadaclock/umango/internal/db"
	"github.com/cicadaclock/umango/internal/races"
)

const (
	// Races of the final verification batch when the configuration names no count
	DefaultVerifyTrials = 512
	// Most finalists that the final verification batch runs beside the baseline and the teammate
	MaxVerifyFinalists = 8
	// PCG stream of the final verification lobbies, apart from any stream that a strategy searches with
	VerifyStream uint64 = 1 << 62
)

// ErrOptimizeStopped reports that an optimization ended because the caller set stop
var ErrOptimizeStopped = errors.New("the skill optimization was stopped")

// OptimizePreset trades the time of an optimization for its accuracy
type OptimizePreset int

const (
	PresetQuick OptimizePreset = iota
	PresetBalanced
	PresetThorough
)

// SkillSelection holds the chosen option index of each group of an OptimizerProblem
type SkillSelection []int

// OptimizerConfig selects the career, the runner it replaces and the pool of races of a skill
// optimization
type OptimizerConfig struct {
	Engine    *Engine
	DataStore *data.DataStore
	// The career to optimize. When Candidate has no card ID, PrepareOptimizerProblem fills Candidate,
	// Groups, SPBudget and BaseRankScore from it.
	Career        CareerSnapshot
	Candidate     Contestant
	Groups        []SkillGroup
	SPBudget      int
	BaseRankScore int
	// The team trial runner that the career would replace
	Replaced Contestant
	Category races.DistanceType
	// Running style from 1 to 4, numbered as in races.RunStyle, or 0 to keep the candidate's
	RunningStyleOverride int
	MoodMode             H2HMoodMode
	// Recent team trial rounds, whose fields the candidate runs in
	Rounds     []TeamRound
	Courses    []db.TeamTrialRace
	Conditions []db.RaceCondition
	ScoreRules []db.ScoreRule
	Preset     OptimizePreset
	// Races of the final verification batch, DefaultVerifyTrials when 0 or less
	VerifyTrials int
	Seed         int64
}

// PrunedSkillInfo is an option that cannot activate on any course and round of the category
type PrunedSkillInfo struct {
	GroupId, SkillId int
	Name             string
	Cost             int
}

// OptimizerProblem is a prepared skill optimization: the groups that can change the score, the
// budget and the paired fields that every loadout runs in
type OptimizerProblem struct {
	Engine    *Engine
	DataStore *data.DataStore
	// The career's uma with the running style that it races with and the skills it owns
	Candidate Contestant
	// The team trial runner that the candidate replaces, who runs as the teammate baseline
	Teammate Contestant
	Category races.DistanceType
	MoodMode H2HMoodMode
	// Groups with at least one option that can activate, ordered by group ID
	Groups        []SkillGroup
	PrunedOptions []PrunedSkillInfo
	SPBudget      int
	BaseRankScore int
	// Rounds of the category that hold the replaced runner, or all of them when none does
	Rounds []TeamRound
	// Courses of the category in ascending order of distance
	Courses    []db.TeamTrialRace
	Conditions []db.RaceCondition
	Rules      ScoreRules
	Seed       int64
	// Each round with the candidate as side A and the teammate as side B
	pairs []pairedRace
}

// PrepareOptimizerProblem seats the candidate in the replaced runner's slot of every round of the
// category and drops every option that no course, condition and gate of the category lets activate.
func PrepareOptimizerProblem(cfg *OptimizerConfig, stop *atomic.Bool) (*OptimizerProblem, error) {
	if cfg.Candidate.CardId == 0 {
		cfg.Candidate = ContestantFromCareer(cfg.Career, cfg.DataStore)
		cfg.Groups = BuildCareerSkillGroups(cfg.Career, cfg.DataStore)
		cfg.SPBudget = cfg.Career.SkillPoint
		cfg.BaseRankScore = EstimateBaseRankScore(cfg.Career, cfg.DataStore)
	}
	p := &OptimizerProblem{
		Engine:        cfg.Engine,
		DataStore:     cfg.DataStore,
		Candidate:     cfg.Candidate,
		Teammate:      cfg.Replaced,
		Category:      cfg.Category,
		MoodMode:      cfg.MoodMode,
		SPBudget:      cfg.SPBudget,
		BaseRankScore: cfg.BaseRankScore,
		Conditions:    cfg.Conditions,
		Rules:         newScoreRules(cfg.ScoreRules),
		Seed:          cfg.Seed,
	}
	if cfg.RunningStyleOverride != 0 {
		p.Candidate.RunningStyle = cfg.RunningStyleOverride
	}
	p.Candidate.FinalGrade = cfg.DataStore.FinalGrade(cfg.BaseRankScore)
	var all []TeamRound
	for i := range cfg.Rounds {
		if cfg.Category != races.NoneDistance && cfg.Rounds[i].Category != int(cfg.Category) {
			continue
		}
		all = append(all, cfg.Rounds[i])
		if slices.ContainsFunc(cfg.Rounds[i].Team, func(r TeamRunner) bool { return r.TrainedCharaId == cfg.Replaced.TrainedCharaId }) {
			p.Rounds = append(p.Rounds, cfg.Rounds[i])
		}
	}
	if len(p.Rounds) == 0 {
		p.Rounds = all
	}
	for _, c := range cfg.Courses {
		if cfg.Category == races.NoneDistance || races.TeamTrialCategory(c.Distance, c.Ground) == cfg.Category {
			p.Courses = append(p.Courses, c)
		}
	}
	slices.SortStableFunc(p.Courses, func(a, b db.TeamTrialRace) int {
		return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.CourseSetId, b.CourseSetId))
	})
	if len(p.Rounds) == 0 || len(p.Courses) == 0 || len(cfg.Conditions) == 0 {
		return nil, fmt.Errorf("prepare skill optimization: no %v rounds, courses or conditions", cfg.Category)
	}
	var err error
	p.pairs, err = buildPairedSavedRaces(p.Rounds, &p.Candidate, &p.Teammate)
	if err != nil {
		return nil, err
	}

	// Every option's skill, ascending as the engine requires, with the owned tier it replaces
	type probe struct{ skill, replaced int32 }
	var probes []probe
	for _, g := range cfg.Groups {
		for _, o := range g.Options[1:] {
			probes = append(probes, probe{int32(o.SkillId), int32(g.OwnedSkillId)})
		}
	}
	slices.SortFunc(probes, func(a, b probe) int { return cmp.Compare(a.skill, b.skill) })
	batch := SkillBatch{SkillIds: make([]int32, len(probes)), ReplacedSkillIds: make([]int32, len(probes)), Rules: &p.Rules}
	for k := range probes {
		batch.SkillIds[k], batch.ReplacedSkillIds[k] = probes[k].skill, probes[k].replaced
	}
	possible := make([]bool, len(probes))
	flags := make([]uint8, len(probes))
	for r := range p.pairs {
		if stop.Load() {
			return nil, ErrOptimizeStopped
		}
		race, err := p.Engine.Prepare(p.pairs[r].savedA)
		if err != nil {
			return nil, fmt.Errorf("prepare skill optimization: round %d: %w", r, err)
		}
		batch.Runner = p.pairs[r].testSlot
		batch.Lobbies = possibleSkillProbeLobbies(p.Courses, p.Conditions, p.pairs[r].runnerCount, p.pairs[r].testSlot)
		err = p.Engine.PossibleSkills(race, &batch, flags)
		p.Engine.Release(race)
		if err != nil {
			return nil, err
		}
		for k, flag := range flags {
			possible[k] = possible[k] || flag != 0
		}
	}

	for _, g := range cfg.Groups {
		kept := g
		kept.Options = g.Options[:1:1]
		for i, o := range g.Options[1:] {
			k, _ := slices.BinarySearchFunc(probes, int32(o.SkillId), func(p probe, id int32) int { return cmp.Compare(p.skill, id) })
			if !possible[k] && g.PinnedOption != i+1 {
				p.PrunedOptions = append(p.PrunedOptions, PrunedSkillInfo{GroupId: g.GroupId, SkillId: o.SkillId, Name: o.Name, Cost: o.Cost})
				continue
			}
			if g.PinnedOption == i+1 {
				kept.PinnedOption = len(kept.Options)
			}
			o.Tier = len(kept.Options)
			kept.Options = append(kept.Options, o)
		}
		if len(kept.Options) > 1 {
			p.Groups = append(p.Groups, kept)
		}
	}
	return p, nil
}

// Cost returns the skill points that a selection spends
func (p *OptimizerProblem) Cost(sel SkillSelection) int {
	cost := 0
	for g, o := range sel {
		cost += p.Groups[g].Options[o].Cost
	}
	return cost
}

// GradeDelta returns the rank score that a selection adds
func (p *OptimizerProblem) GradeDelta(sel SkillSelection) int {
	delta := 0
	for g, o := range sel {
		delta += p.Groups[g].Options[o].GradeDelta
	}
	return delta
}

// FinalGrade returns the final grade of the candidate after buying a selection
func (p *OptimizerProblem) FinalGrade(sel SkillSelection) int {
	return p.DataStore.FinalGrade(p.BaseRankScore + p.GradeDelta(sel))
}

// Feasible returns whether a selection fits the budget and honors every pinned and excluded group
func (p *OptimizerProblem) Feasible(sel SkillSelection) bool {
	if len(sel) != len(p.Groups) {
		return false
	}
	for g, o := range sel {
		group := &p.Groups[g]
		if o < 0 || o >= len(group.Options) || (group.Excluded && o != 0) || (group.PinnedOption >= 0 && o != group.PinnedOption) {
			return false
		}
	}
	return p.Cost(sel) <= p.SPBudget
}

// CanonicalKey returns a map key that identifies a selection
func (p *OptimizerProblem) CanonicalKey(sel SkillSelection) string {
	key := make([]byte, len(sel))
	for g, o := range sel {
		key[g] = byte(o)
	}
	return string(key)
}

// BaselineSelection returns the selection that buys only the pinned options
func (p *OptimizerProblem) BaselineSelection() SkillSelection {
	sel := make(SkillSelection, len(p.Groups))
	for g := range p.Groups {
		if !p.Groups[g].Excluded {
			sel[g] = max(p.Groups[g].PinnedOption, 0)
		}
	}
	return sel
}

// FinalSkills returns the candidate's complete skill list after buying a selection. A bought tier
// takes the place of the owned tier of its group.
func (p *OptimizerProblem) FinalSkills(sel SkillSelection) []LoadoutSkill {
	skills := make([]LoadoutSkill, len(p.Candidate.Skills), len(p.Candidate.Skills)+len(sel))
	for i, s := range p.Candidate.Skills {
		skills[i] = LoadoutSkill{SkillId: int32(s.SkillId), Level: int32(max(s.Level, 1))}
	}
	for g, o := range sel {
		if o == 0 {
			continue
		}
		group := &p.Groups[g]
		bought := LoadoutSkill{SkillId: int32(group.Options[o].SkillId), Level: 1}
		if i := slices.IndexFunc(skills, func(s LoadoutSkill) bool { return int(s.SkillId) == group.OwnedSkillId }); i >= 0 {
			skills[i] = bought
		} else {
			skills = append(skills, bought)
		}
	}
	return skills
}

// LoadoutEval is what one selection earned over the races of an evaluation. A rate is a share from
// 0 to 1.
type LoadoutEval struct {
	Selection                                                                SkillSelection
	SPUsed                                                                   int
	MeanScore, StdDev                                                        float64
	WinRate, Top3Rate, FullSpurtRate, HPOutRate, RushedRate, StrongStartRate float64
	// Mean points per race in each score category
	Breakdown [H2HScoreCategories]float64
	// Score and H2HFlag bits of each race, lobby by lobby in seed order
	PerRaceScores []int32
	PerRaceFlags  []uint32
	// Activations of each skill, present when the evaluation counted skills
	SkillCounts []H2HSkillCount
}

// LoadoutEvaluator runs selections of an OptimizerProblem in engine loadout batches, every
// selection of a batch with the same lobbies and seeds. It runs one batch at a time.
type LoadoutEvaluator struct {
	problem *OptimizerProblem
	stop    *atomic.Bool
	runners []int
	// Prepared races of each variant by round, races[variant*len(runners)+round]. Variant 0 holds the
	// teammate, and each other variant the candidate at the final grade in grades.
	races  []PreparedRace
	grades []int

	racesSimulated, batchCalls atomic.Int64
	usedGPU                    atomic.Bool
}

// NewLoadoutEvaluator prepares the teammate's field of every round. Close releases the races.
func NewLoadoutEvaluator(p *OptimizerProblem, stop *atomic.Bool) (*LoadoutEvaluator, error) {
	e := &LoadoutEvaluator{problem: p, stop: stop, runners: make([]int, len(p.pairs)), grades: []int{-1}}
	for r := range p.pairs {
		e.runners[r] = p.pairs[r].testSlot
		race, err := p.Engine.Prepare(p.pairs[r].savedB)
		if err != nil {
			e.Close()
			return nil, fmt.Errorf("prepare teammate round %d: %w", r, err)
		}
		e.races = append(e.races, race)
	}
	return e, nil
}

// Close releases every prepared race
func (e *LoadoutEvaluator) Close() {
	for _, race := range e.races {
		e.problem.Engine.Release(race)
	}
	e.races = nil
}

// RacesSimulated returns the races that every batch of the evaluator simulated
func (e *LoadoutEvaluator) RacesSimulated() int { return int(e.racesSimulated.Load()) }

// BatchCalls returns the engine batches that the evaluator ran
func (e *LoadoutEvaluator) BatchCalls() int { return int(e.batchCalls.Load()) }

// UsedGPU returns whether any batch of the evaluator ran on the GPU
func (e *LoadoutEvaluator) UsedGPU() bool { return e.usedGPU.Load() }

// variant returns the variant of the candidate at a final grade, preparing its field of every round
// the first time
func (e *LoadoutEvaluator) variant(grade int) (uint32, error) {
	if v := slices.Index(e.grades, grade); v >= 0 {
		return uint32(v), nil
	}
	candidate := e.problem.Candidate
	candidate.FinalGrade = grade
	pairs, err := buildPairedSavedRaces(e.problem.Rounds, &candidate, &e.problem.Teammate)
	if err != nil {
		return 0, err
	}
	races := make([]PreparedRace, 0, len(pairs))
	for r := range pairs {
		race, err := e.problem.Engine.Prepare(pairs[r].savedA)
		if err != nil {
			for _, prepared := range races {
				e.problem.Engine.Release(prepared)
			}
			return 0, fmt.Errorf("prepare grade %d round %d: %w", grade, r, err)
		}
		races = append(races, race)
	}
	e.races = append(e.races, races...)
	e.grades = append(e.grades, grade)
	return uint32(len(e.grades) - 1), nil
}

// BuildLobbies returns numLobbies lobbies of H2HSeedsPerLobby seeds from PCG stream stream of the
// problem's seed: courses spread evenly in ascending order of distance, conditions by stratified
// sampling, the candidate at each gate equally often and moods by the problem's mood mode
func (e *LoadoutEvaluator) BuildLobbies(numLobbies int, stream uint64) []H2HLobby {
	config := H2HConfig{
		Trials:     numLobbies * H2HSeedsPerLobby,
		MoodMode:   e.problem.MoodMode,
		Courses:    e.problem.Courses,
		Conditions: e.problem.Conditions,
	}
	return buildH2HLobbies(&config, e.problem.pairs, rand.New(rand.NewPCG(uint64(e.problem.Seed), stream)))
}

// BuildFullCourseLobbies returns lobbiesPerCourse lobbies on every course of the problem
func (e *LoadoutEvaluator) BuildFullCourseLobbies(lobbiesPerCourse int, stream uint64) []H2HLobby {
	return e.BuildLobbies(lobbiesPerCourse*len(e.problem.Courses), stream)
}

// Evaluate runs every distinct selection on the lobbies in one engine batch. The result holds one
// evaluation per selection in the order given.
func (e *LoadoutEvaluator) Evaluate(selections []SkillSelection, lobbies []H2HLobby, withSkillCounts bool) ([]LoadoutEval, error) {
	evals, _, err := e.evaluate(selections, lobbies, withSkillCounts, false)
	return evals, err
}

// EvaluateWithTeammate runs every distinct selection and the replaced teammate on the lobbies in one
// engine batch, so that every pair of them shares the races
func (e *LoadoutEvaluator) EvaluateWithTeammate(selections []SkillSelection, lobbies []H2HLobby, withSkillCounts bool) ([]LoadoutEval, LoadoutEval, error) {
	evals, teammate, err := e.evaluate(selections, lobbies, withSkillCounts, true)
	return evals, teammate, err
}

// evaluate runs the distinct selections, and the teammate after them when withTeammate is set, in
// one engine batch
func (e *LoadoutEvaluator) evaluate(selections []SkillSelection, lobbies []H2HLobby, withSkillCounts, withTeammate bool) ([]LoadoutEval, LoadoutEval, error) {
	trials := 0
	for i := range lobbies {
		trials += len(lobbies[i].Seeds)
	}
	if trials == 0 {
		return nil, LoadoutEval{}, errors.New("evaluate loadouts: the lobbies hold no seeds")
	}
	p := e.problem
	slot := make([]int, len(selections))
	index := make(map[string]int, len(selections))
	var distinct []SkillSelection
	for i, sel := range selections {
		key := p.CanonicalKey(sel)
		k, ok := index[key]
		if !ok {
			k = len(distinct)
			index[key] = k
			distinct = append(distinct, sel)
		}
		slot[i] = k
	}
	loadouts := make([]Loadout, len(distinct), len(distinct)+1)
	counts := make([][]H2HSkillCount, len(distinct), len(distinct)+1)
	for k, sel := range distinct {
		v, err := e.variant(p.FinalGrade(sel))
		if err != nil {
			return nil, LoadoutEval{}, err
		}
		loadouts[k] = Loadout{Skills: p.FinalSkills(sel), Variant: v}
		if withSkillCounts {
			counts[k] = make([]H2HSkillCount, len(loadouts[k].Skills))
			for i, s := range loadouts[k].Skills {
				counts[k][i].SkillId = s.SkillId
			}
		}
	}
	if withTeammate {
		loadouts = append(loadouts, Loadout{Variant: 0})
		counts = append(counts, nil)
		if withSkillCounts {
			counts[len(counts)-1] = h2hSkillCounts(p.Teammate.Skills)
		}
	}
	stride := 0
	for _, c := range counts {
		stride = max(stride, len(c))
	}
	skills := make([]H2HSkillCount, stride*len(loadouts))
	for k, c := range counts {
		copy(skills[k*stride:], c)
	}
	outcomes := make([]H2HTrialOutcome, trials*len(loadouts))
	cancelFlag, endMirror := mirrorStop(e.stop)
	defer endMirror()
	result, err := p.Engine.RunLoadoutBatch(&LoadoutBatch{
		Races:    e.races,
		Runners:  e.runners,
		Loadouts: loadouts,
		Lobbies:  lobbies,
		Rules:    &p.Rules,
		Stop:     cancelFlag,
	}, outcomes, skills, stride)
	if err != nil {
		return nil, LoadoutEval{}, err
	}
	if e.stop.Load() {
		return nil, LoadoutEval{}, ErrOptimizeStopped
	}
	e.racesSimulated.Add(int64(result.RacesSimulated))
	e.batchCalls.Add(1)
	if result.UsedGPU {
		e.usedGPU.Store(true)
	}

	summarize := func(k int) LoadoutEval {
		out := outcomes[k*trials : (k+1)*trials]
		eval := LoadoutEval{PerRaceScores: make([]int32, trials), PerRaceFlags: make([]uint32, trials)}
		scores := make([]int, trials)
		for i := range out {
			o := &out[i]
			eval.PerRaceScores[i], eval.PerRaceFlags[i], scores[i] = o.TotalScore, o.Flags, int(o.TotalScore)
			eval.WinRate += h2hBit(o.FinishOrder == 0)
			eval.Top3Rate += h2hBit(o.FinishOrder < 3)
			eval.FullSpurtRate += h2hBit(o.Flags&H2HFlagFullSpurt != 0)
			eval.HPOutRate += h2hBit(o.Flags&H2HFlagHPOut != 0)
			eval.RushedRate += h2hBit(o.Flags&H2HFlagRushed != 0)
			eval.StrongStartRate += h2hBit(o.Flags&H2HFlagStrongStart != 0)
			for c, points := range [H2HScoreCategories]int32{
				o.PlaceScore, o.MarginScore, o.TargetTimeScore, o.LongShotScore, o.UniqueSkillScore,
				o.RareSkillScore, o.NormalSkillScore, o.StrongStartScore, o.PositioningScore, o.RushedScore,
			} {
				eval.Breakdown[c] += float64(points)
			}
		}
		n := float64(trials)
		eval.MeanScore, eval.StdDev = meanStdDev(scores)
		eval.WinRate /= n
		eval.Top3Rate /= n
		eval.FullSpurtRate /= n
		eval.HPOutRate /= n
		eval.RushedRate /= n
		eval.StrongStartRate /= n
		for c := range eval.Breakdown {
			eval.Breakdown[c] /= n
		}
		if withSkillCounts {
			eval.SkillCounts = slices.Clone(skills[k*stride : k*stride+len(counts[k])])
		}
		return eval
	}
	evals := make([]LoadoutEval, len(distinct))
	for k, sel := range distinct {
		evals[k] = summarize(k)
		evals[k].Selection = slices.Clone(sel)
		evals[k].SPUsed = p.Cost(sel)
	}
	byInput := make([]LoadoutEval, len(selections))
	for i := range selections {
		byInput[i] = evals[slot[i]]
	}
	var teammate LoadoutEval
	if withTeammate {
		teammate = summarize(len(distinct))
	}
	return byInput, teammate, nil
}

// PairedDelta compares the scores of a minus the scores of b race by race. Both must come from the
// same lobbies.
func PairedDelta(a, b *LoadoutEval) H2HDeltaStats {
	deltas := make([]int, len(a.PerRaceScores))
	for i := range deltas {
		deltas[i] = int(a.PerRaceScores[i] - b.PerRaceScores[i])
	}
	return summarizeH2HDeltas(deltas)
}

// SingleSkillMarginal is what buying one option alone adds to the baseline selection
type SingleSkillMarginal struct {
	GroupIdx, OptIdx int
	Option           SkillOption
	// Mean score change over the baseline, and per skill point spent
	MeanDelta, ScorePerSP float64
	// Rate of races in which the option's skill activated
	ProcRate                 float64
	WinDelta, FullSpurtDelta float64
	ZScore                   float64
}

// ScreenSingleSkills runs the baseline selection and every option of every free group added to it
// alone, all in one engine batch
func (e *LoadoutEvaluator) ScreenSingleSkills(lobbies []H2HLobby) ([]SingleSkillMarginal, error) {
	p := e.problem
	base := p.BaselineSelection()
	selections := []SkillSelection{base}
	var marginals []SingleSkillMarginal
	for g := range p.Groups {
		if p.Groups[g].Excluded || p.Groups[g].PinnedOption >= 0 {
			continue
		}
		for o := 1; o < len(p.Groups[g].Options); o++ {
			sel := slices.Clone(base)
			sel[g] = o
			selections = append(selections, sel)
			marginals = append(marginals, SingleSkillMarginal{GroupIdx: g, OptIdx: o, Option: p.Groups[g].Options[o]})
		}
	}
	evals, err := e.Evaluate(selections, lobbies, true)
	if err != nil {
		return nil, err
	}
	baseline := &evals[0]
	for i := range marginals {
		m, eval := &marginals[i], &evals[i+1]
		delta := PairedDelta(eval, baseline)
		m.MeanDelta, m.ZScore = delta.Mean, delta.ZScore
		if m.Option.Cost > 0 {
			m.ScorePerSP = m.MeanDelta / float64(m.Option.Cost)
		}
		if k := slices.IndexFunc(eval.SkillCounts, func(c H2HSkillCount) bool { return int(c.SkillId) == m.Option.SkillId }); k >= 0 {
			m.ProcRate = float64(eval.SkillCounts[k].Activations) / float64(len(eval.PerRaceScores))
		}
		m.WinDelta = eval.WinRate - baseline.WinRate
		m.FullSpurtDelta = eval.FullSpurtRate - baseline.FullSpurtRate
	}
	return marginals, nil
}

// OptimizeProgress is the state of an optimization in progress
type OptimizeProgress struct {
	Stage          string
	RacesSimulated int
	CurrentBest    float64
	Elapsed        time.Duration
}

// OptimizeContext is what a strategy searches with
type OptimizeContext struct {
	Problem      *OptimizerProblem
	Eval         *LoadoutEvaluator
	Preset       OptimizePreset
	VerifyTrials int
	Seed         int64
	Stop         *atomic.Bool
	// Optional report of progress
	Progress func(OptimizeProgress)
}

// OptimizeResult is the verified outcome of a strategy
type OptimizeResult struct {
	StrategyName string
	Best         LoadoutEval
	// The selection that buys only the pinned options
	Baseline LoadoutEval
	// The replaced team trial runner
	Teammate LoadoutEval
	// The other finalists, best first, verified on the same races
	Alternatives    []LoadoutEval
	DeltaVsBase     H2HDeltaStats
	DeltaVsMate     H2HDeltaStats
	SingleMarginals []SingleSkillMarginal
	RacesSimulated  int
	VerifyTrials    int
	UsedGPU         bool
	Elapsed         time.Duration
}

// OptimizerStrategy searches for the selection with the best mean team trial score within budget
type OptimizerStrategy interface {
	Name() string
	Optimize(ctx *OptimizeContext) (OptimizeResult, error)
}

// RunOptimizer prepares the problem of a configuration and runs a strategy on it
func RunOptimizer(cfg *OptimizerConfig, strategy OptimizerStrategy, stop *atomic.Bool, progress func(OptimizeProgress)) (OptimizeResult, error) {
	p, err := PrepareOptimizerProblem(cfg, stop)
	if err != nil {
		return OptimizeResult{}, err
	}
	eval, err := NewLoadoutEvaluator(p, stop)
	if err != nil {
		return OptimizeResult{}, err
	}
	defer eval.Close()
	verifyTrials := cfg.VerifyTrials
	if verifyTrials <= 0 {
		verifyTrials = DefaultVerifyTrials
	}
	return strategy.Optimize(&OptimizeContext{
		Problem:      p,
		Eval:         eval,
		Preset:       cfg.Preset,
		VerifyTrials: verifyTrials,
		Seed:         cfg.Seed,
		Stop:         stop,
		Progress:     progress,
	})
}

// VerifyFinalists runs up to MaxVerifyFinalists distinct feasible finalists, the baseline and the
// teammate on VerifyTrials races of VerifyStream in one batch, and returns the finalist with the best
// mean score on those races, the baseline when none beats it, with its paired deltas
func (p *OptimizerProblem) VerifyFinalists(ctx *OptimizeContext, finalists []SkillSelection, marginals []SingleSkillMarginal, strategyName string, started time.Time) (OptimizeResult, error) {
	base := p.BaselineSelection()
	selections := []SkillSelection{base}
	seen := map[string]bool{p.CanonicalKey(base): true}
	for _, sel := range finalists {
		if len(selections) > MaxVerifyFinalists {
			break
		}
		if key := p.CanonicalKey(sel); p.Feasible(sel) && !seen[key] {
			seen[key] = true
			selections = append(selections, sel)
		}
	}
	if ctx.Progress != nil {
		ctx.Progress(OptimizeProgress{Stage: "verify", RacesSimulated: ctx.Eval.RacesSimulated(), Elapsed: time.Since(started)})
	}
	lobbies := ctx.Eval.BuildLobbies((ctx.VerifyTrials+H2HSeedsPerLobby-1)/H2HSeedsPerLobby, VerifyStream)
	evals, teammate, err := ctx.Eval.EvaluateWithTeammate(selections, lobbies, true)
	if err != nil {
		return OptimizeResult{}, err
	}
	ranked := slices.Clone(evals)
	slices.SortStableFunc(ranked, func(a, b LoadoutEval) int {
		return cmp.Or(cmp.Compare(b.MeanScore, a.MeanScore), cmp.Compare(a.SPUsed, b.SPUsed))
	})
	result := OptimizeResult{
		StrategyName:    strategyName,
		Best:            ranked[0],
		Baseline:        evals[0],
		Teammate:        teammate,
		SingleMarginals: marginals,
		VerifyTrials:    len(evals[0].PerRaceScores),
	}
	for _, eval := range ranked[1:] {
		if p.CanonicalKey(eval.Selection) != p.CanonicalKey(base) {
			result.Alternatives = append(result.Alternatives, eval)
		}
	}
	result.DeltaVsBase = PairedDelta(&result.Best, &result.Baseline)
	result.DeltaVsMate = PairedDelta(&result.Best, &result.Teammate)
	result.RacesSimulated = ctx.Eval.RacesSimulated()
	result.UsedGPU = ctx.Eval.UsedGPU()
	result.Elapsed = time.Since(started)
	if ctx.Progress != nil {
		ctx.Progress(OptimizeProgress{Stage: "done", RacesSimulated: result.RacesSimulated, CurrentBest: result.Best.MeanScore, Elapsed: result.Elapsed})
	}
	return result, nil
}
