package ui

import (
	"cmp"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gioui.org/font"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"gioui.org/x/explorer"
	"github.com/cicadaclock/umango/internal/data"
	"github.com/cicadaclock/umango/internal/db"
	"github.com/cicadaclock/umango/internal/races"
	"github.com/cicadaclock/umango/internal/racesim"
	"github.com/cicadaclock/umango/internal/veteran"
)

const (
	optPanelTitle         = "Skill Optimizer"
	optOptimizeButtonText = "Optimize"
	optLoadButtonText     = "Load JSON"
	optReloadButtonText   = "Reload"
	optWatchButtonText    = "Watch"

	optLeftColWidth   = unit.Dp(306)
	optTableRowHeight = unit.Dp(26)
	optCardPadding    = unit.Dp(10)
	optSectionGap     = unit.Dp(6)
	optBudgetWidth    = unit.Dp(92)
)

// Colors for skill rarity badges in the buy checklist
var (
	colorSkillGold      = rgb(0xf5c542)
	colorSkillGoldBg    = rgb(0x332914)
	colorSkillUnique    = rgb(0x7cc4ff)
	colorSkillUniqueBg  = rgb(0x1b2b3d)
	colorSkillEvolved   = rgb(0xff8ad8)
	colorSkillEvolvedBg = rgb(0x331b2b)
	colorSkillWhiteBg   = rgb(0x242424)
	colorFastLearner    = rgb(0x8be28b)
	colorFastLearnerBg  = rgb(0x1b2e1b)
)

// Optimization presets shown in the toolbar
var optPresetOptions = [...]struct {
	preset racesim.OptimizePreset
	label  string
}{
	{racesim.PresetQuick, "Quick"},
	{racesim.PresetBalanced, "Balanced"},
	{racesim.PresetThorough, "Thorough"},
}

// Search strategies shown in the toolbar, with Surrogate BO as the default
var optStrategyOptions = [...]struct {
	label    string
	strategy racesim.OptimizerStrategy
}{
	{"Surrogate BO", racesim.StrategySurrogateBO{}},
	{"MCKP + LS", racesim.StrategyMCKPLS{}},
	{"Memetic CEM", racesim.StrategyMemeticCEM{}},
	{"Beam", racesim.StrategyBeam{}},
}

// Final verification trial counts shown in the toolbar
var optVerifyOptions = [...]int{256, 512, 1024}

// Mood modes offered in the career configuration card
var optMoodOptions = [...]struct {
	mode  racesim.H2HMoodMode
	label string
}{
	{racesim.H2HMoodRandom, "Random"},
	{racesim.H2HMoodGreat, "Great"},
	{racesim.H2HMoodNormal, "Normal"},
}

// Right-column views after an optimization completes
const (
	optViewBuyList = iota
	optViewAlternatives
	optViewBreakdown
	optViewCount
)

var optViewLabels = [optViewCount]string{
	optViewBuyList:      "Buy List",
	optViewAlternatives: "Alternatives",
	optViewBreakdown:    "Score Breakdown",
}

// Candidate skill table columns
const (
	optSkillColName = iota
	optSkillColHint
	optSkillColSP
	optSkillColDelta
	optSkillColPerSP
	optSkillColProc
	optSkillColState
	optSkillColCount
)

var optSkillHeaders = []string{
	optSkillColName:  "Skill",
	optSkillColHint:  "Hint",
	optSkillColSP:    "SP",
	optSkillColDelta: "ΔScore",
	optSkillColPerSP: "Score/SP",
	optSkillColProc:  "Proc%",
	optSkillColState: "State",
}

var optSkillStyles = []tableColumn{
	optSkillColName:  {fill: true},
	optSkillColHint:  {alignment: text.Middle, sample: "Lv5"},
	optSkillColSP:    {alignment: text.End, sample: "999"},
	optSkillColDelta: {alignment: text.End, sample: "+9,999"},
	optSkillColPerSP: {alignment: text.End, sample: "+99.99"},
	optSkillColProc:  {alignment: text.End, sample: "100.0%"},
	optSkillColState: {alignment: text.Middle, sample: "Excluded"},
}

// Alternatives table columns
const (
	optAltColRank = iota
	optAltColSP
	optAltColMean
	optAltColDelta
	optAltColWin
	optAltColSpurt
	optAltColDiff
	optAltColCount
)

var optAltHeaders = []string{
	optAltColRank:  "Rank",
	optAltColSP:    "SP",
	optAltColMean:  "Mean",
	optAltColDelta: "Δ vs Best",
	optAltColWin:   "Win%",
	optAltColSpurt: "Spurt%",
	optAltColDiff:  "Skills diff",
}

var optAltStyles = []tableColumn{
	optAltColRank:  {alignment: text.Middle, sample: "#10"},
	optAltColSP:    {alignment: text.End, sample: "9,999"},
	optAltColMean:  {alignment: text.End, sample: "99,999"},
	optAltColDelta: {alignment: text.End, sample: "-999 ± 999"},
	optAltColWin:   {alignment: text.End, sample: "100.0%"},
	optAltColSpurt: {alignment: text.End, sample: "100.0%"},
	optAltColDiff:  {fill: true},
}

// User pin/exclude override on a candidate skill option
type skillOverrideState uint8

const (
	skillOverrideNone skillOverrideState = iota
	skillOverridePinned
	skillOverrideExcluded
)

// optTTMember is one fielded Team Trials runner that the career uma can replace
type optTTMember struct {
	trainedCharaId int
	charaId        int
	cardId         int
	name           string
	category       races.DistanceType
	style          races.RunStyle
	realAvg        int
	realRaces      int
	contestant     racesim.Contestant
	button         widget.Clickable
}

// optCandidateRow is one purchasable skill option in the middle candidate table
type optCandidateRow struct {
	groupId   int
	skillId   int
	name      string
	display   string
	rarity    int
	hintLevel int
	cost      int
	screened  bool
	meanDelta float64
	scorePer  float64
	procRate  float64
	pruned    bool
	state     skillOverrideState
}

// optBuyItem is one skill purchase in the right-hand shopping checklist
type optBuyItem struct {
	skillId   int
	name      string
	prereq    string
	rarity    int
	hintLevel int
	cost      int
	procRate  float64
	avgPoints float64
	hasCounts bool
}

// careerLoad delivers a loaded or watched CareerSnapshot to the window goroutine
type careerLoad struct {
	snap      racesim.CareerSnapshot
	path      string
	fromWatch bool
	err       error
}

// optProgressMsg carries live optimization progress to the window goroutine
type optProgressMsg struct {
	progress racesim.OptimizeProgress
	pruned   []racesim.PrunedSkillInfo
	category races.DistanceType
}

// optRunResult delivers a finished optimization run to the window goroutine
type optRunResult struct {
	result   racesim.OptimizeResult
	groups   []racesim.SkillGroup
	pruned   []racesim.PrunedSkillInfo
	budget   int
	category races.DistanceType
	mateName string
	err      error
}

// skillOptimizerPage loads a live or saved career snapshot, selects a Team Trials member to
// replace, and runs the skill-combination optimizer to produce an in-game skill shopping list.
type skillOptimizerPage struct {
	dataStore   *data.DataStore
	engines     *engineHolder
	resultsDir  string
	defaultPath string
	ttSummary   races.TTUmaSummary
	panel       panel

	// Toolbar controls
	loadButton      widget.Clickable
	reloadButton    widget.Clickable
	watchButton     widget.Clickable
	watching        bool
	choosing        bool
	presetButtons   [len(optPresetOptions)]widget.Clickable
	preset          racesim.OptimizePreset
	strategyButtons [len(optStrategyOptions)]widget.Clickable
	strategyIndex   int
	verifyButtons   [len(optVerifyOptions)]widget.Clickable
	verifyIndex     int
	optimizeButton  widget.Clickable

	// Career state & left-column controls
	hasCareer     bool
	career        racesim.CareerSnapshot
	careerPath    string
	spEditor      widget.Editor
	spBudget      int
	spEdited      bool
	spResetButton widget.Clickable
	styleButtons  [races.End + 1]widget.Clickable
	styleOverride races.RunStyle
	moodButtons   [len(optMoodOptions)]widget.Clickable
	moodMode      racesim.H2HMoodMode

	// Fielded TT members grouped by category
	ttMembers        []optTTMember
	ttByCategory     [races.Dirt + 1][]int
	selectedMemberID int
	category         races.DistanceType
	memberList       widget.List

	// Middle column: candidate skill pool
	baseGroups      []racesim.SkillGroup
	overrides       map[int]skillOverrideState
	prunedSkills    map[int]bool
	prunedCategory  races.DistanceType
	marginalsByID   map[int]racesim.SingleSkillMarginal
	candidateRows   []optCandidateRow
	candidateTable  tableView
	userSortedTable bool

	// Background run state
	running     bool
	stop        *atomic.Bool
	progress    racesim.OptimizeProgress
	errorText   string
	careerLoads chan careerLoad
	progressCh  chan optProgressMsg
	runResults  chan optRunResult

	// Right column: verified results & views
	hasResult       bool
	stale           bool
	result          racesim.OptimizeResult
	resultGroups    []racesim.SkillGroup
	resultBudget    int
	resultCategory  races.DistanceType
	resultMateName  string
	inspectedAlt    int
	backToBestBtn   widget.Clickable
	viewTabs        [optViewCount]widget.Clickable
	activeView      int
	buyItems        []optBuyItem
	buyList         widget.List
	altTable        tableView
	breakdownList   widget.List
}

// newSkillOptimizerPage creates the Skill Optimizer page and auto-loads the default career file
// if present.
func newSkillOptimizerPage(
	dataStore *data.DataStore,
	engines *engineHolder,
	resultsDir string,
	summary races.TTUmaSummary,
) *skillOptimizerPage {
	defaultPath, _ := racesim.DefaultCareerFilePath()
	return newSkillOptimizerPageWithPath(dataStore, engines, resultsDir, summary, defaultPath)
}

// newSkillOptimizerPageWithPath creates the page with an explicit default career path (empty to
// skip auto-loading in tests).
func newSkillOptimizerPageWithPath(
	dataStore *data.DataStore,
	engines *engineHolder,
	resultsDir string,
	summary races.TTUmaSummary,
	defaultPath string,
) *skillOptimizerPage {
	p := &skillOptimizerPage{
		dataStore:      dataStore,
		engines:        engines,
		resultsDir:     resultsDir,
		defaultPath:    defaultPath,
		ttSummary:      summary,
		panel:          panel{title: optPanelTitle},
		watching:       true,
		preset:         racesim.PresetBalanced,
		strategyIndex:  0,
		verifyIndex:    1,
		moodMode:       racesim.H2HMoodRandom,
		category:       races.Mile,
		overrides:      make(map[int]skillOverrideState),
		prunedSkills:   make(map[int]bool),
		marginalsByID:  make(map[int]racesim.SingleSkillMarginal),
		candidateTable: newTableView(optSkillHeaders, optSkillStyles, optTableRowHeight, true),
		altTable:       newTableView(optAltHeaders, optAltStyles, optTableRowHeight, true),
		memberList:     widget.List{List: layout.List{Axis: layout.Vertical}},
		buyList:        widget.List{List: layout.List{Axis: layout.Vertical}},
		breakdownList:  widget.List{List: layout.List{Axis: layout.Vertical}},
		careerLoads:    make(chan careerLoad, 1),
		progressCh:     make(chan optProgressMsg, 1),
		runResults:     make(chan optRunResult, 1),
	}
	p.spEditor.SingleLine = true
	p.spEditor.Submit = false
	p.spEditor.Filter = "0123456789"
	p.candidateTable.sortColumn = optSkillColSP
	p.candidateTable.sortState = races.Ascending

	p.rebuildTTMembers()
	if defaultPath != "" {
		if snap, err := racesim.LoadCareerSnapshot(defaultPath); err == nil {
			p.applyCareer(snap, defaultPath, false)
		}
	}
	return p
}

// deliverWatchedCareer passes a watched career snapshot to the page, replacing any unread snapshot,
// and requests a redraw.
func (p *skillOptimizerPage) deliverWatchedCareer(snap racesim.CareerSnapshot, path string, invalidate func()) {
	load := careerLoad{snap: snap, path: path, fromWatch: true}
	select {
	case <-p.careerLoads:
	default:
	}
	p.careerLoads <- load
	if invalidate != nil {
		invalidate()
	}
}

// applyTTSummary updates the fielded Team Trials members when TT results reload.
func (p *skillOptimizerPage) applyTTSummary(summary races.TTUmaSummary) {
	p.ttSummary = summary
	p.rebuildTTMembers()
}

// rebuildTTMembers extracts the fielded Team Trials runners grouped by category while preserving
// the current selection when possible.
func (p *skillOptimizerPage) rebuildTTMembers() {
	p.ttMembers = p.ttMembers[:0]
	for c := range p.ttByCategory {
		p.ttByCategory[c] = p.ttByCategory[c][:0]
	}
	count := min(p.ttSummary.FieldedCount, p.ttSummary.Len())
	for i := range count {
		horse := p.ttSummary.CharaData[i]
		cat := p.ttSummary.DistanceTypes[i]
		if cat < races.Sprint || cat > races.Dirt {
			continue
		}
		charaId := horse.CharaId
		if charaId == 0 && p.dataStore != nil {
			charaId = p.dataStore.CardChara(horse.CardId)
		}
		name := p.charaName(charaId, horse.CardId, horse.TrainedCharaId)
		c := racesim.ContestantFromRaceHorse(horse, name)
		if c.CharaId == 0 {
			c.CharaId = charaId
		}
		var avg, n int
		if i < len(p.ttSummary.Scores) {
			n = p.ttSummary.Scores[i].Len()
			if n > 0 {
				avg = p.ttSummary.Scores[i].Average()
			}
		}
		idx := len(p.ttMembers)
		p.ttMembers = append(p.ttMembers, optTTMember{
			trainedCharaId: horse.TrainedCharaId,
			charaId:        charaId,
			cardId:         horse.CardId,
			name:           name,
			category:       cat,
			style:          horse.RunningStyle,
			realAvg:        avg,
			realRaces:      n,
			contestant:     c,
		})
		p.ttByCategory[cat] = append(p.ttByCategory[cat], idx)
	}

	if m := p.selectedMember(); m != nil {
		p.category = m.category
		return
	}
	p.selectedMemberID = 0
	if p.hasCareer {
		p.autoSelectMemberForCareer(p.career)
	} else if len(p.ttMembers) > 0 {
		p.selectMember(0)
	}
}

// selectedMember returns the currently selected fielded TT member, or nil when none is selected.
func (p *skillOptimizerPage) selectedMember() *optTTMember {
	if p.selectedMemberID == 0 {
		return nil
	}
	for i := range p.ttMembers {
		if p.ttMembers[i].trainedCharaId == p.selectedMemberID {
			return &p.ttMembers[i]
		}
	}
	return nil
}

// selectMember picks ttMembers[idx] as the replaced runner and adopts its Team Trials category.
func (p *skillOptimizerPage) selectMember(idx int) {
	if idx < 0 || idx >= len(p.ttMembers) {
		return
	}
	m := &p.ttMembers[idx]
	catChanged := p.category != m.category
	memberChanged := p.selectedMemberID != m.trainedCharaId
	p.selectedMemberID = m.trainedCharaId
	p.category = m.category
	if catChanged {
		clear(p.prunedSkills)
		clear(p.marginalsByID)
		p.prunedCategory = races.NoneDistance
		p.refreshCandidateRows()
	}
	if memberChanged || catChanged {
		p.stale = p.hasResult
		p.errorText = ""
	}
}

// autoSelectMemberForCareer selects the first fielded TT member matching the career uma's best
// Team Trials category, falling back to the first fielded member if that category is empty.
func (p *skillOptimizerPage) autoSelectMemberForCareer(s racesim.CareerSnapshot) {
	bestCat := bestCareerCategory(s)
	if indices := p.ttByCategory[bestCat]; len(indices) > 0 {
		p.selectMember(indices[0])
		return
	}
	if len(p.ttMembers) > 0 {
		p.selectMember(0)
		return
	}
	p.category = bestCat
}

// applyCareer installs a loaded or watched career snapshot, rebuilding the candidate skill pool
// while preserving pin/exclude overrides and (for watched reloads of the same card) a manually
// edited SP budget.
func (p *skillOptimizerPage) applyCareer(snap racesim.CareerSnapshot, path string, fromWatch bool) {
	sameCard := p.hasCareer && p.career.CardId == snap.CardId
	p.hasCareer = true
	p.career = snap
	if path != "" {
		p.careerPath = path
	}
	p.errorText = ""

	if !fromWatch || !p.spEdited || !sameCard {
		p.spBudget = max(snap.SkillPoint, 0)
		p.spEditor.SetText(strconv.Itoa(p.spBudget))
		p.spEdited = false
	}

	if !sameCard || p.styleOverride == races.NoneStyle {
		p.styleOverride = defaultCareerStyle(snap)
	}

	if p.dataStore != nil {
		p.baseGroups = racesim.BuildCareerSkillGroups(snap, p.dataStore)
	}
	if !sameCard {
		clear(p.prunedSkills)
		clear(p.marginalsByID)
		p.prunedCategory = races.NoneDistance
		p.autoSelectMemberForCareer(snap)
	} else if p.selectedMember() == nil {
		p.autoSelectMemberForCareer(snap)
	}

	p.stale = p.hasResult
	p.refreshCandidateRows()
}

// setSkillGroups replaces baseGroups directly (used by headless tests without master.mdb) and
// refreshes the candidate table.
func (p *skillOptimizerPage) setSkillGroups(groups []racesim.SkillGroup) {
	p.baseGroups = slices.Clone(groups)
	p.refreshCandidateRows()
}

// buildOptimizerGroups clones baseGroups with user pin/exclude overrides applied so the optimizer
// honors every pinned and excluded skill option.
func (p *skillOptimizerPage) buildOptimizerGroups() []racesim.SkillGroup {
	out := make([]racesim.SkillGroup, 0, len(p.baseGroups))
	for _, g := range p.baseGroups {
		clone := g
		clone.PinnedOption = -1
		clone.Excluded = false

		pinnedIdx := -1
		for o := 1; o < len(g.Options); o++ {
			if p.overrides[g.Options[o].SkillId] == skillOverridePinned {
				pinnedIdx = o
				break
			}
		}
		if pinnedIdx >= 0 {
			clone.Options = slices.Clone(g.Options)
			clone.PinnedOption = pinnedIdx
			out = append(out, clone)
			continue
		}

		kept := make([]racesim.SkillOption, 1, len(g.Options))
		kept[0] = g.Options[0]
		for o := 1; o < len(g.Options); o++ {
			if p.overrides[g.Options[o].SkillId] == skillOverrideExcluded {
				continue
			}
			opt := g.Options[o]
			opt.Tier = len(kept)
			kept = append(kept, opt)
		}
		if len(kept) == 1 {
			clone.Options = slices.Clone(g.Options)
			clone.Excluded = true
		} else {
			clone.Options = kept
		}
		out = append(out, clone)
	}
	return out
}

// cycleCandidateRow cycles a candidate skill option between In, Pinned, and Excluded. Pinning an
// option unpins any other tier in the same skill group.
func (p *skillOptimizerPage) cycleCandidateRow(rowIdx int) {
	if rowIdx < 0 || rowIdx >= len(p.candidateRows) {
		return
	}
	row := &p.candidateRows[rowIdx]
	switch p.overrides[row.skillId] {
	case skillOverrideNone:
		for _, g := range p.baseGroups {
			if g.GroupId != row.groupId {
				continue
			}
			for _, opt := range g.Options[1:] {
				if p.overrides[opt.SkillId] == skillOverridePinned {
					delete(p.overrides, opt.SkillId)
				}
			}
		}
		p.overrides[row.skillId] = skillOverridePinned
	case skillOverridePinned:
		p.overrides[row.skillId] = skillOverrideExcluded
	case skillOverrideExcluded:
		delete(p.overrides, row.skillId)
	}
	p.stale = p.hasResult
	p.refreshCandidateRows()
}

// refreshCandidateRows rebuilds candidateRows from baseGroups, overrides, pruning and screening
// marginals, sorts them, and refills the tableView.
func (p *skillOptimizerPage) refreshCandidateRows() {
	rows := make([]optCandidateRow, 0, len(p.baseGroups)*2)
	for _, g := range p.baseGroups {
		for _, opt := range g.Options[1:] {
			row := optCandidateRow{
				groupId:   g.GroupId,
				skillId:   opt.SkillId,
				name:      opt.Name,
				display:   formatCandidateSkillName(opt.Name, opt.Rarity),
				rarity:    opt.Rarity,
				hintLevel: opt.HintLevel,
				cost:      opt.Cost,
				pruned:    p.prunedSkills[opt.SkillId],
				state:     p.overrides[opt.SkillId],
			}
			if m, ok := p.marginalsByID[opt.SkillId]; ok {
				row.screened = true
				row.meanDelta = m.MeanDelta
				row.scorePer = m.ScorePerSP
				row.procRate = m.ProcRate
			}
			rows = append(rows, row)
		}
	}

	col := p.candidateTable.sortColumn
	sign := 1
	if p.candidateTable.sortState == races.Descending {
		sign = -1
	}
	slices.SortStableFunc(rows, func(a, b optCandidateRow) int {
		var order int
		switch col {
		case optSkillColName:
			order = cmp.Compare(a.name, b.name)
		case optSkillColHint:
			order = cmp.Compare(a.hintLevel, b.hintLevel)
		case optSkillColSP:
			order = cmp.Compare(a.cost, b.cost)
		case optSkillColDelta:
			order = compareScreened(a.screened, b.screened, a.meanDelta, b.meanDelta, sign)
			return cmp.Or(order, cmp.Compare(a.name, b.name))
		case optSkillColPerSP:
			order = compareScreened(a.screened, b.screened, a.scorePer, b.scorePer, sign)
			return cmp.Or(order, cmp.Compare(a.name, b.name))
		case optSkillColProc:
			order = compareScreened(a.screened, b.screened, a.procRate, b.procRate, sign)
			return cmp.Or(order, cmp.Compare(a.name, b.name))
		case optSkillColState:
			order = cmp.Compare(candidateStateOrder(a), candidateStateOrder(b))
		}
		return cmp.Or(sign*order, cmp.Compare(a.cost, b.cost), cmp.Compare(a.name, b.name))
	})

	p.candidateRows = rows
	cols := make([][]string, optSkillColCount)
	n := len(rows)
	for c := range cols {
		cols[c] = make([]string, n)
	}
	for i := range rows {
		r := &rows[i]
		cols[optSkillColName][i] = r.display
		cols[optSkillColHint][i] = fmt.Sprintf("Lv%d", r.hintLevel)
		cols[optSkillColSP][i] = strconv.Itoa(r.cost)
		if r.screened {
			cols[optSkillColDelta][i] = formatSignedInt(int(math.Round(r.meanDelta)))
			cols[optSkillColPerSP][i] = fmt.Sprintf("%+.2f", r.scorePer)
			cols[optSkillColProc][i] = fmt.Sprintf("%.1f%%", r.procRate*100)
		} else {
			cols[optSkillColDelta][i] = "-"
			cols[optSkillColPerSP][i] = "-"
			cols[optSkillColProc][i] = "-"
		}
		cols[optSkillColState][i] = candidateStateLabel(r)
	}
	p.candidateTable.setColumns(cols)
}

// sortCandidates toggles or selects the sort column on the candidate skill table.
func (p *skillOptimizerPage) sortCandidates(col int) {
	p.userSortedTable = true
	if p.candidateTable.sortColumn == col {
		if p.candidateTable.sortState == races.Descending {
			p.candidateTable.sortState = races.Ascending
		} else {
			p.candidateTable.sortState = races.Descending
		}
	} else {
		p.candidateTable.sortColumn = col
		if col == optSkillColName || col == optSkillColSP || col == optSkillColState {
			p.candidateTable.sortState = races.Ascending
		} else {
			p.candidateTable.sortState = races.Descending
		}
	}
	p.refreshCandidateRows()
}

// applyResult installs a finished optimization result and builds the buy list and alternatives.
func (p *skillOptimizerPage) applyResult(res optRunResult) {
	p.result = res.result
	p.resultGroups = res.groups
	p.resultBudget = res.budget
	p.resultCategory = res.category
	p.resultMateName = res.mateName
	p.hasResult = true
	p.stale = false
	p.inspectedAlt = 0

	clear(p.prunedSkills)
	p.prunedCategory = res.category
	for _, pr := range res.pruned {
		p.prunedSkills[pr.SkillId] = true
	}
	clear(p.marginalsByID)
	for _, m := range res.result.SingleMarginals {
		p.marginalsByID[m.Option.SkillId] = m
	}
	if !p.userSortedTable && len(res.result.SingleMarginals) > 0 {
		p.candidateTable.sortColumn = optSkillColPerSP
		p.candidateTable.sortState = races.Descending
	}
	p.refreshCandidateRows()
	p.rebuildAltTable()
	p.rebuildBuyList()
}

// inspectedEval returns the currently inspected LoadoutEval (Best when inspectedAlt == 0, or the
// chosen alternative).
func (p *skillOptimizerPage) inspectedEval() *racesim.LoadoutEval {
	if !p.hasResult {
		return nil
	}
	if p.inspectedAlt > 0 && p.inspectedAlt-1 < len(p.result.Alternatives) {
		return &p.result.Alternatives[p.inspectedAlt-1]
	}
	return &p.result.Best
}

// inspectedDeltas returns paired deltas of the inspected loadout against Baseline and Teammate.
func (p *skillOptimizerPage) inspectedDeltas() (vsBase, vsMate racesim.H2HDeltaStats) {
	if p.inspectedAlt == 0 {
		return p.result.DeltaVsBase, p.result.DeltaVsMate
	}
	eval := p.inspectedEval()
	if eval == nil {
		return
	}
	if len(eval.PerRaceScores) > 0 && len(eval.PerRaceScores) == len(p.result.Baseline.PerRaceScores) {
		vsBase = racesim.PairedDelta(eval, &p.result.Baseline)
	} else {
		vsBase.Mean = eval.MeanScore - p.result.Baseline.MeanScore
	}
	if len(eval.PerRaceScores) > 0 && len(eval.PerRaceScores) == len(p.result.Teammate.PerRaceScores) {
		vsMate = racesim.PairedDelta(eval, &p.result.Teammate)
	} else {
		vsMate.Mean = eval.MeanScore - p.result.Teammate.MeanScore
	}
	return vsBase, vsMate
}

// rebuildBuyList derives the ordered shopping checklist for the inspected loadout.
func (p *skillOptimizerPage) rebuildBuyList() {
	p.buyItems = p.buyItems[:0]
	eval := p.inspectedEval()
	if eval == nil {
		return
	}
	trials := len(eval.PerRaceScores)
	if trials == 0 {
		trials = p.result.VerifyTrials
	}
	countsByID := make(map[int]racesim.H2HSkillCount, len(eval.SkillCounts))
	for _, sc := range eval.SkillCounts {
		countsByID[int(sc.SkillId)] = sc
	}
	for g, optIdx := range eval.Selection {
		if optIdx <= 0 || g >= len(p.resultGroups) || optIdx >= len(p.resultGroups[g].Options) {
			continue
		}
		opt := p.resultGroups[g].Options[optIdx]
		item := optBuyItem{
			skillId:   opt.SkillId,
			name:      opt.Name,
			rarity:    opt.Rarity,
			hintLevel: opt.HintLevel,
			cost:      opt.Cost,
		}
		if len(opt.Steps) > 1 {
			prereqs := make([]string, 0, len(opt.Steps)-1)
			for _, id := range opt.Steps[:len(opt.Steps)-1] {
				prereqs = append(prereqs, p.skillName(id))
			}
			item.prereq = "via " + strings.Join(prereqs, " → ")
		}
		if sc, ok := countsByID[opt.SkillId]; ok && trials > 0 {
			item.procRate = float64(sc.Activations) / float64(trials)
			item.avgPoints = float64(sc.TotalPoints) / float64(trials)
			item.hasCounts = true
		}
		p.buyItems = append(p.buyItems, item)
	}
	slices.SortStableFunc(p.buyItems, func(a, b optBuyItem) int {
		return cmp.Or(
			cmp.Compare(buyRarityRank(a.rarity), buyRarityRank(b.rarity)),
			cmp.Compare(b.avgPoints, a.avgPoints),
			cmp.Compare(b.cost, a.cost),
			cmp.Compare(a.name, b.name),
		)
	})
}

// rebuildAltTable fills the Alternatives table with Best (#1) followed by Alternatives (#2..).
func (p *skillOptimizerPage) rebuildAltTable() {
	total := 1 + len(p.result.Alternatives)
	cols := make([][]string, optAltColCount)
	for c := range cols {
		cols[c] = make([]string, total)
	}
	best := &p.result.Best
	for row := range total {
		eval := best
		if row > 0 {
			eval = &p.result.Alternatives[row-1]
		}
		cols[optAltColRank][row] = fmt.Sprintf("#%d", row+1)
		cols[optAltColSP][row] = groupedDigits(eval.SPUsed)
		cols[optAltColMean][row] = fmtScore(eval.MeanScore)
		if row == 0 {
			cols[optAltColDelta][row] = "Best"
			cols[optAltColDiff][row] = fmt.Sprintf("%d skills bought", countBoughtSkills(eval.Selection))
		} else {
			if len(eval.PerRaceScores) > 0 && len(eval.PerRaceScores) == len(best.PerRaceScores) {
				d := racesim.PairedDelta(eval, best)
				cols[optAltColDelta][row] = fmt.Sprintf("%s ± %s",
					formatSignedInt(int(math.Round(d.Mean))),
					groupedDigits(int(math.Round(d.CI95Half))),
				)
			} else {
				cols[optAltColDelta][row] = formatSignedInt(int(math.Round(eval.MeanScore - best.MeanScore)))
			}
			cols[optAltColDiff][row] = p.formatSelectionDiff(best.Selection, eval.Selection)
		}
		cols[optAltColWin][row] = fmtPct(eval.WinRate)
		cols[optAltColSpurt][row] = fmtPct(eval.FullSpurtRate)
	}
	p.altTable.widths = nil
	p.altTable.setColumns(cols)
	p.altTable.selectedRow = p.inspectedAlt
}

// formatSelectionDiff describes the skills added or dropped in alt relative to best.
func (p *skillOptimizerPage) formatSelectionDiff(best, alt racesim.SkillSelection) string {
	var parts []string
	n := min(len(best), len(alt), len(p.resultGroups))
	for g := range n {
		if best[g] == alt[g] {
			continue
		}
		opts := p.resultGroups[g].Options
		if alt[g] > 0 && alt[g] < len(opts) {
			parts = append(parts, "+"+opts[alt[g]].Name)
		}
		if best[g] > 0 && best[g] < len(opts) {
			parts = append(parts, "-"+opts[best[g]].Name)
		}
	}
	if len(parts) == 0 {
		return "Same skills"
	}
	return strings.Join(parts, ", ")
}

// update handles toolbar clicks, editor changes, candidate toggles, alternative selection and
// background job messages.
func (p *skillOptimizerPage) update(gtx layout.Context, picker *explorer.Explorer, invalidate func()) {
	if !p.running {
		if p.loadButton.Clicked(gtx) && !p.choosing && picker != nil {
			p.choosing = true
			go p.chooseCareerFile(picker, invalidate)
		}
		if p.reloadButton.Clicked(gtx) {
			p.reloadCareer(invalidate)
		}
		if p.watchButton.Clicked(gtx) {
			p.watching = !p.watching
			if p.watching && p.defaultPath != "" && (p.careerPath == "" || p.careerPath == p.defaultPath) {
				p.reloadCareer(invalidate)
			}
		}
		for i, opt := range optPresetOptions {
			if p.presetButtons[i].Clicked(gtx) && p.preset != opt.preset {
				p.preset = opt.preset
			}
		}
		for i := range optStrategyOptions {
			if p.strategyButtons[i].Clicked(gtx) && p.strategyIndex != i {
				p.strategyIndex = i
			}
		}
		for i := range optVerifyOptions {
			if p.verifyButtons[i].Clicked(gtx) && p.verifyIndex != i {
				p.verifyIndex = i
			}
		}

		// SP budget editor
		if p.hasCareer {
			for {
				if _, ok := p.spEditor.Update(gtx); !ok {
					break
				}
			}
			raw := strings.TrimSpace(p.spEditor.Text())
			parsed := 0
			if raw != "" {
				if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
					parsed = v
				} else {
					parsed = p.spBudget
				}
			}
			if parsed != p.spBudget {
				p.spBudget = parsed
				p.spEdited = parsed != p.career.SkillPoint
				p.stale = p.hasResult
			}
			if p.spResetButton.Clicked(gtx) {
				p.spBudget = max(p.career.SkillPoint, 0)
				p.spEditor.SetText(strconv.Itoa(p.spBudget))
				p.spEdited = false
				p.stale = p.hasResult
			}
		}

		for style := range races.RunStyleIter() {
			if p.styleButtons[style].Clicked(gtx) && p.styleOverride != style {
				p.styleOverride = style
				p.stale = p.hasResult
			}
		}
		for i, opt := range optMoodOptions {
			if p.moodButtons[i].Clicked(gtx) && p.moodMode != opt.mode {
				p.moodMode = opt.mode
				p.stale = p.hasResult
			}
		}
		for i := range p.ttMembers {
			if p.ttMembers[i].button.Clicked(gtx) {
				p.selectMember(i)
			}
		}
	}

	if p.optimizeButton.Clicked(gtx) {
		if p.running {
			p.stop.Store(true)
		} else if p.canOptimize() {
			p.startOptimization(invalidate)
		}
	}

	sortCol, clickedRow, _ := p.candidateTable.update(gtx)
	if sortCol >= 0 {
		p.sortCandidates(sortCol)
	}
	if clickedRow >= 0 && !p.running {
		p.cycleCandidateRow(clickedRow)
	}

	if p.hasResult {
		for tab := range optViewCount {
			if p.viewTabs[tab].Clicked(gtx) {
				p.activeView = tab
			}
		}
		if p.inspectedAlt > 0 && p.backToBestBtn.Clicked(gtx) {
			p.inspectedAlt = 0
			p.altTable.selectedRow = 0
			p.rebuildBuyList()
		}
		if p.activeView == optViewAlternatives {
			_, altRow, _ := p.altTable.update(gtx)
			if altRow >= 0 && altRow <= len(p.result.Alternatives) && altRow != p.inspectedAlt {
				p.inspectedAlt = altRow
				p.altTable.selectedRow = altRow
				p.rebuildBuyList()
			}
		}
	}

	// Drain background channels
	select {
	case load := <-p.careerLoads:
		if !load.fromWatch {
			p.choosing = false
		}
		switch {
		case load.fromWatch && !p.watching:
		case errors.Is(load.err, explorer.ErrUserDecline):
		case load.err != nil:
			p.errorText = load.err.Error()
		default:
			p.applyCareer(load.snap, load.path, load.fromWatch)
		}
	default:
	}

	select {
	case msg := <-p.progressCh:
		p.progress = msg.progress
		if msg.pruned != nil {
			clear(p.prunedSkills)
			p.prunedCategory = msg.category
			for _, pr := range msg.pruned {
				p.prunedSkills[pr.SkillId] = true
			}
			p.refreshCandidateRows()
		}
	default:
	}

	select {
	case res := <-p.runResults:
		p.running = false
		switch {
		case errors.Is(res.err, racesim.ErrOptimizeStopped):
			p.errorText = ""
		case res.err != nil:
			log.Printf("skill optimizer: %v", res.err)
			p.errorText = res.err.Error()
		default:
			p.errorText = ""
			p.applyResult(res)
		}
	default:
	}
}

// chooseCareerFile opens a JSON file picker outside the window goroutine.
func (p *skillOptimizerPage) chooseCareerFile(picker *explorer.Explorer, invalidate func()) {
	defer func() {
		if invalidate != nil {
			invalidate()
		}
	}()
	file, err := picker.ChooseFile(".json")
	if err != nil {
		p.careerLoads <- careerLoad{err: err}
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(file)
	if err != nil {
		p.careerLoads <- careerLoad{err: fmt.Errorf("read career: %w", err)}
		return
	}
	snap, err := racesim.ParseCareerSnapshot(raw)
	if err != nil {
		p.careerLoads <- careerLoad{err: err}
		return
	}
	var path string
	if named, ok := file.(interface{ Name() string }); ok {
		path = named.Name()
	}
	p.careerLoads <- careerLoad{snap: snap, path: path}
}

// reloadCareer re-reads the current career JSON path or default active_career.json.
func (p *skillOptimizerPage) reloadCareer(invalidate func()) {
	path := p.careerPath
	if path == "" {
		path = p.defaultPath
	}
	if path == "" {
		p.errorText = "No career file path set"
		return
	}
	snap, err := racesim.LoadCareerSnapshot(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			p.errorText = fmt.Sprintf("No active career file at %s", path)
		} else {
			p.errorText = err.Error()
		}
		return
	}
	p.applyCareer(snap, path, false)
	if invalidate != nil {
		invalidate()
	}
}

// canOptimize reports whether a career and replaced TT member are ready for optimization.
func (p *skillOptimizerPage) canOptimize() bool {
	return p.hasCareer && p.selectedMember() != nil && len(p.baseGroups) > 0
}

// startOptimization launches the skill-combination optimization outside the window goroutine.
func (p *skillOptimizerPage) startOptimization(invalidate func()) {
	files := racesim.Locate()
	if len(files.Missing()) > 0 {
		p.errorText = missingEngineText
		return
	}
	member := p.selectedMember()
	if member == nil {
		p.errorText = "Select a Team Trials member to replace"
		return
	}
	courses := p.poolCourses(p.category)
	if len(courses) == 0 {
		p.errorText = fmt.Sprintf("No team trial courses found for %s", p.category)
		return
	}

	candidate := racesim.ContestantFromCareer(p.career, p.dataStore)
	if p.styleOverride != races.NoneStyle {
		candidate.RunningStyle = int(p.styleOverride)
	}
	groups := p.buildOptimizerGroups()
	budget := max(p.spBudget, 0)
	baseRank := racesim.EstimateBaseRankScore(p.career, p.dataStore)
	category := p.category
	mate := member.contestant
	mateName := member.name
	strategy := optStrategyOptions[p.strategyIndex].strategy
	cfg := racesim.OptimizerConfig{
		DataStore:            p.dataStore,
		Career:               p.career,
		Candidate:            candidate,
		Groups:               groups,
		SPBudget:             budget,
		BaseRankScore:        baseRank,
		Replaced:             mate,
		Category:             category,
		RunningStyleOverride: int(p.styleOverride),
		MoodMode:             p.moodMode,
		Courses:              courses,
		Conditions:           p.dataStore.RaceConditions(),
		ScoreRules:           p.dataStore.ScoreRules(),
		Preset:               p.preset,
		VerifyTrials:         optVerifyOptions[p.verifyIndex],
		Seed:                 time.Now().UnixNano(),
	}

	p.running = true
	p.errorText = ""
	p.progress = racesim.OptimizeProgress{Stage: "prepare"}
	p.stop = &atomic.Bool{}
	stop := p.stop

	sendProgress := func(msg optProgressMsg) {
		select {
		case <-p.progressCh:
		default:
		}
		p.progressCh <- msg
		if invalidate != nil {
			invalidate()
		}
	}

	go func() {
		defer func() {
			if invalidate != nil {
				invalidate()
			}
		}()
		sendProgress(optProgressMsg{progress: racesim.OptimizeProgress{Stage: "prepare"}})

		roundsByCat, err := racesim.ReadRecentTeamRounds(p.resultsDir, h2hRecentRoundCount)
		if err != nil {
			p.runResults <- optRunResult{err: err}
			return
		}
		rounds := roundsByCat[int(category)]
		if len(rounds) == 0 {
			p.runResults <- optRunResult{err: fmt.Errorf("no saved team trial rounds found for %s", category)}
			return
		}
		engine, err := p.engines.open(files)
		if err != nil {
			p.runResults <- optRunResult{err: err}
			return
		}
		cfg.Engine = engine
		cfg.Rounds = rounds

		problem, err := racesim.PrepareOptimizerProblem(&cfg, stop)
		if err != nil {
			p.runResults <- optRunResult{err: err}
			return
		}
		sendProgress(optProgressMsg{
			progress: racesim.OptimizeProgress{Stage: "screen"},
			pruned:   problem.PrunedOptions,
			category: category,
		})

		eval, err := racesim.NewLoadoutEvaluator(problem, stop)
		if err != nil {
			p.runResults <- optRunResult{err: err}
			return
		}
		defer eval.Close()

		verifyTrials := cfg.VerifyTrials
		if verifyTrials <= 0 {
			verifyTrials = racesim.DefaultVerifyTrials
		}
		res, err := strategy.Optimize(&racesim.OptimizeContext{
			Problem:      problem,
			Eval:         eval,
			Preset:       cfg.Preset,
			VerifyTrials: verifyTrials,
			Seed:         cfg.Seed,
			Stop:         stop,
			Progress: func(prog racesim.OptimizeProgress) {
				sendProgress(optProgressMsg{progress: prog})
			},
		})
		p.runResults <- optRunResult{
			result:   res,
			groups:   problem.Groups,
			pruned:   problem.PrunedOptions,
			budget:   budget,
			category: category,
			mateName: mateName,
			err:      err,
		}
	}()
}

// poolCourses returns the Team Trial courses matching category.
func (p *skillOptimizerPage) poolCourses(category races.DistanceType) []db.TeamTrialRace {
	if p.dataStore == nil {
		return nil
	}
	var courses []db.TeamTrialRace
	for _, course := range p.dataStore.TeamTrialPool() {
		if races.TeamTrialCategory(course.Distance, course.Ground) == category {
			courses = append(courses, course)
		}
	}
	return courses
}

// detailText formats the panel header right-hand summary.
func (p *skillOptimizerPage) detailText() string {
	if !p.hasResult {
		if p.hasCareer {
			return fmt.Sprintf("%s · %s SP budget", p.careerDisplayName(), groupedDigits(p.spBudget))
		}
		return ""
	}
	device := "CPU"
	if p.result.UsedGPU {
		device = "GPU"
	}
	staleTag := ""
	if p.stale {
		staleTag = " · settings changed"
	}
	return fmt.Sprintf("%s · %s · %s races (%s · %.1fs)%s",
		p.resultCategory,
		p.result.StrategyName,
		formatOptRaceCount(p.result.RacesSimulated),
		device,
		p.result.Elapsed.Seconds(),
		staleTag,
	)
}

// statusText returns the toolbar status line for errors, running progress, or completed run stats.
func (p *skillOptimizerPage) statusText() string {
	if p.errorText != "" {
		return p.errorText
	}
	if p.running {
		return formatOptProgress(p.progress)
	}
	if p.hasResult {
		return fmt.Sprintf("%s races in %.1fs", formatOptRaceCount(p.result.RacesSimulated), p.result.Elapsed.Seconds())
	}
	return ""
}

// layout draws the toolbar rows and the 3-column optimizer workspace.
func (p *skillOptimizerPage) layout(
	gtx layout.Context,
	theme *material.Theme,
	picker *explorer.Explorer,
	invalidate func(),
) layout.Dimensions {
	p.update(gtx, picker, invalidate)
	return p.panel.layout(gtx, theme, true, p.detailText(), func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return p.layoutPrimaryToolbar(gtx, theme)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return p.layoutSecondaryToolbar(gtx, theme)
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return layout.UniformInset(gutterWidth).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							w := gtx.Dp(optLeftColWidth)
							gtx.Constraints.Min.X = w
							gtx.Constraints.Max.X = w
							return p.layoutLeftColumn(gtx, theme)
						}),
						layout.Rigid(layout.Spacer{Width: gutterWidth}.Layout),
						layout.Flexed(1.1, func(gtx layout.Context) layout.Dimensions {
							return p.layoutMiddleColumn(gtx, theme)
						}),
						layout.Rigid(layout.Spacer{Width: gutterWidth}.Layout),
						layout.Flexed(1.2, func(gtx layout.Context) layout.Dimensions {
							return p.layoutRightColumn(gtx, theme)
						}),
					)
				})
			}),
		)
	})
}

// layoutPrimaryToolbar draws file controls, preset pills, Optimize/Stop button, spinner and status.
func (p *skillOptimizerPage) layoutPrimaryToolbar(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layoutPageToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
		gap := layout.Rigid(layout.Spacer{Width: filterGroupGap}.Layout)
		smallGap := layout.Rigid(layout.Spacer{Width: filterGap}.Layout)

		children := make([]layout.FlexChild, 0, 16)
		children = append(children,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running || p.choosing {
					gtx = gtx.Disabled()
				}
				return layoutPill(gtx, theme, &p.loadButton, optLoadButtonText, highlightColors{})
			}),
			smallGap,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				return layoutPill(gtx, theme, &p.reloadButton, optReloadButtonText, highlightColors{})
			}),
			smallGap,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				var hl highlightColors
				if p.watching {
					hl = selectionHighlight
				}
				return layoutPill(gtx, theme, &p.watchButton, optWatchButtonText, hl)
			}),
			gap,
			layout.Rigid(layoutSectionLabel(theme, "Preset")),
			layout.Rigid(layout.Spacer{Width: toolbarLabelGap}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				return p.layoutPresetPills(gtx, theme)
			}),
			gap,
		)

		btnLabel := optOptimizeButtonText
		if p.running {
			btnLabel = stopAnalysisText
		}
		ready := p.running || p.canOptimize()
		children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layoutActionButton(gtx, theme, &p.optimizeButton, btnLabel, !ready)
		}))
		if p.running {
			children = append(children,
				layout.Rigid(layout.Spacer{Width: toolbarLabelGap}.Layout),
				layout.Rigid(layoutAnalysisIndicator),
			)
		}

		statusCol := colorTextMuted
		if p.errorText != "" {
			statusCol = colorError
		}
		children = append(children,
			layout.Rigid(layout.Spacer{Width: toolbarLabelGap}.Layout),
			layout.Flexed(1, textLabel(theme, smallTextSize, p.statusText(), statusCol).Layout),
		)
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx, children...)
	})
}

// layoutSecondaryToolbar draws strategy selector pills, verify trials pills and active source file.
func (p *skillOptimizerPage) layoutSecondaryToolbar(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
		gap := layout.Rigid(layout.Spacer{Width: filterGroupGap}.Layout)
		smallGap := layout.Rigid(layout.Spacer{Width: toolbarLabelGap}.Layout)
		sourceText := ""
		if p.careerPath != "" {
			sourceText = filepath.Base(p.careerPath)
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(layoutSectionLabel(theme, "Strategy")),
			smallGap,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				return p.layoutStrategyPills(gtx, theme)
			}),
			gap,
			layout.Rigid(layoutSectionLabel(theme, "Verify")),
			smallGap,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				return p.layoutVerifyPills(gtx, theme)
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				lbl := textLabel(theme, captionTextSize, sourceText, colorTextFaint)
				lbl.Alignment = text.End
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return lbl.Layout(gtx)
			}),
		)
	})
}

func (p *skillOptimizerPage) layoutPresetPills(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	gap := gtx.Dp(filterGap)
	var size image.Point
	for i, opt := range optPresetOptions {
		var hl highlightColors
		if p.preset == opt.preset {
			hl = selectionHighlight
		}
		o := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		d := layoutPill(gtx, theme, &p.presetButtons[i], opt.label, hl)
		o.Pop()
		size.X += d.Size.X + gap
		size.Y = max(size.Y, d.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

func (p *skillOptimizerPage) layoutStrategyPills(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	gap := gtx.Dp(filterGap)
	var size image.Point
	for i, opt := range optStrategyOptions {
		var hl highlightColors
		if p.strategyIndex == i {
			hl = selectionHighlight
		}
		o := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		d := layoutPill(gtx, theme, &p.strategyButtons[i], opt.label, hl)
		o.Pop()
		size.X += d.Size.X + gap
		size.Y = max(size.Y, d.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

func (p *skillOptimizerPage) layoutVerifyPills(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	gap := gtx.Dp(filterGap)
	var size image.Point
	for i, n := range optVerifyOptions {
		var hl highlightColors
		if p.verifyIndex == i {
			hl = selectionHighlight
		}
		o := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		d := layoutPill(gtx, theme, &p.verifyButtons[i], strconv.Itoa(n), hl)
		o.Pop()
		size.X += d.Size.X + gap
		size.Y = max(size.Y, d.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

// layoutLeftColumn draws the Career Uma configuration card above the Replace TT Member selector.
func (p *skillOptimizerPage) layoutLeftColumn(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layoutFramedSubpane(gtx, func(gtx layout.Context) layout.Dimensions {
				return p.layoutCareerCard(gtx, theme)
			})
		}),
		layout.Rigid(layout.Spacer{Height: gutterWidth}.Layout),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			return layoutFramedSubpane(gtx, func(gtx layout.Context) layout.Dimensions {
				return p.layoutMemberSelector(gtx, theme)
			})
		}),
	)
}

// layoutCareerCard renders the active career uma's stats, aptitudes, SP budget editor, running
// style override pills and mood pills.
func (p *skillOptimizerPage) layoutCareerCard(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layout.UniformInset(optCardPadding).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		if !p.hasCareer {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := textLabel(theme, smallTextSize, "Career Uma", colorText)
					lbl.Font.Weight = font.SemiBold
					return lbl.Layout(gtx)
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := material.Label(theme, captionTextSize, "No active career loaded. Click Load JSON or finish a run with umango_career.dll.")
					lbl.Color = colorTextMuted
					return lbl.Layout(gtx)
				}),
			)
		}

		s := &p.career
		discount := s.EffectDiscount()
		turnLabel := fmt.Sprintf("Turn %d", s.Turn)
		turnBg, turnFg := colorStripe, colorTextMuted
		if s.IsFinalScreen {
			turnLabel = "Final Screen"
			turnBg, turnFg = colorSelection, colorAccentBright
		}

		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			// Name + Turn/Final badge + Fast Learner badge
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				children := []layout.FlexChild{
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						lbl := textLabel(theme, textSize, p.careerDisplayName(), colorTextBright)
						lbl.Font.Weight = font.SemiBold
						return lbl.Layout(gtx)
					}),
					layout.Rigid(layout.Spacer{Width: unit.Dp(4)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutOptBadge(gtx, theme, turnLabel, turnBg, turnFg)
					}),
				}
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx, children...)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if !s.HasFastLearner && discount <= 0 {
					return layout.Dimensions{}
				}
				return layout.Inset{Top: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					badge := fmt.Sprintf("Fast Learner -%d%% SP", discount)
					if !s.HasFastLearner {
						badge = fmt.Sprintf("Discount -%d%% SP", discount)
					}
					return layoutOptBadge(gtx, theme, badge, colorFastLearnerBg, colorFastLearner)
				})
			}),
			layout.Rigid(layout.Spacer{Height: optSectionGap}.Layout),
			// Stats row: SPD / STA / POW / GUT / WIT
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				stats := [...]struct {
					tag string
					val int
				}{
					{"SPD", s.Speed},
					{"STA", s.Stamina},
					{"POW", s.Power},
					{"GUT", s.Guts},
					{"WIT", s.Wit},
				}
				cols := make([]layout.FlexChild, len(stats))
				for i, st := range stats {
					st := st
					cols[i] = layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(textLabel(theme, captionTextSize, st.tag, colorTextFaint).Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								lbl := textLabel(theme, smallTextSize, strconv.Itoa(st.val), colorText)
								lbl.Font.Weight = font.SemiBold
								return lbl.Layout(gtx)
							}),
						)
					})
				}
				macro := op.Record(gtx.Ops)
				d := layout.Inset{Top: unit.Dp(4), Bottom: unit.Dp(4), Left: unit.Dp(2), Right: unit.Dp(2)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{}.Layout(gtx, cols...)
				})
				call := macro.Stop()
				bounds := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, d.Size.Y)}
				paint.FillShape(gtx.Ops, colorStripe, clip.UniformRRect(bounds, gtx.Dp(controlRadius)).Op(gtx.Ops))
				call.Add(gtx.Ops)
				return layout.Dimensions{Size: bounds.Max}
			}),
			layout.Rigid(layout.Spacer{Height: optSectionGap}.Layout),
			// Aptitudes summary
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				line1 := fmt.Sprintf("Turf %s · Dirt %s   |   S %s · Mi %s · Me %s · L %s",
					veteran.AptitudeLetter(s.ProperGroundTurf),
					veteran.AptitudeLetter(s.ProperGroundDirt),
					veteran.AptitudeLetter(s.ProperDistanceShort),
					veteran.AptitudeLetter(s.ProperDistanceMile),
					veteran.AptitudeLetter(s.ProperDistanceMiddle),
					veteran.AptitudeLetter(s.ProperDistanceLong),
				)
				line2 := fmt.Sprintf("Front %s · Pace %s · Late %s · End %s",
					veteran.AptitudeLetter(s.ProperRunningStyleNige),
					veteran.AptitudeLetter(s.ProperRunningStyleSenko),
					veteran.AptitudeLetter(s.ProperRunningStyleSashi),
					veteran.AptitudeLetter(s.ProperRunningStyleOikomi),
				)
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(textLabel(theme, captionTextSize, line1, colorTextMuted).Layout),
					layout.Rigid(layout.Spacer{Height: unit.Dp(2)}.Layout),
					layout.Rigid(textLabel(theme, captionTextSize, line2, colorTextMuted).Layout),
				)
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
			// Editable SP Budget
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				return p.layoutSPBudgetRow(gtx, theme)
			}),
			layout.Rigid(layout.Spacer{Height: optSectionGap}.Layout),
			// Running style override pills
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						w := gtx.Dp(unit.Dp(42))
						gtx.Constraints.Min.X = w
						gtx.Constraints.Max.X = w
						return textLabel(theme, captionTextSize, "Style", colorTextMuted).Layout(gtx)
					}),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return p.layoutCareerStylePills(gtx, theme)
					}),
				)
			}),
			layout.Rigid(layout.Spacer{Height: optSectionGap}.Layout),
			// Mood mode pills
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						w := gtx.Dp(unit.Dp(42))
						gtx.Constraints.Min.X = w
						gtx.Constraints.Max.X = w
						return textLabel(theme, captionTextSize, "Mood", colorTextMuted).Layout(gtx)
					}),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return p.layoutCareerMoodPills(gtx, theme)
					}),
				)
			}),
		)
	})
}

// layoutSPBudgetRow draws the editable SP Budget input and optional Reset button.
func (p *skillOptimizerPage) layoutSPBudgetRow(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	children := []layout.FlexChild{
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			lbl := textLabel(theme, captionTextSize, "SP Budget", colorTextMuted)
			lbl.Font.Weight = font.SemiBold
			return lbl.Layout(gtx)
		}),
		layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			w := gtx.Dp(optBudgetWidth)
			gtx.Constraints.Min.X = w
			gtx.Constraints.Max.X = w
			border := colorBorderStrong
			if gtx.Focused(&p.spEditor) {
				border = colorAccent
			}
			macro := op.Record(gtx.Ops)
			inner := layout.Inset{Top: unit.Dp(3), Bottom: unit.Dp(3), Left: searchBoxPaddingX, Right: searchBoxPaddingX}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				ed := material.Editor(theme, &p.spEditor, "0")
				ed.TextSize = smallTextSize
				ed.Color = colorTextBright
				ed.HintColor = colorTextFaint
				return ed.Layout(gtx)
			})
			call := macro.Stop()
			bounds := image.Rectangle{Max: image.Pt(w, inner.Size.Y)}
			radius := gtx.Dp(controlRadius)
			paint.FillShape(gtx.Ops, colorPanel, clip.UniformRRect(bounds, radius).Op(gtx.Ops))
			strokeRRect(gtx, border, bounds, radius)
			call.Add(gtx.Ops)
			return layout.Dimensions{Size: bounds.Max}
		}),
	}
	if p.spEdited {
		children = append(children,
			layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layoutOptMiniPill(gtx, theme, &p.spResetButton, fmt.Sprintf("Reset (%d)", p.career.SkillPoint), highlightColors{})
			}),
		)
	} else {
		children = append(children,
			layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
			layout.Flexed(1, textLabel(theme, captionTextSize, fmt.Sprintf("%d owned skills", len(p.career.SkillArray)), colorTextFaint).Layout),
		)
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx, children...)
}

func (p *skillOptimizerPage) layoutCareerStylePills(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	gap := gtx.Dp(unit.Dp(4))
	var size image.Point
	for style := range races.RunStyleIter() {
		var hl highlightColors
		if p.styleOverride == style {
			hl = selectionHighlight
		}
		o := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		d := layoutOptMiniPill(gtx, theme, &p.styleButtons[style], style.String(), hl)
		o.Pop()
		size.X += d.Size.X + gap
		size.Y = max(size.Y, d.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

func (p *skillOptimizerPage) layoutCareerMoodPills(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	gap := gtx.Dp(unit.Dp(4))
	var size image.Point
	for i, opt := range optMoodOptions {
		var hl highlightColors
		if p.moodMode == opt.mode {
			hl = selectionHighlight
		}
		o := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		d := layoutOptMiniPill(gtx, theme, &p.moodButtons[i], opt.label, hl)
		o.Pop()
		size.X += d.Size.X + gap
		size.Y = max(size.Y, d.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

// layoutMemberSelector renders the fielded Team Trials members grouped by category so clicking one
// picks both the replaced teammate and the Team Trials category.
func (p *skillOptimizerPage) layoutMemberSelector(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						lbl := textLabel(theme, smallTextSize, "Replace TT Member", colorText)
						lbl.Font.Weight = font.SemiBold
						return lbl.Layout(gtx)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if p.selectedMember() == nil {
							return layout.Dimensions{}
						}
						return layoutOptBadge(gtx, theme, p.category.String(), colorSelection, colorAccentBright)
					}),
				)
			})
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			if len(p.ttMembers) == 0 {
				return layout.UniformInset(optCardPadding).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return layoutCenteredText(gtx, theme, "No fielded Team Trials members found in Saved races", colorTextMuted)
				})
			}
			// Build flat visual list of category headers and member rows
			type listEntry struct {
				isHeader bool
				cat      races.DistanceType
				member   int
			}
			entries := make([]listEntry, 0, len(p.ttMembers)+5)
			for cat := range races.DistanceTypeIter() {
				indices := p.ttByCategory[cat]
				if len(indices) == 0 {
					continue
				}
				entries = append(entries, listEntry{isHeader: true, cat: cat})
				for _, idx := range indices {
					entries = append(entries, listEntry{member: idx})
				}
			}
			list := material.List(theme, &p.memberList)
			styleScrollbar(&list.ScrollbarStyle)
			return list.Layout(gtx, len(entries), func(gtx layout.Context, i int) layout.Dimensions {
				e := entries[i]
				if e.isHeader {
					return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(2), Left: optCardPadding, Right: optCardPadding}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						lbl := textLabel(theme, captionTextSize, strings.ToUpper(e.cat.String()), colorTextFaint)
						lbl.Font.Weight = font.SemiBold
						return lbl.Layout(gtx)
					})
				}
				if p.running {
					gtx = gtx.Disabled()
				}
				return p.layoutMemberRow(gtx, theme, &p.ttMembers[e.member])
			})
		}),
	)
}

// layoutMemberRow draws one clickable fielded Team Trials runner row.
func (p *skillOptimizerPage) layoutMemberRow(gtx layout.Context, theme *material.Theme, m *optTTMember) layout.Dimensions {
	selected := m.trainedCharaId == p.selectedMemberID
	return m.button.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		macro := op.Record(gtx.Ops)
		dims := layout.Inset{Top: unit.Dp(5), Bottom: unit.Dp(5), Left: optCardPadding, Right: optCardPadding}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			avgStr := "-"
			if m.realRaces > 0 {
				avgStr = groupedDigits(m.realAvg)
			}
			nameCol := colorText
			if selected {
				nameCol = colorTextBright
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					lbl := textLabel(theme, smallTextSize, m.name, nameCol)
					if selected {
						lbl.Font.Weight = font.SemiBold
					}
					return lbl.Layout(gtx)
				}),
				layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
				layout.Rigid(textLabel(theme, captionTextSize, m.style.String(), colorTextMuted).Layout),
				layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := textLabel(theme, captionTextSize, avgStr, colorTextMuted)
					lbl.Alignment = text.End
					w := gtx.Dp(unit.Dp(46))
					gtx.Constraints.Min.X = w
					gtx.Constraints.Max.X = w
					return lbl.Layout(gtx)
				}),
			)
		})
		call := macro.Stop()

		bounds := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, dims.Size.Y)}
		switch {
		case selected:
			fillRect(gtx, colorSelection, bounds)
			fillRect(gtx, colorAccent, image.Rect(0, 0, gtx.Dp(selectionBarWidth), bounds.Max.Y))
		case m.button.Hovered():
			fillRect(gtx, colorHover, bounds)
		}
		call.Add(gtx.Ops)
		defer clip.Rect(bounds).Push(gtx.Ops).Pop()
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Dimensions{Size: bounds.Max}
	})
}

// layoutMiddleColumn renders the candidate skill pool header, tableView and summary footer.
func (p *skillOptimizerPage) layoutMiddleColumn(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layoutFramedSubpane(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							lbl := textLabel(theme, smallTextSize, "Candidate Skills", colorText)
							lbl.Font.Weight = font.SemiBold
							return lbl.Layout(gtx)
						}),
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							lbl := textLabel(theme, captionTextSize, p.candidateSummaryText(), colorTextMuted)
							lbl.Alignment = text.End
							gtx.Constraints.Min.X = gtx.Constraints.Max.X
							return lbl.Layout(gtx)
						}),
					)
				})
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				if !p.hasCareer {
					return layoutCenteredText(gtx, theme, "Load a career JSON to inspect purchasable skills", colorTextMuted)
				}
				if len(p.candidateRows) == 0 {
					return layoutCenteredText(gtx, theme, "No purchasable skills found in this career snapshot", colorTextMuted)
				}
				return p.candidateTable.layout(gtx, theme)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if len(p.candidateRows) == 0 {
					return layout.Dimensions{}
				}
				line := gtx.Dp(borderWidth)
				fillRect(gtx, colorBorder, image.Rect(0, 0, gtx.Constraints.Max.X, line))
				return layout.Inset{Top: unit.Dp(4), Bottom: unit.Dp(4), Left: pageToolbarPaddingX, Right: pageToolbarPaddingX}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return textLabel(theme, captionTextSize, "Click any row to cycle In → Pinned → Excluded", colorTextFaint).Layout(gtx)
				})
			}),
		)
	})
}

// candidateSummaryText formats the candidate pool count, pruned count and override counts.
func (p *skillOptimizerPage) candidateSummaryText() string {
	if !p.hasCareer {
		return ""
	}
	total := len(p.candidateRows)
	pruned, pinned, excluded := 0, 0, 0
	for i := range p.candidateRows {
		r := &p.candidateRows[i]
		if r.pruned {
			pruned++
		}
		switch r.state {
		case skillOverridePinned:
			pinned++
		case skillOverrideExcluded:
			excluded++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d candidate options", total)
	if pruned > 0 && p.prunedCategory != races.NoneDistance {
		fmt.Fprintf(&b, " (%d pruned for %s)", pruned, p.prunedCategory)
	}
	if pinned > 0 {
		fmt.Fprintf(&b, " · %d pinned", pinned)
	}
	if excluded > 0 {
		fmt.Fprintf(&b, " · %d excluded", excluded)
	}
	return b.String()
}

// layoutRightColumn renders the pre-run guide or the verified KPI strip, view toggle and active
// result view (Buy List / Alternatives / Score Breakdown).
func (p *skillOptimizerPage) layoutRightColumn(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layoutFramedSubpane(gtx, func(gtx layout.Context) layout.Dimensions {
		if !p.hasResult {
			return p.layoutEmptyResults(gtx, theme)
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return p.layoutResultsKPIStrip(gtx, theme)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return p.layoutViewToggleBar(gtx, theme)
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				switch p.activeView {
				case optViewAlternatives:
					return p.altTable.layout(gtx, theme)
				case optViewBreakdown:
					return p.layoutScoreBreakdown(gtx, theme)
				default:
					return p.layoutBuyListView(gtx, theme)
				}
			}),
		)
	})
}

// layoutEmptyResults draws an actionable prompt before the first optimization run.
func (p *skillOptimizerPage) layoutEmptyResults(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	var msg string
	switch {
	case !p.hasCareer:
		msg = "Load active_career.json (written automatically by the umango_career.dll Hachimi plugin)\nor click Load JSON above, pick a Team Trials member to replace, and click Optimize."
	case p.selectedMember() == nil:
		msg = "Select a fielded Team Trials member on the left to replace, then click Optimize."
	default:
		m := p.selectedMember()
		msg = fmt.Sprintf("Ready to optimize %s (%s SP) replacing %s on %s.\nPin or exclude any skills in the middle table, then click Optimize.",
			p.careerDisplayName(), groupedDigits(p.spBudget), m.name, p.category)
	}
	return layout.UniformInset(unit.Dp(18)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layoutCenteredText(gtx, theme, msg, colorTextMuted)
	})
}

// layoutResultsKPIStrip draws the headline score, paired deltas with 95% CI, SP usage, and the
// compact KPI comparison table (Optimal vs Buy Nothing vs Replaced).
func (p *skillOptimizerPage) layoutResultsKPIStrip(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	eval := p.inspectedEval()
	base := &p.result.Baseline
	mate := &p.result.Teammate
	dBase, dMate := p.inspectedDeltas()
	remSP := p.resultBudget - eval.SPUsed

	title := "Optimal Build"
	if p.inspectedAlt > 0 {
		title = fmt.Sprintf("Alternative #%d", p.inspectedAlt+1)
	}

	inset := layout.Inset{Top: unit.Dp(8), Bottom: unit.Dp(8), Left: pageToolbarPaddingX, Right: pageToolbarPaddingX}
	dims := inset.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			// Top headline + SP summary (+ optional Back to #1 pill)
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				children := []layout.FlexChild{
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						lbl := textLabel(theme, unit.Sp(14), fmt.Sprintf("%s: %s pts", title, fmtScore(eval.MeanScore)), colorTextBright)
						lbl.Font.Weight = font.ExtraBold
						return lbl.Layout(gtx)
					}),
					layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						spText := fmt.Sprintf("%s / %s SP (%s left)", groupedDigits(eval.SPUsed), groupedDigits(p.resultBudget), groupedDigits(remSP))
						lbl := textLabel(theme, captionTextSize, spText, colorTextMuted)
						lbl.Alignment = text.End
						gtx.Constraints.Min.X = gtx.Constraints.Max.X
						return lbl.Layout(gtx)
					}),
				}
				if p.inspectedAlt > 0 {
					children = append(children,
						layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layoutOptMiniPill(gtx, theme, &p.backToBestBtn, "Back to #1", selectionHighlight)
						}),
					)
				}
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx, children...)
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(3)}.Layout),
			// Paired delta line with ±CI95
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				baseText := fmt.Sprintf("Δ Buy 0: %s ± %s",
					formatSignedInt(int(math.Round(dBase.Mean))),
					groupedDigits(int(math.Round(dBase.CI95Half))),
				)
				mateLabel := "Δ Replaced"
				if p.resultMateName != "" {
					mateLabel = "Δ " + p.resultMateName
				}
				mateText := fmt.Sprintf("%s: %s ± %s",
					mateLabel,
					formatSignedInt(int(math.Round(dMate.Mean))),
					groupedDigits(int(math.Round(dMate.CI95Half))),
				)
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						lbl := textLabel(theme, captionTextSize, baseText, deltaColor(dBase.Mean, 1))
						lbl.Font.Weight = font.SemiBold
						return lbl.Layout(gtx)
					}),
					layout.Rigid(layout.Spacer{Width: unit.Dp(12)}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						lbl := textLabel(theme, captionTextSize, mateText, deltaColor(dMate.Mean, 1))
						lbl.Font.Weight = font.SemiBold
						return lbl.Layout(gtx)
					}),
				)
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
			// Compact 4-column KPI comparison table
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				rows := []optKpiRow{
					{"Mean Score", fmtScore(eval.MeanScore), fmtScore(base.MeanScore), fmtScore(mate.MeanScore)},
					{"Win% / Top3%", fmt.Sprintf("%.1f%% / %.1f%%", eval.WinRate*100, eval.Top3Rate*100),
						fmt.Sprintf("%.1f%% / %.1f%%", base.WinRate*100, base.Top3Rate*100),
						fmt.Sprintf("%.1f%% / %.1f%%", mate.WinRate*100, mate.Top3Rate*100)},
					{"Full Spurt%", fmtPct(eval.FullSpurtRate), fmtPct(base.FullSpurtRate), fmtPct(mate.FullSpurtRate)},
					{"HP Out%", fmtPct(eval.HPOutRate), fmtPct(base.HPOutRate), fmtPct(mate.HPOutRate)},
				}
				return layoutOptKpiTable(gtx, theme, title, rows)
			}),
		)
	})
	line := gtx.Dp(borderWidth)
	fillRect(gtx, colorBorder, image.Rect(0, dims.Size.Y-line, dims.Size.X, dims.Size.Y))
	return dims
}

type optKpiRow struct {
	metric, opt, base, mate string
}

// layoutOptKpiTable draws a 4-column micro-table matching h2h's layoutKpiTable style.
func layoutOptKpiTable(gtx layout.Context, theme *material.Theme, optHeader string, rows []optKpiRow) layout.Dimensions {
	rowH := gtx.Dp(h2hKpiRowHeight)
	drawRow := func(m, o, b, t string, cm, co, cb, ct color.NRGBA, bold bool) layout.FlexChild {
		return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.Y = rowH
			gtx.Constraints.Max.Y = rowH
			cell := func(s string, col color.NRGBA, align text.Alignment) layout.Widget {
				return func(gtx layout.Context) layout.Dimensions {
					lbl := textLabel(theme, captionTextSize, s, col)
					lbl.Alignment = align
					if bold {
						lbl.Font.Weight = font.SemiBold
					}
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return lbl.Layout(gtx)
				}
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1.1, cell(m, cm, text.Start)),
				layout.Flexed(1.0, cell(o, co, text.End)),
				layout.Flexed(1.0, cell(b, cb, text.End)),
				layout.Flexed(1.0, cell(t, ct, text.End)),
			)
		})
	}
	children := make([]layout.FlexChild, 0, len(rows)+1)
	children = append(children, drawRow("Metric", optHeader, "Buy Nothing", "Replaced", colorTextFaint, colorAccentBright, colorTextMuted, colorCompare, true))
	for _, r := range rows {
		children = append(children, drawRow(r.metric, r.opt, r.base, r.mate, colorTextMuted, colorTextBright, colorText, colorText, false))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
}

// layoutViewToggleBar draws the Buy List / Alternatives / Score Breakdown toggle pills.
func (p *skillOptimizerPage) layoutViewToggleBar(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
		gap := gtx.Dp(filterGap)
		var size image.Point
		for tab := range optViewCount {
			var hl highlightColors
			if tab == p.activeView {
				hl = selectionHighlight
			}
			o := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
			d := layoutPill(gtx, theme, &p.viewTabs[tab], optViewLabels[tab], hl)
			o.Pop()
			size.X += d.Size.X + gap
			size.Y = max(size.Y, d.Size.Y)
		}
		size.X = max(size.X-gap, 0)
		return layout.Dimensions{Size: size}
	})
}

// layoutBuyListView renders the actionable in-game skill shopping checklist and SP totals footer.
func (p *skillOptimizerPage) layoutBuyListView(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	eval := p.inspectedEval()
	remSP := p.resultBudget - eval.SPUsed

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			if len(p.buyItems) == 0 {
				return layoutCenteredText(gtx, theme, "No additional skills recommended — buy nothing scores highest.", colorTextMuted)
			}
			list := material.List(theme, &p.buyList)
			styleScrollbar(&list.ScrollbarStyle)
			return list.Layout(gtx, len(p.buyItems), func(gtx layout.Context, i int) layout.Dimensions {
				return p.layoutBuyItemRow(gtx, theme, i, &p.buyItems[i])
			})
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			line := gtx.Dp(borderWidth)
			fillRect(gtx, colorBorder, image.Rect(0, 0, gtx.Constraints.Max.X, line))
			summary := fmt.Sprintf("Buy %d skills · %s / %s SP spent (%s SP remaining)",
				len(p.buyItems),
				groupedDigits(eval.SPUsed),
				groupedDigits(p.resultBudget),
				groupedDigits(remSP),
			)
			return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(6), Left: pageToolbarPaddingX, Right: pageToolbarPaddingX}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				lbl := textLabel(theme, smallTextSize, summary, colorText)
				lbl.Font.Weight = font.SemiBold
				return lbl.Layout(gtx)
			})
		}),
	)
}

// layoutBuyItemRow renders one skill entry in the in-game buy checklist.
func (p *skillOptimizerPage) layoutBuyItemRow(gtx layout.Context, theme *material.Theme, idx int, item *optBuyItem) layout.Dimensions {
	macro := op.Record(gtx.Ops)
	dims := layout.Inset{Top: unit.Dp(5), Bottom: unit.Dp(5), Left: pageToolbarPaddingX, Right: pageToolbarPaddingX}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		badgeText, badgeBg, badgeFg := skillRarityBadge(item.rarity)
		procStr, ptsStr := "-", "-"
		if item.hasCounts {
			procStr = fmt.Sprintf("%.0f%%", item.procRate*100)
			ptsStr = fmt.Sprintf("%.0f pts", item.avgPoints)
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layoutOptBadge(gtx, theme, badgeText, badgeBg, badgeFg)
			}),
			layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				if item.prereq == "" {
					lbl := textLabel(theme, smallTextSize, item.name, colorTextBright)
					lbl.Font.Weight = font.SemiBold
					return lbl.Layout(gtx)
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						lbl := textLabel(theme, smallTextSize, item.name, colorTextBright)
						lbl.Font.Weight = font.SemiBold
						return lbl.Layout(gtx)
					}),
					layout.Rigid(textLabel(theme, captionTextSize, item.prereq, colorTextFaint).Layout),
				)
			}),
			layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				w := gtx.Dp(unit.Dp(26))
				gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
				lbl := textLabel(theme, captionTextSize, fmt.Sprintf("Lv%d", item.hintLevel), colorTextMuted)
				lbl.Alignment = text.Middle
				return lbl.Layout(gtx)
			}),
			layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				w := gtx.Dp(unit.Dp(52))
				gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
				lbl := textLabel(theme, smallTextSize, fmt.Sprintf("%d SP", item.cost), colorAccentBright)
				lbl.Font.Weight = font.SemiBold
				lbl.Alignment = text.End
				return lbl.Layout(gtx)
			}),
			layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				w := gtx.Dp(unit.Dp(38))
				gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
				lbl := textLabel(theme, captionTextSize, procStr, colorTextMuted)
				lbl.Alignment = text.End
				return lbl.Layout(gtx)
			}),
			layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				w := gtx.Dp(unit.Dp(48))
				gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
				lbl := textLabel(theme, captionTextSize, ptsStr, colorText)
				lbl.Alignment = text.End
				return lbl.Layout(gtx)
			}),
		)
	})
	call := macro.Stop()
	bounds := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, dims.Size.Y)}
	if idx%2 == 1 {
		fillRect(gtx, colorStripe, bounds)
	}
	call.Add(gtx.Ops)
	return layout.Dimensions{Size: bounds.Max}
}

// layoutScoreBreakdown renders the 10-category TT raw score breakdown comparing Optimal Build vs
// Buy Nothing vs Replaced Teammate.
func (p *skillOptimizerPage) layoutScoreBreakdown(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	eval := p.inspectedEval()
	base := &p.result.Baseline
	mate := &p.result.Teammate

	type bdRow struct {
		name               string
		opt, base, mate    float64
		isHeader, isTotal  bool
	}
	rows := make([]bdRow, 0, racesim.H2HScoreCategories+2)
	rows = append(rows, bdRow{name: "Category", isHeader: true})
	for k, name := range h2hbCategoryNames {
		rows = append(rows, bdRow{
			name: name,
			opt:  eval.Breakdown[k],
			base: base.Breakdown[k],
			mate: mate.Breakdown[k],
		})
	}
	rows = append(rows, bdRow{
		name:    "Total (Raw TT)",
		opt:     eval.MeanScore,
		base:    base.MeanScore,
		mate:    mate.MeanScore,
		isTotal: true,
	})

	list := material.List(theme, &p.breakdownList)
	styleScrollbar(&list.ScrollbarStyle)
	rowH := gtx.Dp(optTableRowHeight)
	return list.Layout(gtx, len(rows), func(gtx layout.Context, i int) layout.Dimensions {
		r := rows[i]
		gtx.Constraints.Min.Y = rowH
		gtx.Constraints.Max.Y = rowH
		size := image.Pt(gtx.Constraints.Max.X, rowH)

		if r.isHeader {
			fillRect(gtx, colorPanel, image.Rectangle{Max: size})
			fillRect(gtx, colorBorder, image.Rect(0, rowH-gtx.Dp(borderWidth), size.X, rowH))
		} else if r.isTotal {
			fillRect(gtx, colorSelection, image.Rectangle{Max: size})
			fillRect(gtx, colorBorderStrong, image.Rect(0, 0, size.X, gtx.Dp(borderWidth)))
		} else if i%2 == 0 {
			fillRect(gtx, colorStripe, image.Rectangle{Max: size})
		}

		cell := func(s string, col color.NRGBA, align text.Alignment, bold bool) layout.Widget {
			return func(gtx layout.Context) layout.Dimensions {
				lbl := textLabel(theme, captionTextSize, s, col)
				lbl.Alignment = align
				if bold {
					lbl.Font.Weight = font.SemiBold
				}
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return lbl.Layout(gtx)
			}
		}

		return layout.Inset{Left: pageToolbarPaddingX, Right: pageToolbarPaddingX}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			if r.isHeader {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1.4, cell("Category", colorTextMuted, text.Start, true)),
					layout.Flexed(0.8, cell("Optimal", colorAccentBright, text.End, true)),
					layout.Flexed(0.8, cell("Buy 0", colorTextMuted, text.End, true)),
					layout.Flexed(0.8, cell("Δ Base", colorTextMuted, text.End, true)),
					layout.Flexed(0.8, cell("Mate", colorCompare, text.End, true)),
					layout.Flexed(0.8, cell("Δ Mate", colorTextMuted, text.End, true)),
				)
			}
			dBase := r.opt - r.base
			dMate := r.opt - r.mate
			bold := r.isTotal
			nameCol := colorText
			if bold {
				nameCol = colorTextBright
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1.4, cell(r.name, nameCol, text.Start, bold)),
				layout.Flexed(0.8, cell(fmtScore(r.opt), colorTextBright, text.End, bold)),
				layout.Flexed(0.8, cell(fmtScore(r.base), colorTextMuted, text.End, bold)),
				layout.Flexed(0.8, cell(formatSignedInt(int(math.Round(dBase))), deltaColor(dBase, 0.5), text.End, bold)),
				layout.Flexed(0.8, cell(fmtScore(r.mate), colorTextMuted, text.End, bold)),
				layout.Flexed(0.8, cell(formatSignedInt(int(math.Round(dMate))), deltaColor(dMate, 0.5), text.End, bold)),
			)
		})
	})
}

// Helper widgets and formatting functions

func layoutOptBadge(gtx layout.Context, theme *material.Theme, label string, bg, fg color.NRGBA) layout.Dimensions {
	pad := image.Pt(gtx.Dp(unit.Dp(6)), gtx.Dp(unit.Dp(2)))
	gtx.Constraints.Min = image.Point{}
	lbl := textLabel(theme, captionTextSize, label, fg)
	lbl.Font.Weight = font.SemiBold
	m := op.Record(gtx.Ops)
	o := op.Offset(pad).Push(gtx.Ops)
	d := lbl.Layout(gtx)
	o.Pop()
	call := m.Stop()
	box := image.Rectangle{Max: d.Size.Add(pad.Mul(2))}
	paint.FillShape(gtx.Ops, bg, clip.UniformRRect(box, gtx.Dp(controlRadius)).Op(gtx.Ops))
	call.Add(gtx.Ops)
	return layout.Dimensions{Size: box.Max}
}

func layoutOptMiniPill(
	gtx layout.Context,
	theme *material.Theme,
	button *widget.Clickable,
	label string,
	highlight highlightColors,
) layout.Dimensions {
	active := highlight != highlightColors{}
	pad := image.Pt(gtx.Dp(h2hMiniPillPaddingX), gtx.Dp(h2hMiniPillPaddingY))
	return button.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		c := colorTextMuted
		if active || button.Hovered() {
			c = colorText
		}
		gtx.Constraints.Min = image.Point{}
		m := op.Record(gtx.Ops)
		o := op.Offset(pad).Push(gtx.Ops)
		d := textLabel(theme, captionTextSize, label, c).Layout(gtx)
		o.Pop()
		call := m.Stop()
		b := image.Rectangle{Max: d.Size.Add(pad.Mul(2))}
		r := b.Dy() / 2
		border := colorBorderStrong
		if active {
			paint.FillShape(gtx.Ops, highlight.fill, clip.UniformRRect(b, r).Op(gtx.Ops))
			border = highlight.accent
		} else if button.Hovered() {
			paint.FillShape(gtx.Ops, colorHover, clip.UniformRRect(b, r).Op(gtx.Ops))
		}
		strokeRRect(gtx, border, b, r)
		call.Add(gtx.Ops)
		defer clip.Rect(b).Push(gtx.Ops).Pop()
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Dimensions{Size: b.Max}
	})
}

func (p *skillOptimizerPage) careerDisplayName() string {
	return p.charaName(p.career.CharaId, p.career.CardId, 0)
}

func (p *skillOptimizerPage) charaName(charaId, cardId, fallbackId int) string {
	if p.dataStore != nil {
		if charaId == 0 && cardId != 0 {
			charaId = p.dataStore.CardChara(cardId)
		}
		if name := p.dataStore.CharaName(charaId); name != "" {
			return name
		}
		if cardId != 0 {
			if names := p.dataStore.VeteranCardCharaTitle([]int{cardId}); len(names) > 0 && names[0] != "" {
				return names[0]
			}
		}
	}
	if charaId != 0 {
		return fmt.Sprintf("Uma #%d", charaId)
	}
	if cardId != 0 {
		return fmt.Sprintf("Card #%d", cardId)
	}
	return fmt.Sprintf("#%d", fallbackId)
}

func (p *skillOptimizerPage) skillName(id int) string {
	if p.dataStore != nil {
		if name := p.dataStore.SkillName(id); name != "" {
			return name
		}
	}
	return fmt.Sprintf("Skill #%d", id)
}

func bestCareerCategory(s racesim.CareerSnapshot) races.DistanceType {
	if s.ProperGroundDirt >= 7 && s.ProperGroundDirt >= s.ProperGroundTurf {
		return races.Dirt
	}
	apts := [5]int{
		races.Sprint: s.ProperDistanceShort,
		races.Mile:   s.ProperDistanceMile,
		races.Medium: s.ProperDistanceMiddle,
		races.Long:   s.ProperDistanceLong,
	}
	best := races.Mile
	for _, cat := range [...]races.DistanceType{races.Medium, races.Sprint, races.Long} {
		if apts[cat] > apts[best] {
			best = cat
		}
	}
	return best
}

func defaultCareerStyle(s racesim.CareerSnapshot) races.RunStyle {
	if s.RaceRunningStyle >= int(races.Front) && s.RaceRunningStyle <= int(races.End) {
		return races.RunStyle(s.RaceRunningStyle)
	}
	apts := [4]int{
		s.ProperRunningStyleNige,
		s.ProperRunningStyleSenko,
		s.ProperRunningStyleSashi,
		s.ProperRunningStyleOikomi,
	}
	best := 0
	for i := 1; i < len(apts); i++ {
		if apts[i] > apts[best] {
			best = i
		}
	}
	return races.RunStyle(best + 1)
}

func formatCandidateSkillName(name string, rarity int) string {
	switch {
	case rarity == 2:
		return "[Gold] " + name
	case rarity == 6:
		return "[Evo] " + name
	case rarity >= 3 && rarity <= 5:
		return "[Unique] " + name
	default:
		return name
	}
}

func skillRarityBadge(rarity int) (label string, bg, fg color.NRGBA) {
	switch {
	case rarity == 2:
		return "GOLD", colorSkillGoldBg, colorSkillGold
	case rarity == 6:
		return "EVO", colorSkillEvolvedBg, colorSkillEvolved
	case rarity >= 3 && rarity <= 5:
		return "UNIQ", colorSkillUniqueBg, colorSkillUnique
	default:
		return "WHT", colorSkillWhiteBg, colorTextMuted
	}
}

func buyRarityRank(rarity int) int {
	switch {
	case rarity == 6:
		return 0
	case rarity == 2:
		return 1
	case rarity >= 3 && rarity <= 5:
		return 2
	default:
		return 3
	}
}

func candidateStateLabel(r *optCandidateRow) string {
	switch r.state {
	case skillOverridePinned:
		return "Pinned"
	case skillOverrideExcluded:
		return "Excluded"
	}
	if r.pruned {
		return "Pruned"
	}
	return "In"
}

func candidateStateOrder(r optCandidateRow) int {
	switch r.state {
	case skillOverridePinned:
		return 0
	case skillOverrideExcluded:
		return 2
	}
	if r.pruned {
		return 3
	}
	return 1
}

// compareScreened always keeps unscreened rows after screened rows regardless of sort direction.
func compareScreened(sa, sb bool, va, vb float64, sign int) int {
	switch {
	case sa && !sb:
		return -1
	case !sa && sb:
		return 1
	case !sa && !sb:
		return 0
	default:
		return sign * cmp.Compare(va, vb)
	}
}

func countBoughtSkills(sel racesim.SkillSelection) int {
	n := 0
	for _, opt := range sel {
		if opt > 0 {
			n++
		}
	}
	return n
}

func formatOptRaceCount(n int) string {
	switch {
	case n >= 10000:
		return fmt.Sprintf("%.0fk", float64(n)/1000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return strconv.Itoa(n)
	}
}

func formatOptProgress(prog racesim.OptimizeProgress) string {
	stage := strings.TrimSpace(prog.Stage)
	switch stage {
	case "", "prepare":
		return "Preparing…"
	case "screen":
		stage = "Screening skills"
	case "init":
		stage = "Initial batch"
	case "verify":
		stage = "Verifying finalists"
	case "done":
		return fmt.Sprintf("%s races in %.1fs", formatOptRaceCount(prog.RacesSimulated), prog.Elapsed.Seconds())
	default:
		stage = strings.ToUpper(stage[:1]) + stage[1:]
	}
	var parts []string
	parts = append(parts, stage)
	if prog.RacesSimulated > 0 {
		parts = append(parts, formatOptRaceCount(prog.RacesSimulated)+" races")
	}
	if prog.CurrentBest > 0 {
		parts = append(parts, "best "+fmtScore(prog.CurrentBest))
	}
	return strings.Join(parts, " · ")
}
