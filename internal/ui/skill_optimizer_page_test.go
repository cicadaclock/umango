package ui

import (
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget/material"
	"github.com/cicadaclock/umango/internal/races"
	"github.com/cicadaclock/umango/internal/racesim"
)

func testTheme(t *testing.T) *material.Theme {
	t.Helper()
	fontData, err := os.ReadFile(filepath.Join("..", "..", "assets", "font", "Inter-VariableFont_opsz,wght.ttf"))
	if err != nil {
		t.Fatalf("read test font: %v", err)
	}
	shaper, err := newShaper(fontData, false)
	if err != nil {
		t.Fatalf("create test shaper: %v", err)
	}
	return newTheme(shaper)
}

func syntheticTTSummary() races.TTUmaSummary {
	type entry struct {
		id, chara, card int
		cat             races.DistanceType
		style           races.RunStyle
	}
	members := []entry{
		{101, 1001, 100101, races.Sprint, races.Front},
		{102, 1002, 100201, races.Sprint, races.Pace},
		{103, 1003, 100301, races.Sprint, races.Late},
		{201, 1004, 100401, races.Mile, races.Front},
		{202, 1005, 100501, races.Mile, races.Pace},
		{203, 1006, 100601, races.Mile, races.Late},
		{301, 1007, 100701, races.Medium, races.Pace},
		{302, 1008, 100801, races.Medium, races.Late},
		{303, 1009, 100901, races.Medium, races.End},
		{401, 1010, 101001, races.Long, races.Front},
		{402, 1011, 101101, races.Long, races.Pace},
		{403, 1012, 101201, races.Long, races.End},
		{501, 1013, 101301, races.Dirt, races.Front},
		{502, 1014, 101401, races.Dirt, races.Pace},
		{503, 1015, 101501, races.Dirt, races.Late},
	}
	s := races.TTUmaSummary{FieldedCount: len(members)}
	for _, m := range members {
		s.TrainedCharaIds = append(s.TrainedCharaIds, m.id)
		s.CharaData = append(s.CharaData, races.RaceHorseData{
			TrainedCharaId: m.id,
			CharaId:        m.chara,
			CardId:         m.card,
			RunningStyle:   m.style,
			Speed:          1200,
			Stamina:        850,
			Power:          950,
			Guts:           600,
			Wit:            800,
		})
		s.Scores = append(s.Scores, races.ScoreArray{})
		s.ScoreBreakdowns = append(s.ScoreBreakdowns, races.ScoreBreakdown{})
		s.DistanceTypes = append(s.DistanceTypes, m.cat)
		s.SkillActivations = append(s.SkillActivations, map[int]int{})
		s.SpurtRaces = append(s.SpurtRaces, 0)
		s.FullSpurts = append(s.FullSpurts, 0)
	}
	return s
}

func syntheticCareerSnapshot() racesim.CareerSnapshot {
	discount := 10
	return racesim.CareerSnapshot{
		SchemaVersion:            1,
		IsFinalScreen:            true,
		CharaId:                  1010,
		CardId:                   101001,
		Speed:                    1250,
		Stamina:                  900,
		Power:                    1050,
		Guts:                     620,
		Wit:                      920,
		Turn:                     78,
		SkillPoint:               2400,
		RaceRunningStyle:         int(races.Pace),
		TalentLevel:              5,
		ProperGroundTurf:         3,
		ProperGroundDirt:         8,
		ProperDistanceShort:      4,
		ProperDistanceMile:       8,
		ProperDistanceMiddle:     6,
		ProperDistanceLong:       2,
		ProperRunningStyleNige:   5,
		ProperRunningStyleSenko:  8,
		ProperRunningStyleSashi:  7,
		ProperRunningStyleOikomi: 2,
		HasFastLearner:           true,
		CharaEffectDiscount:      &discount,
		SkillArray:               []racesim.CareerSkill{{SkillId: 100101, Level: 4}},
	}
}

func syntheticSkillGroups() []racesim.SkillGroup {
	return []racesim.SkillGroup{
		{
			GroupId:      20001,
			OwnedLevel:   1,
			PinnedOption: -1,
			Options: []racesim.SkillOption{
				{Tier: 0},
				{Tier: 1, SkillId: 200012, Name: "Corner Recovery ○", Rarity: 1, Role: racesim.RoleRecovery, Cost: 120, HintLevel: 3, Steps: []int{200012}},
				{Tier: 2, SkillId: 200011, Name: "Swinging Maestro", Rarity: 2, Role: racesim.RoleRecovery, Cost: 260, HintLevel: 2, Steps: []int{200012, 200011}},
			},
		},
		{
			GroupId:      20002,
			OwnedLevel:   1,
			PinnedOption: -1,
			Options: []racesim.SkillOption{
				{Tier: 0},
				{Tier: 1, SkillId: 200021, Name: "Professor of Curvature", Rarity: 2, Role: racesim.RoleSpeed, Cost: 290, HintLevel: 1, Steps: []int{200022, 200021}},
			},
		},
		{
			GroupId:      20003,
			OwnedLevel:   1,
			PinnedOption: -1,
			Options: []racesim.SkillOption{
				{Tier: 0},
				{Tier: 1, SkillId: 200031, Name: "Turf Straightaways ○", Rarity: 1, Role: racesim.RoleSpeed, Cost: 130, HintLevel: 0, Steps: []int{200031}},
			},
		},
	}
}

func syntheticOptimizeResult(groups []racesim.SkillGroup) optRunResult {
	bestScores := []int32{27400, 27600, 27200, 27800}
	altScores := []int32{27150, 27350, 27050, 27550}
	baseScores := []int32{24100, 24300, 24000, 24400}
	mateScores := []int32{25900, 26100, 25800, 26200}

	best := racesim.LoadoutEval{
		Selection:     racesim.SkillSelection{2, 1, 0},
		SPUsed:        550,
		MeanScore:     27500,
		StdDev:        240,
		WinRate:       0.425,
		Top3Rate:      0.78,
		FullSpurtRate: 0.96,
		HPOutRate:     0.02,
		Breakdown:     [racesim.H2HScoreCategories]float64{10200, 1400, 2100, 500, 2000, 6200, 2400, 900, 1600, 200},
		PerRaceScores: bestScores,
		SkillCounts: []racesim.H2HSkillCount{
			{SkillId: 200011, Activations: 4, Events: 4, TotalPoints: 4800},
			{SkillId: 200021, Activations: 3, Events: 3, TotalPoints: 3600},
		},
	}
	alt := racesim.LoadoutEval{
		Selection:     racesim.SkillSelection{1, 1, 0},
		SPUsed:        410,
		MeanScore:     27275,
		StdDev:        250,
		WinRate:       0.39,
		Top3Rate:      0.75,
		FullSpurtRate: 0.91,
		HPOutRate:     0.05,
		Breakdown:     [racesim.H2HScoreCategories]float64{10050, 1350, 2050, 500, 2000, 5950, 2675, 900, 1600, 200},
		PerRaceScores: altScores,
		SkillCounts: []racesim.H2HSkillCount{
			{SkillId: 200012, Activations: 4, Events: 4, TotalPoints: 2000},
			{SkillId: 200021, Activations: 3, Events: 3, TotalPoints: 3600},
		},
	}
	base := racesim.LoadoutEval{
		Selection:     racesim.SkillSelection{0, 0, 0},
		SPUsed:        0,
		MeanScore:     24200,
		StdDev:        310,
		WinRate:       0.24,
		Top3Rate:      0.58,
		FullSpurtRate: 0.80,
		HPOutRate:     0.12,
		Breakdown:     [racesim.H2HScoreCategories]float64{9200, 1100, 1900, 400, 2000, 4200, 2700, 900, 1600, 200},
		PerRaceScores: baseScores,
	}
	mate := racesim.LoadoutEval{
		MeanScore:     26000,
		StdDev:        280,
		WinRate:       0.33,
		Top3Rate:      0.69,
		FullSpurtRate: 0.90,
		HPOutRate:     0.06,
		Breakdown:     [racesim.H2HScoreCategories]float64{9700, 1250, 2000, 450, 2000, 5200, 2700, 900, 1600, 200},
		PerRaceScores: mateScores,
	}
	return optRunResult{
		result: racesim.OptimizeResult{
			StrategyName: "Interaction Surrogate BO",
			Best:         best,
			Baseline:     base,
			Teammate:     mate,
			Alternatives: []racesim.LoadoutEval{alt},
			DeltaVsBase:  racesim.PairedDelta(&best, &base),
			DeltaVsMate:  racesim.PairedDelta(&best, &mate),
			SingleMarginals: []racesim.SingleSkillMarginal{
				{GroupIdx: 0, OptIdx: 1, Option: groups[0].Options[1], MeanDelta: 620, ScorePerSP: 5.17, ProcRate: 0.92},
				{GroupIdx: 0, OptIdx: 2, Option: groups[0].Options[2], MeanDelta: 1580, ScorePerSP: 6.08, ProcRate: 0.92},
				{GroupIdx: 1, OptIdx: 1, Option: groups[1].Options[1], MeanDelta: 1420, ScorePerSP: 4.90, ProcRate: 0.85},
			},
			RacesSimulated: 46000,
			VerifyTrials:   4,
			UsedGPU:        true,
			Elapsed:        13200 * time.Millisecond,
		},
		groups:   groups,
		pruned:   []racesim.PrunedSkillInfo{{GroupId: 20003, SkillId: 200031, Name: "Turf Straightaways ○", Cost: 130}},
		budget:   2400,
		category: races.Dirt,
		mateName: "Uma #1013",
	}
}

func renderOptimizerFrame(p *skillOptimizerPage, theme *material.Theme, router *input.Router, ops *op.Ops, w, h int) {
	ops.Reset()
	gtx := layout.Context{
		Ops:         ops,
		Now:         time.Unix(1798718400, 0),
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(w, h)),
		Source:      router.Source(),
	}
	p.layout(gtx, theme, nil, func() {})
	router.Frame(gtx.Ops)
}

func TestSkillOptimizerEmptyStateLayout(t *testing.T) {
	theme := testTheme(t)
	p := newSkillOptimizerPageWithPath(nil, &engineHolder{}, "", races.TTUmaSummary{}, "")
	var router input.Router
	var ops op.Ops

	for _, sz := range [][2]int{{1280, 720}, {1600, 900}} {
		renderOptimizerFrame(p, theme, &router, &ops, sz[0], sz[1])
	}
}

func TestSkillOptimizerCareerAndRowCycling(t *testing.T) {
	theme := testTheme(t)
	summary := syntheticTTSummary()
	p := newSkillOptimizerPageWithPath(nil, &engineHolder{}, "", summary, "")

	snap := syntheticCareerSnapshot()
	p.applyCareer(snap, "active_career.json", false)
	groups := syntheticSkillGroups()
	p.setSkillGroups(groups)

	// Dirt aptitude S should auto-select the first fielded Dirt member (#501)
	if p.category != races.Dirt {
		t.Fatalf("category = %v, want Dirt", p.category)
	}
	if m := p.selectedMember(); m == nil || m.trainedCharaId != 501 {
		t.Fatalf("selected member = %v, want #501", m)
	}
	if p.spBudget != 2400 {
		t.Fatalf("spBudget = %d, want 2400", p.spBudget)
	}

	// Render both standard and wide sizes
	var router input.Router
	var ops op.Ops
	for _, sz := range [][2]int{{1280, 720}, {1600, 900}} {
		renderOptimizerFrame(p, theme, &router, &ops, sz[0], sz[1])
	}

	// Verify watched reload preserves manually edited SP budget
	p.spBudget = 2100
	p.spEdited = true
	p.spEditor.SetText("2100")
	snap2 := snap
	snap2.SkillPoint = 2500
	p.applyCareer(snap2, "active_career.json", true)
	if p.spBudget != 2100 {
		t.Fatalf("watched reload overwrote edited SP budget: got %d, want 2100", p.spBudget)
	}

	// Simulate clicking the first candidate skill row via headless Gio input.Router
	// First row in SP-ascending order is Corner Recovery ○ (cost 120)
	if len(p.candidateRows) == 0 {
		t.Fatal("expected candidate rows")
	}
	firstSkillID := p.candidateRows[0].skillId
	// Probe Y coordinates inside the middle column until row 0 receives a click
	clickPoint := f32.Pt(420, 200)
	renderOptimizerFrame(p, theme, &router, &ops, 1280, 720)
	var hitY float32
	for y := float32(160); y <= 240; y += 6 {
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Position: f32.Pt(420, y), Buttons: pointer.ButtonPrimary},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(420, y)},
		)
		renderOptimizerFrame(p, theme, &router, &ops, 1280, 720)
		if p.overrides[firstSkillID] == skillOverridePinned {
			hitY = y
			break
		}
	}
	if hitY == 0 {
		t.Fatalf("headless pointer click did not hit first candidate row; overrides=%v", p.overrides)
	}
	clickPoint.Y = hitY

	// Second click on same row: Pinned -> Excluded
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Position: clickPoint, Buttons: pointer.ButtonPrimary},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: clickPoint},
	)
	renderOptimizerFrame(p, theme, &router, &ops, 1280, 720)
	if p.overrides[firstSkillID] != skillOverrideExcluded {
		t.Fatalf("after 2nd click state = %v, want Excluded", p.overrides[firstSkillID])
	}

	// Overrides survive a career reload
	p.applyCareer(snap2, "active_career.json", true)
	p.setSkillGroups(groups)
	if p.overrides[firstSkillID] != skillOverrideExcluded {
		t.Fatalf("override lost on career reload: got %v, want Excluded", p.overrides[firstSkillID])
	}

	// Third click on same row: Excluded -> In
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Position: clickPoint, Buttons: pointer.ButtonPrimary},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: clickPoint},
	)
	renderOptimizerFrame(p, theme, &router, &ops, 1280, 720)
	if p.overrides[firstSkillID] != skillOverrideNone {
		t.Fatalf("after 3rd click state = %v, want In", p.overrides[firstSkillID])
	}
}

func TestSkillOptimizerResultsViews(t *testing.T) {
	theme := testTheme(t)
	p := newSkillOptimizerPageWithPath(nil, &engineHolder{}, "", syntheticTTSummary(), "")
	p.applyCareer(syntheticCareerSnapshot(), "active_career.json", false)
	groups := syntheticSkillGroups()
	p.setSkillGroups(groups)
	p.applyResult(syntheticOptimizeResult(groups))

	if len(p.buyItems) != 2 {
		t.Fatalf("buyItems len = %d, want 2", len(p.buyItems))
	}
	if !p.prunedSkills[200031] {
		t.Fatal("expected Turf Straightaways ○ (200031) to be marked pruned")
	}

	var router input.Router
	var ops op.Ops
	for _, view := range []int{optViewBuyList, optViewAlternatives, optViewBreakdown} {
		p.activeView = view
		for _, sz := range [][2]int{{1280, 720}, {1600, 900}} {
			renderOptimizerFrame(p, theme, &router, &ops, sz[0], sz[1])
		}
	}

	// Inspect alternative #2 and ensure Buy List updates and renders cleanly
	p.inspectedAlt = 1
	p.altTable.selectedRow = 1
	p.rebuildBuyList()
	if p.inspectedEval().SPUsed != 410 {
		t.Fatalf("inspected alt SPUsed = %d, want 410", p.inspectedEval().SPUsed)
	}
	p.activeView = optViewBuyList
	renderOptimizerFrame(p, theme, &router, &ops, 1280, 720)
}

func TestSkillOptimizerHelpersAndMissingWatcherDir(t *testing.T) {
	// watchCareerSnapshot returns cleanly when directory does not exist
	missing := filepath.Join(t.TempDir(), "nonexistent", "active_career.json")
	watchCareerSnapshot(missing, func(racesim.CareerSnapshot) {
		t.Error("unexpected delivery for missing folder")
	})

	if got := formatOptProgress(racesim.OptimizeProgress{Stage: "prepare"}); got != "Preparing…" {
		t.Fatalf("prepare progress = %q", got)
	}
	if got := formatOptProgress(racesim.OptimizeProgress{Stage: "round 2/4", RacesSimulated: 38000, CurrentBest: 27180}); got != "Round 2/4 · 38k races · best 27,180" {
		t.Fatalf("round progress = %q", got)
	}
	if got := formatOptProgress(racesim.OptimizeProgress{Stage: "done", RacesSimulated: 46000, Elapsed: 13200 * time.Millisecond}); got != "46k races in 13.2s" {
		t.Fatalf("done progress = %q", got)
	}
}
