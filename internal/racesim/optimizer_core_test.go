package racesim

import (
	"encoding/json"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cicadaclock/umango/internal/data"
	"github.com/cicadaclock/umango/internal/db"
	"github.com/cicadaclock/umango/internal/races"
	"github.com/cicadaclock/umango/internal/veteran"
)

func syntheticProblem() *OptimizerProblem {
	return &OptimizerProblem{
		Candidate: Contestant{Skills: []veteran.Skill{{SkillId: 100061, Level: 4}, {SkillId: 200062, Level: 1}}},
		SPBudget:  300,
		Groups: []SkillGroup{
			{GroupId: 20001, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 200012, Cost: 81, GradeDelta: 129}, {Tier: 2, SkillId: 200011, Cost: 180, GradeDelta: 174}}},
			{GroupId: 20006, OwnedSkillId: 200062, PinnedOption: -1, Options: []SkillOption{{SkillId: 200062}, {Tier: 1, SkillId: 200061, Cost: 99, GradeDelta: 45}}},
			{GroupId: 90006, PinnedOption: 1, Options: []SkillOption{{}, {Tier: 1, SkillId: 900061, Cost: 120, GradeDelta: 180}}},
			{GroupId: 20015, Excluded: true, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 200152, Cost: 50, GradeDelta: 129}}},
		},
	}
}

func TestOptimizerProblemHelpers(t *testing.T) {
	p := syntheticProblem()
	base := p.BaselineSelection()
	if !slices.Equal(base, SkillSelection{0, 0, 1, 0}) || !p.Feasible(base) {
		t.Fatalf("baseline %v feasible %v", base, p.Feasible(base))
	}
	sel := SkillSelection{1, 1, 1, 0}
	if p.Cost(sel) != 300 || p.GradeDelta(sel) != 354 || !p.Feasible(sel) {
		t.Fatalf("cost %d grade %d feasible %v", p.Cost(sel), p.GradeDelta(sel), p.Feasible(sel))
	}
	for _, bad := range []SkillSelection{{2, 1, 1, 0}, {0, 0, 0, 0}, {0, 0, 1, 1}, {0, 0, 1}, {3, 0, 1, 0}, {-1, 0, 1, 0}} {
		if p.Feasible(bad) {
			t.Fatalf("%v should be infeasible", bad)
		}
	}
	if p.CanonicalKey(sel) == p.CanonicalKey(base) || p.CanonicalKey(sel) != p.CanonicalKey(slices.Clone(sel)) {
		t.Fatal("canonical keys do not identify selections")
	}
	want := []LoadoutSkill{{100061, 4}, {200061, 1}, {200012, 1}, {900061, 1}}
	if got := p.FinalSkills(sel); !slices.Equal(got, want) {
		t.Fatalf("final skills %v, want %v", got, want)
	}
	if got := p.FinalSkills(SkillSelection{0, 0, 0, 0}); !slices.Equal(got, []LoadoutSkill{{100061, 4}, {200062, 1}}) {
		t.Fatalf("final skills without purchases %v", got)
	}
	if delta := PairedDelta(&LoadoutEval{PerRaceScores: []int32{10, 20, 30}}, &LoadoutEval{PerRaceScores: []int32{5, 20, 20}}); delta.Mean != 5 || delta.Max != 10 || delta.Min != 0 {
		t.Fatalf("paired delta %+v", delta)
	}
}

// optimizerFixture is a prepared problem on recent saved team rounds: a candidate made from the first
// teammate of the newest round of the lowest category, with hinted groups that include a skill for a
// distance the category never runs
type optimizerFixture struct {
	cfg        *OptimizerConfig
	ds         *data.DataStore
	problem    *OptimizerProblem
	eval       *LoadoutEvaluator
	stop       *atomic.Bool
	impossible int
}

func newOptimizerFixture(t *testing.T) *optimizerFixture {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files := Files{Directory: filepath.Join(root, "racesim")}
	if len(files.Missing()) > 0 {
		t.Skip("racesim engine files missing")
	}
	engine, err := Open(files)
	if err != nil {
		t.Skipf("race engine library does not support loadout batches: %v", err)
	}
	ttDir, err := races.TeamTrialResultsDirectory()
	if err != nil {
		t.Skip("no team trial results directory")
	}
	byCategory, err := ReadRecentTeamRounds(ttDir, 2)
	if err != nil {
		t.Skipf("no saved team trial rounds: %v", err)
	}
	ds := careerDataStore(t)
	category := slices.Min(slices.Collect(maps.Keys(byCategory)))
	round := &byCategory[category][0]
	var saved savedTeamRace
	if err := json.Unmarshal(round.SavedRace, &saved); err != nil {
		t.Fatal(err)
	}
	var horse races.RaceHorseData
	if err := json.Unmarshal(saved.Runners[round.Team[0].Index].Entry, &horse); err != nil {
		t.Fatal(err)
	}
	replaced := ContestantFromRaceHorse(horse, "Replaced")
	candidate := replaced
	candidate.TrainedCharaId = 0
	candidate.Name = "Candidate"
	candidate.Skills = slices.Clone(replaced.Skills[:min(len(replaced.Skills), 3)])

	impossibleDistance := 4
	if races.DistanceType(category) == races.Long {
		impossibleDistance = 1
	}
	s := CareerSnapshot{
		CardId: candidate.CardId, TalentLevel: 5, SkillPoint: 900,
		ProperDistanceShort: candidate.ProperDistance[0], ProperDistanceMile: candidate.ProperDistance[1],
		ProperDistanceMiddle: candidate.ProperDistance[2], ProperDistanceLong: candidate.ProperDistance[3],
		ProperRunningStyleNige: candidate.ProperRunningStyle[0], ProperRunningStyleSenko: candidate.ProperRunningStyle[1],
		ProperRunningStyleSashi: candidate.ProperRunningStyle[2], ProperRunningStyleOikomi: candidate.ProperRunningStyle[3],
	}
	for _, skill := range candidate.Skills {
		s.SkillArray = append(s.SkillArray, CareerSkill{skill.SkillId, skill.Level})
	}
	f := &optimizerFixture{ds: ds, stop: new(atomic.Bool)}
	generic := 0
	for _, skill := range ds.GeneralSkills() {
		grade := ds.SkillGrade(skill.Id)
		p, ok := ds.PurchasableSkill(skill.Id)
		if !ok || p.Rarity != 1 || p.GroupRate != 1 || skill.Id == excludedSkillId {
			continue
		}
		switch {
		case f.impossible == 0 && grade.DistanceType == impossibleDistance:
			f.impossible = skill.Id
		case generic < 6 && grade.DistanceType == 0 && grade.RunningStyle == 0 && (p.AbilityType1 == 27 || p.AbilityType1 == 31 || p.AbilityType1 == 9):
			generic++
		default:
			continue
		}
		s.SkillTipsArray = append(s.SkillTipsArray, CareerSkillTip{GroupId: skill.GroupId, Rarity: 1, Level: 3})
	}
	groups := BuildCareerSkillGroups(s, ds)
	score := 0
	for ds.FinalGrade(score) <= candidate.FinalGrade {
		score += 10
	}
	f.cfg = &OptimizerConfig{
		Engine:        engine,
		DataStore:     ds,
		Candidate:     candidate,
		Groups:        groups,
		SPBudget:      s.SkillPoint,
		BaseRankScore: score - 150,
		Replaced:      replaced,
		Category:      races.DistanceType(category),
		Rounds:        byCategory[category],
		Courses:       ds.TeamTrialPool(),
		Conditions:    ds.RaceConditions(),
		ScoreRules:    ds.ScoreRules(),
		VerifyTrials:  256,
		Seed:          9876,
	}
	f.problem, err = PrepareOptimizerProblem(f.cfg, f.stop)
	if err != nil {
		t.Fatal(err)
	}
	f.eval, err = NewLoadoutEvaluator(f.problem, f.stop)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.eval.Close)
	return f
}

func TestPrepareOptimizerProblemPrunesImpossibleSkills(t *testing.T) {
	f := newOptimizerFixture(t)
	p := f.problem
	if f.impossible == 0 {
		t.Fatal("no skill for a distance outside the category")
	}
	if !slices.ContainsFunc(p.PrunedOptions, func(o PrunedSkillInfo) bool { return o.SkillId == f.impossible }) {
		t.Fatalf("skill %d for another distance was not pruned: %+v", f.impossible, p.PrunedOptions)
	}
	options := 0
	for _, g := range p.Groups {
		if len(g.Options) < 2 {
			t.Fatalf("group %d kept no option", g.GroupId)
		}
		for i, o := range g.Options {
			options++
			if o.Tier != i || o.SkillId == f.impossible {
				t.Fatalf("group %d option %d: %+v", g.GroupId, i, o)
			}
		}
	}
	if len(p.Groups) == 0 {
		t.Fatal("every group was pruned")
	}
	for _, c := range p.Courses {
		if races.TeamTrialCategory(c.Distance, c.Ground) != p.Category {
			t.Fatalf("course %d is not a %v course", c.CourseSetId, p.Category)
		}
	}
	if !slices.IsSortedFunc(p.Courses, func(a, b db.TeamTrialRace) int {
		return a.Distance - b.Distance
	}) {
		t.Fatal("courses are not in ascending order of distance")
	}
	for _, r := range p.Rounds {
		if !slices.ContainsFunc(r.Team, func(m TeamRunner) bool { return m.TrainedCharaId == p.Teammate.TrainedCharaId }) {
			t.Fatal("a round without the replaced runner was kept")
		}
	}
	t.Logf("%d groups, %d options kept, %d pruned over %d rounds and %d courses", len(p.Groups), options, len(p.PrunedOptions), len(p.Rounds), len(p.Courses))

	cfg := *f.cfg
	cfg.Replaced.TrainedCharaId = -1
	fallback, err := PrepareOptimizerProblem(&cfg, f.stop)
	if err != nil {
		t.Fatal(err)
	}
	if len(fallback.Rounds) != len(cfg.Rounds) {
		t.Fatalf("fallback kept %d of %d rounds", len(fallback.Rounds), len(cfg.Rounds))
	}
}

// selections returns the baseline, the top option of the first group alone, and every group at its top option
func (f *optimizerFixture) selections() (base, single, all SkillSelection) {
	p := f.problem
	base = p.BaselineSelection()
	single = slices.Clone(base)
	single[0] = len(p.Groups[0].Options) - 1
	all = slices.Clone(base)
	for g := range p.Groups {
		all[g] = len(p.Groups[g].Options) - 1
	}
	return base, single, all
}

func TestLoadoutEvaluatorEvaluate(t *testing.T) {
	f := newOptimizerFixture(t)
	p, eval := f.problem, f.eval
	lobbies := eval.BuildLobbies(8, 1)
	trials := 8 * H2HSeedsPerLobby
	if len(lobbies) != 8 {
		t.Fatalf("%d lobbies, want 8", len(lobbies))
	}
	full := eval.BuildFullCourseLobbies(1, 2)
	if len(full) != len(p.Courses) {
		t.Fatalf("%d full-course lobbies for %d courses", len(full), len(p.Courses))
	}
	for i, lobby := range full {
		if int(lobby.CourseSetId) != p.Courses[i].CourseSetId || len(lobby.Seeds) != H2HSeedsPerLobby {
			t.Fatalf("full-course lobby %d runs course %d with %d seeds", i, lobby.CourseSetId, len(lobby.Seeds))
		}
	}

	base, single, all := f.selections()
	started := time.Now()
	evals, err := eval.Evaluate([]SkillSelection{base, single, all, slices.Clone(single)}, lobbies, true)
	if err != nil {
		t.Fatal(err)
	}
	if eval.BatchCalls() != 1 || eval.RacesSimulated() != 3*trials {
		t.Fatalf("%d batches, %d races, want 1 and %d", eval.BatchCalls(), eval.RacesSimulated(), 3*trials)
	}
	if !slices.Equal(evals[1].PerRaceScores, evals[3].PerRaceScores) || !slices.Equal(evals[3].Selection, single) {
		t.Fatal("a repeated selection did not share its evaluation")
	}
	grades := []int{-1}
	for _, sel := range []SkillSelection{base, single, all} {
		if !slices.Contains(grades, p.FinalGrade(sel)) {
			grades = append(grades, p.FinalGrade(sel))
		}
	}
	if !slices.Equal(eval.grades, grades) || len(grades) < 3 {
		t.Fatalf("prepared grades %v, want %v", eval.grades, grades)
	}
	bought := p.Groups[0].Options[single[0]].SkillId
	for k, e := range evals[:3] {
		if e.MeanScore <= 0 || len(e.PerRaceScores) != trials || len(e.PerRaceFlags) != trials || e.SPUsed != p.Cost(e.Selection) {
			t.Fatalf("evaluation %d: mean %.1f, %d races, SP %d", k, e.MeanScore, len(e.PerRaceScores), e.SPUsed)
		}
		points, skillScore := int64(0), (e.Breakdown[H2HScoreUniqueSkill]+e.Breakdown[H2HScoreRareSkill]+e.Breakdown[H2HScoreNormalSkill])*float64(trials)
		for _, c := range e.SkillCounts {
			if c.Activations > uint64(trials) {
				t.Fatalf("evaluation %d: skill %d activated in %d of %d races", k, c.SkillId, c.Activations, trials)
			}
			points += c.TotalPoints
		}
		if math.Abs(float64(points)-skillScore) > 1e-6 {
			t.Fatalf("evaluation %d: skill counts hold %d points, outcomes %.0f", k, points, skillScore)
		}
		if len(e.SkillCounts) != len(p.FinalSkills(e.Selection)) {
			t.Fatalf("evaluation %d: %d skill counts for %d skills", k, len(e.SkillCounts), len(p.FinalSkills(e.Selection)))
		}
	}
	if !slices.ContainsFunc(evals[1].SkillCounts, func(c H2HSkillCount) bool { return int(c.SkillId) == bought }) {
		t.Fatalf("no count of the bought skill %d", bought)
	}
	t.Logf("3 loadouts x %d races in %v, GPU %v: base %.1f, single %.1f, all %.1f", trials, time.Since(started), eval.UsedGPU(), evals[0].MeanScore, evals[1].MeanScore, evals[2].MeanScore)

	alone, err := eval.Evaluate([]SkillSelection{single}, lobbies, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(alone[0].PerRaceScores, evals[1].PerRaceScores) || alone[0].SkillCounts != nil {
		t.Fatal("a selection scored differently in another batch on the same lobbies")
	}

	withMate, teammate, err := eval.EvaluateWithTeammate([]SkillSelection{base, single}, lobbies, true)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(withMate[0].PerRaceScores, evals[0].PerRaceScores) || !slices.Equal(withMate[1].PerRaceScores, evals[1].PerRaceScores) {
		t.Fatal("adding the teammate changed the selections' races")
	}
	if teammate.MeanScore <= 0 || len(teammate.PerRaceScores) != trials || teammate.Selection != nil {
		t.Fatalf("teammate: %+v", teammate.MeanScore)
	}
	if !slices.ContainsFunc(teammate.SkillCounts, func(c H2HSkillCount) bool { return c.Activations > 0 }) {
		t.Fatal("no skill of the teammate activated")
	}
	delta := PairedDelta(&withMate[1], &teammate)
	if math.Abs(delta.Mean-(withMate[1].MeanScore-teammate.MeanScore)) > 1e-9 || delta.CI95Half <= 0 || delta.StdErr <= 0 {
		t.Fatalf("paired delta vs teammate %+v", delta)
	}
	t.Logf("single vs teammate: %+.1f ± %.1f (z %.2f)", delta.Mean, delta.CI95Half, delta.ZScore)

	marginals, err := eval.ScreenSingleSkills(lobbies)
	if err != nil {
		t.Fatal(err)
	}
	options := 0
	for _, g := range p.Groups {
		if !g.Excluded && g.PinnedOption < 0 {
			options += len(g.Options) - 1
		}
	}
	if len(marginals) != options {
		t.Fatalf("%d marginals for %d options", len(marginals), options)
	}
	k := slices.IndexFunc(marginals, func(m SingleSkillMarginal) bool { return m.GroupIdx == 0 && m.OptIdx == single[0] })
	if k < 0 || math.Abs(marginals[k].MeanDelta-(evals[1].MeanScore-evals[0].MeanScore)) > 1e-9 {
		t.Fatalf("marginal of the first group: %+v", marginals[k])
	}
	for _, m := range marginals {
		if m.ProcRate < 0 || m.ProcRate > 1 || (m.Option.Cost > 0 && math.Abs(m.ScorePerSP*float64(m.Option.Cost)-m.MeanDelta) > 1e-9) {
			t.Fatalf("marginal %+v", m)
		}
		t.Logf("%-28s cost %3d proc %5.1f%% delta %+7.1f z %+.2f", m.Option.Name, m.Option.Cost, 100*m.ProcRate, m.MeanDelta, m.ZScore)
	}
}

// greedyStrategy buys options in descending order of score per skill point while they fit
type greedyStrategy struct{}

func (greedyStrategy) Name() string { return "greedy" }

func (greedyStrategy) Optimize(ctx *OptimizeContext) (OptimizeResult, error) {
	started := time.Now()
	p := ctx.Problem
	marginals, err := ctx.Eval.ScreenSingleSkills(ctx.Eval.BuildLobbies(8, 1))
	if err != nil {
		return OptimizeResult{}, err
	}
	order := slices.Clone(marginals)
	slices.SortFunc(order, func(a, b SingleSkillMarginal) int { return int(math.Copysign(1, b.ScorePerSP-a.ScorePerSP)) })
	sel := p.BaselineSelection()
	var finalists []SkillSelection
	for _, m := range order {
		next := slices.Clone(sel)
		next[m.GroupIdx] = m.OptIdx
		if m.MeanDelta > 0 && p.Feasible(next) {
			sel = next
			finalists = append([]SkillSelection{slices.Clone(sel)}, finalists...)
		}
	}
	return p.VerifyFinalists(ctx, finalists, marginals, "greedy", started)
}

func TestRunOptimizerVerifiesFinalists(t *testing.T) {
	f := newOptimizerFixture(t)
	var stages []string
	result, err := RunOptimizer(f.cfg, greedyStrategy{}, f.stop, func(p OptimizeProgress) { stages = append(stages, p.Stage) })
	if err != nil {
		t.Fatal(err)
	}
	if result.StrategyName != "greedy" || result.VerifyTrials != 256 || len(result.Best.PerRaceScores) != 256 || len(result.Teammate.PerRaceScores) != 256 {
		t.Fatalf("result: %s, %d verify races", result.StrategyName, result.VerifyTrials)
	}
	if !slices.Equal(stages, []string{"verify", "done"}) || result.RacesSimulated <= 0 || result.Elapsed <= 0 {
		t.Fatalf("stages %v, %d races", stages, result.RacesSimulated)
	}
	if math.Abs(result.DeltaVsBase.Mean-(result.Best.MeanScore-result.Baseline.MeanScore)) > 1e-9 ||
		math.Abs(result.DeltaVsMate.Mean-(result.Best.MeanScore-result.Teammate.MeanScore)) > 1e-9 {
		t.Fatalf("deltas %+v %+v", result.DeltaVsBase, result.DeltaVsMate)
	}
	for _, alt := range result.Alternatives {
		if alt.MeanScore > result.Best.MeanScore {
			t.Fatal("an alternative beat the best selection")
		}
	}
	if result.Best.SPUsed > f.cfg.SPBudget || len(result.Best.SkillCounts) == 0 {
		t.Fatalf("best spends %d of %d SP with %d skill counts", result.Best.SPUsed, f.cfg.SPBudget, len(result.Best.SkillCounts))
	}
	t.Logf("best %.1f (SP %d) vs base %+.1f ± %.1f, vs teammate %+.1f ± %.1f, %d alternatives, %d races in %v, GPU %v",
		result.Best.MeanScore, result.Best.SPUsed, result.DeltaVsBase.Mean, result.DeltaVsBase.CI95Half,
		result.DeltaVsMate.Mean, result.DeltaVsMate.CI95Half, len(result.Alternatives), result.RacesSimulated, result.Elapsed, result.UsedGPU)
}

// TestCandidateIdenticalToTeammateScoresTheSame seats a candidate with the replaced runner's skills,
// stats and final grade, which must earn the teammate's score in every race of the shared batch
func TestCandidateIdenticalToTeammateScoresTheSame(t *testing.T) {
	f := newOptimizerFixture(t)
	cfg := *f.cfg
	cfg.Candidate.Skills = cfg.Replaced.Skills
	cfg.Groups = nil
	score := 0
	for f.ds.FinalGrade(score) <= cfg.Replaced.FinalGrade {
		score += 10
	}
	cfg.BaseRankScore = score - 1
	p, err := PrepareOptimizerProblem(&cfg, f.stop)
	if err != nil {
		t.Fatal(err)
	}
	eval, err := NewLoadoutEvaluator(p, f.stop)
	if err != nil {
		t.Fatal(err)
	}
	defer eval.Close()
	if p.Candidate.FinalGrade != cfg.Replaced.FinalGrade {
		t.Fatalf("candidate grade %d, teammate %d", p.Candidate.FinalGrade, cfg.Replaced.FinalGrade)
	}
	evals, teammate, err := eval.EvaluateWithTeammate([]SkillSelection{p.BaselineSelection()}, eval.BuildLobbies(8, 3), true)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(evals[0].PerRaceScores, teammate.PerRaceScores) || !slices.Equal(evals[0].PerRaceFlags, teammate.PerRaceFlags) {
		delta := PairedDelta(&evals[0], &teammate)
		t.Fatalf("identical candidate differs from the teammate: %+v", delta)
	}
	if d := PairedDelta(&evals[0], &teammate); d.Mean != 0 || d.StdDev != 0 || d.Significant {
		t.Fatalf("paired delta of identical runners %+v", d)
	}
	t.Logf("identical candidate matches the teammate in all %d races, mean %.1f", len(teammate.PerRaceScores), teammate.MeanScore)
}
