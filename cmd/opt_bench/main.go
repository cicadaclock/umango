// Command opt_bench benchmarks the Team Trials skill-combination optimization strategies
// head-to-head on real saved team trial rounds and veterans, using a disjoint held-out CRN test
// batch on the GPU so comparisons have no winner's curse.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/cicadaclock/umango/internal/data"
	"github.com/cicadaclock/umango/internal/races"
	"github.com/cicadaclock/umango/internal/racesim"
	"github.com/cicadaclock/umango/internal/veteran"
)

const heldOutStream uint64 = 1 << 60

var categoryOrder = []races.DistanceType{
	races.Dirt,
	races.Sprint,
	races.Mile,
	races.Medium,
	races.Long,
}

func main() {
	presetName := flag.String("preset", "balanced", "optimizer preset: quick, balanced, thorough")
	stratFilter := flag.String("strategies", "mckp,memetic,surrogate,beam", "comma-separated strategies: mckp,memetic,surrogate,beam")
	verifyTrials := flag.Int("verify", 512, "verification races inside each strategy")
	heldOutTrials := flag.Int("heldout", 1024, "disjoint held-out test races per finalist")
	poolSize := flag.Int("pool", 32, "target hinted skill pool size per career instance")
	recentFiles := flag.Int("files", 8, "recent team trial files to sample fields from")
	flag.Parse()

	var preset racesim.OptimizePreset
	switch *presetName {
	case "quick":
		preset = racesim.PresetQuick
	case "balanced":
		preset = racesim.PresetBalanced
	case "thorough":
		preset = racesim.PresetThorough
	default:
		log.Fatalf("unknown preset %q", *presetName)
	}

	ds, err := data.Init()
	if err != nil {
		log.Fatalf("load master.mdb: %v", err)
	}
	engine, err := racesim.Open(racesim.Locate())
	if err != nil {
		log.Fatalf("open racesim: %v", err)
	}
	vetPath, err := veteran.DefaultFilePath()
	if err != nil {
		log.Fatalf("veteran path: %v", err)
	}
	vetFile, err := os.Open(vetPath)
	if err != nil {
		log.Fatalf("open veterans: %v", err)
	}
	vets, err := veteran.Decode(vetFile)
	vetFile.Close()
	if err != nil {
		log.Fatalf("decode veterans: %v", err)
	}
	ttDir, err := races.TeamTrialResultsDirectory()
	if err != nil {
		log.Fatalf("TT dir: %v", err)
	}
	recentRounds, err := racesim.ReadRecentTeamRounds(ttDir, *recentFiles)
	if err != nil {
		log.Fatalf("read TT rounds: %v", err)
	}

	allStrategies := map[string]racesim.OptimizerStrategy{
		"mckp":      racesim.StrategyMCKPLS{},
		"memetic":   racesim.StrategyMemeticCEM{},
		"surrogate": racesim.StrategySurrogateBO{},
		"beam":      racesim.StrategyBeam{},
	}
	var strategies []racesim.OptimizerStrategy
	for _, token := range strings.Split(*stratFilter, ",") {
		key := strings.TrimSpace(strings.ToLower(token))
		if key == "" {
			continue
		}
		strat, ok := allStrategies[key]
		if !ok {
			log.Fatalf("unknown strategy %q", token)
		}
		strategies = append(strategies, strat)
	}
	if len(strategies) == 0 {
		log.Fatalf("no strategies selected")
	}

	fmt.Printf("=== Umango Skill Optimizer GPU Benchmark ===\n")
	fmt.Printf("GPU available: %v | Preset: %s | Pool target: %d | Verify: %d | Held-out: %d\n\n",
		engine.RunsSkillTrialsOnGpu(), *presetName, *poolSize, *verifyTrials, *heldOutTrials)

	type aggStats struct {
		sumHeldOut float64
		sumVsHuman float64
		sumVsBase  float64
		sumGap     float64
		sumSec     float64
		sumRaces   int
		wins       int
		count      int
	}
	agg := make([]aggStats, len(strategies))

	for catIdx, cat := range categoryOrder {
		rounds := recentRounds[int(cat)]
		if len(rounds) == 0 {
			fmt.Printf("[%s] skipped (no saved TT rounds)\n", cat)
			continue
		}
		rng := rand.New(rand.NewPCG(uint64(20261231+catIdx*97), 1))
		vet, ok := pickVeteranForCategory(vets, ds, cat)
		if !ok {
			fmt.Printf("[%s] skipped (no matching veteran)\n", cat)
			continue
		}
		replaced := pickReplacedFromRound(rounds[0], ds)
		career, humanSkills, err := synthesizeCareerFromVeteran(vet, ds, *poolSize, rng)
		if err != nil {
			fmt.Printf("[%s] skipped: %v\n", cat, err)
			continue
		}

		stop := &atomic.Bool{}
		cfg := &racesim.OptimizerConfig{
			Engine:       engine,
			DataStore:    ds,
			Career:       career,
			Replaced:     replaced,
			Category:     cat,
			MoodMode:     racesim.H2HMoodRandom,
			Rounds:       rounds,
			Courses:      ds.TeamTrialPool(),
			Conditions:   ds.RaceConditions(),
			ScoreRules:   ds.ScoreRules(),
			Preset:       preset,
			VerifyTrials: *verifyTrials,
			Seed:         int64(1000 + catIdx*13),
		}
		problem, err := racesim.PrepareOptimizerProblem(cfg, stop)
		if err != nil {
			fmt.Printf("[%s] prepare error: %v\n", cat, err)
			continue
		}
		humanSel := selectionForSkills(problem, humanSkills)

		fmt.Printf("## Category: %s | Candidate: %s | Replacing: %s | SP: %d | Groups: %d (Pruned: %d)\n",
			cat, problem.Candidate.Name, problem.Teammate.Name, problem.SPBudget, len(problem.Groups), len(problem.PrunedOptions))

		// Measure empirical CRN correlation rho on 1-swap pairs on the first category
		if catIdx == 0 {
			eval, err := racesim.NewLoadoutEvaluator(problem, stop)
			if err == nil {
				rho1, rhoSwap := measureCRNCorrelation(problem, eval, humanSel)
				fmt.Printf("Empirical CRN correlation (256 races): 1-skill rho=%.4f, 1-swap rho=%.4f\n", rho1, rhoSwap)
				eval.Close()
			}
		}

		results := make([]racesim.OptimizeResult, len(strategies))
		for sIdx, strat := range strategies {
			eval, err := racesim.NewLoadoutEvaluator(problem, stop)
			if err != nil {
				log.Fatalf("new evaluator: %v", err)
			}
			res, err := strat.Optimize(&racesim.OptimizeContext{
				Problem:      problem,
				Eval:         eval,
				Preset:       preset,
				VerifyTrials: *verifyTrials,
				Seed:         cfg.Seed,
				Stop:         stop,
			})
			eval.Close()
			if err != nil {
				log.Fatalf("[%s] strategy %s failed: %v", cat, strat.Name(), err)
			}
			results[sIdx] = res
		}

		// Evaluate Baseline, Human Kit, and all 4 Strategy winners together in ONE disjoint held-out CRN batch!
		heldEval, err := racesim.NewLoadoutEvaluator(problem, stop)
		if err != nil {
			log.Fatalf("held-out evaluator: %v", err)
		}
		heldLobbies := heldEval.BuildLobbies((*heldOutTrials+racesim.H2HSeedsPerLobby-1)/racesim.H2HSeedsPerLobby, heldOutStream)
		sels := make([]racesim.SkillSelection, 0, 2+len(strategies))
		sels = append(sels, problem.BaselineSelection(), humanSel)
		for _, r := range results {
			sels = append(sels, r.Best.Selection)
		}
		heldEvals, mateEval, err := heldEval.EvaluateWithTeammate(sels, heldLobbies, false)
		heldEval.Close()
		if err != nil {
			log.Fatalf("[%s] held-out eval failed: %v", cat, err)
		}

		baseHeld := &heldEvals[0]
		humanHeld := &heldEvals[1]
		bestStratIdx := 0
		for i := 1; i < len(strategies); i++ {
			if heldEvals[2+i].MeanScore > heldEvals[2+bestStratIdx].MeanScore {
				bestStratIdx = i
			}
		}

		fmt.Printf("| Strategy | Held-Out Mean | vs Base | vs Human | vs Mate | Search Est | Opt Gap | SP Used | Time | Races (R/s) |\n")
		fmt.Printf("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
		fmt.Printf("| Baseline (buy none) | %.1f | +0.0 | %+.1f | %+.1f | - | - | 0 | - | - |\n",
			baseHeld.MeanScore, baseHeld.MeanScore-humanHeld.MeanScore, baseHeld.MeanScore-mateEval.MeanScore)
		fmt.Printf("| Human Veteran Kit | %.1f | %+.1f | +0.0 | %+.1f | - | - | %d | - | - |\n",
			humanHeld.MeanScore, humanHeld.MeanScore-baseHeld.MeanScore, humanHeld.MeanScore-mateEval.MeanScore, problem.Cost(humanSel))
		fmt.Printf("| Replaced Teammate | %.1f | %+.1f | %+.1f | +0.0 | - | - | - | - | - |\n",
			mateEval.MeanScore, mateEval.MeanScore-baseHeld.MeanScore, mateEval.MeanScore-humanHeld.MeanScore)

		for i, strat := range strategies {
			ev := &heldEvals[2+i]
			r := results[i]
			dBase := racesim.PairedDelta(ev, baseHeld)
			dHuman := racesim.PairedDelta(ev, humanHeld)
			dMate := racesim.PairedDelta(ev, &mateEval)
			gap := r.Best.MeanScore - ev.MeanScore
			sec := r.Elapsed.Seconds()
			rps := float64(r.RacesSimulated) / math.Max(sec, 1e-6)
			mark := ""
			if i == bestStratIdx {
				mark = " *"
				agg[i].wins++
			}
			fmt.Printf("| %s%s | %.1f | %+.1f (±%.0f) | %+.1f (±%.0f) | %+.1f | %.1f | %+.1f | %d/%d | %.1fs | %dk (%.0f/s) |\n",
				strat.Name(), mark, ev.MeanScore, dBase.Mean, dBase.CI95Half, dHuman.Mean, dHuman.CI95Half,
				dMate.Mean, r.Best.MeanScore, gap, ev.SPUsed, problem.SPBudget, sec, r.RacesSimulated/1000, rps)

			agg[i].sumHeldOut += ev.MeanScore
			agg[i].sumVsHuman += dHuman.Mean
			agg[i].sumVsBase += dBase.Mean
			agg[i].sumGap += gap
			agg[i].sumSec += sec
			agg[i].sumRaces += r.RacesSimulated
			agg[i].count++
		}
		fmt.Println()
	}

	fmt.Printf("## Overall Summary Across Categories\n")
	fmt.Printf("| Strategy | Wins | Avg Held-Out | Avg vs Human | Avg vs Base | Avg Opt Gap | Avg Time | Avg Races |\n")
	fmt.Printf("|---|---:|---:|---:|---:|---:|---:|---:|\n")
	for i, strat := range strategies {
		a := agg[i]
		if a.count == 0 {
			continue
		}
		n := float64(a.count)
		fmt.Printf("| %s | %d/%d | %.1f | %+.1f | %+.1f | %+.1f | %.1fs | %dk |\n",
			strat.Name(), a.wins, a.count, a.sumHeldOut/n, a.sumVsHuman/n, a.sumVsBase/n, a.sumGap/n, a.sumSec/n, (a.sumRaces/a.count)/1000)
	}
}

func pickVeteranForCategory(vets *veteran.VeteranSlice, ds *data.DataStore, cat races.DistanceType) (veteran.Veteran, bool) {
	bestIdx := -1
	bestScore := -1
	for i := range vets.Len() {
		v := vets.Get(i)
		if v.BestTTCategory() != int(cat) {
			continue
		}
		purch := 0
		for _, s := range v.SkillArray {
			if _, ok := ds.PurchasableSkill(s.SkillId); ok {
				purch++
			}
		}
		if purch < 6 {
			continue
		}
		score := v.RankScore + purch*50
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return veteran.Veteran{}, false
	}
	return vets.Get(bestIdx), true
}

func pickReplacedFromRound(round racesim.TeamRound, ds *data.DataStore) racesim.Contestant {
	if len(round.Team) == 0 {
		return racesim.Contestant{}
	}
	runner := round.Team[0]
	var saved struct {
		Runners []struct {
			Entry json.RawMessage `json:"responseHorseData"`
		} `json:"raceHorse"`
	}
	if err := json.Unmarshal(round.SavedRace, &saved); err == nil && runner.Index < len(saved.Runners) {
		var horse races.RaceHorseData
		if err := json.Unmarshal(saved.Runners[runner.Index].Entry, &horse); err == nil && horse.CardId != 0 {
			name := ds.CharaName(horse.CharaId)
			if name == "" {
				name = ds.CharaName(ds.CardChara(horse.CardId))
			}
			c := racesim.ContestantFromRaceHorse(horse, name)
			if c.CharaId == 0 {
				c.CharaId = ds.CardChara(horse.CardId)
			}
			return c
		}
	}
	skills := make([]veteran.Skill, len(runner.SkillIds))
	for i, id := range runner.SkillIds {
		skills[i] = veteran.Skill{SkillId: id, Level: 1}
	}
	return racesim.Contestant{
		TrainedCharaId: runner.TrainedCharaId,
		CharaId:        runner.CharaId,
		Name:           ds.CharaName(runner.CharaId),
		Skills:         skills,
	}
}

func synthesizeCareerFromVeteran(v veteran.Veteran, ds *data.DataStore, targetPool int, rng *rand.Rand) (racesim.CareerSnapshot, []int, error) {
	var owned []racesim.CareerSkill
	var boughtIds []int
	hintMap := make(map[[2]int]int)
	usedGroups := make(map[int]bool)

	hintLevel := func() int {
		u := rng.Float64()
		switch {
		case u < 0.30:
			return 0
		case u < 0.55:
			return 1
		case u < 0.75:
			return 2
		case u < 0.90:
			return 3
		case u < 0.97:
			return 4
		default:
			return 5
		}
	}

	for _, s := range v.SkillArray {
		ps, ok := ds.PurchasableSkill(s.SkillId)
		if !ok {
			owned = append(owned, racesim.CareerSkill{SkillId: s.SkillId, Level: max(s.Level, 1)})
			continue
		}
		boughtIds = append(boughtIds, s.SkillId)
		usedGroups[ps.GroupId] = true
		key := [2]int{ps.GroupId, ps.Rarity}
		if _, exists := hintMap[key]; !exists {
			hintMap[key] = hintLevel()
		}
		if ps.Rarity == 2 {
			wKey := [2]int{ps.GroupId, 1}
			if _, exists := hintMap[wKey]; !exists {
				hintMap[wKey] = hintLevel()
			}
		}
	}

	// Add realistic extra hinted general skills up to targetPool groups
	general := slices.Clone(ds.GeneralSkills())
	rng.Shuffle(len(general), func(i, j int) { general[i], general[j] = general[j], general[i] })
	for _, g := range general {
		if len(usedGroups) >= targetPool {
			break
		}
		ps, ok := ds.PurchasableSkill(g.Id)
		if !ok || usedGroups[ps.GroupId] {
			continue
		}
		usedGroups[ps.GroupId] = true
		hintMap[[2]int{ps.GroupId, ps.Rarity}] = hintLevel()
	}

	tips := make([]racesim.CareerSkillTip, 0, len(hintMap))
	for k, lv := range hintMap {
		tips = append(tips, racesim.CareerSkillTip{GroupId: k[0], Rarity: k[1], Level: lv})
	}
	fastLearner := rng.Float64() < 0.35
	var effects []int
	effectDiscount := 0
	if fastLearner {
		effects = []int{7}
		effectDiscount = 10
	}

	snap := racesim.CareerSnapshot{
		SchemaVersion:            1,
		IsFinalScreen:            true,
		CharaId:                  ds.CardChara(v.CardId),
		CardId:                   v.CardId,
		Speed:                    v.Speed,
		Stamina:                  v.Stamina,
		Power:                    v.Power,
		Wit:                      v.Wit,
		Guts:                     v.Guts,
		Fans:                     v.Fans,
		Rarity:                   v.Rarity,
		RaceRunningStyle:         v.RunningStyle,
		TalentLevel:              v.TalentLevel,
		Turn:                     78,
		State:                    3,
		ProperDistanceShort:      v.ProperDistanceShort,
		ProperDistanceMile:       v.ProperDistanceMile,
		ProperDistanceMiddle:     v.ProperDistanceMiddle,
		ProperDistanceLong:       v.ProperDistanceLong,
		ProperRunningStyleNige:   v.ProperRunningStyleNige,
		ProperRunningStyleSenko:  v.ProperRunningStyleSenko,
		ProperRunningStyleSashi:  v.ProperRunningStyleSashi,
		ProperRunningStyleOikomi: v.ProperRunningStyleOikomi,
		ProperGroundTurf:         v.ProperGroundTurf,
		ProperGroundDirt:         v.ProperGroundDirt,
		HasFastLearner:           fastLearner,
		CharaEffectDiscount:      &effectDiscount,
		SkillTipsRate:            data.DefaultHintDiscounts[:],
		SkillArray:               owned,
		SkillTipsArray:           tips,
		CharaEffectIdArray:       effects,
	}

	// Compute the exact discounted SP budget of the veteran's actual bought kit
	groups := racesim.BuildCareerSkillGroups(snap, ds)
	budget := 0
	boughtSet := make(map[int]bool, len(boughtIds))
	for _, id := range boughtIds {
		boughtSet[id] = true
	}
	for _, grp := range groups {
		for _, opt := range grp.Options[1:] {
			if boughtSet[opt.SkillId] {
				budget += opt.Cost
				break
			}
		}
	}
	if budget < 600 {
		budget = 1400
	}
	snap.SkillPoint = budget
	return snap, boughtIds, nil
}

func selectionForSkills(p *racesim.OptimizerProblem, skillIds []int) racesim.SkillSelection {
	sel := p.BaselineSelection()
	want := make(map[int]bool, len(skillIds))
	for _, id := range skillIds {
		want[id] = true
	}
	for g, grp := range p.Groups {
		for o := len(grp.Options) - 1; o >= 1; o-- {
			if want[grp.Options[o].SkillId] {
				sel[g] = o
				break
			}
		}
	}
	return sel
}

func measureCRNCorrelation(p *racesim.OptimizerProblem, eval *racesim.LoadoutEvaluator, ref racesim.SkillSelection) (rho1, rhoSwap float64) {
	if len(p.Groups) < 3 {
		return 0, 0
	}
	lobbies := eval.BuildLobbies(8, 99991) // 256 races
	s1 := slices.Clone(ref)
	// Toggle one skill
	toggled := -1
	for g := range p.Groups {
		if s1[g] > 0 {
			s1[g] = 0
			toggled = g
			break
		}
	}
	s2 := slices.Clone(s1)
	for g := range p.Groups {
		if g != toggled && s2[g] == 0 && len(p.Groups[g].Options) > 1 {
			s2[g] = 1
			break
		}
	}
	evs, err := eval.Evaluate([]racesim.SkillSelection{ref, s1, s2}, lobbies, false)
	if err != nil {
		return 0, 0
	}
	return pearson(evs[0].PerRaceScores, evs[1].PerRaceScores), pearson(evs[0].PerRaceScores, evs[2].PerRaceScores)
}

func pearson(a, b []int32) float64 {
	n := float64(len(a))
	if n == 0 {
		return 0
	}
	var ma, mb float64
	for i := range a {
		ma += float64(a[i]) / n
		mb += float64(b[i]) / n
	}
	var num, va, vb float64
	for i := range a {
		da, db := float64(a[i])-ma, float64(b[i])-mb
		num += da * db
		va += da * da
		vb += db * db
	}
	if va == 0 || vb == 0 {
		return 0
	}
	return num / math.Sqrt(va*vb)
}
