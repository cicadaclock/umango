package ui

import (
	"cmp"
	"errors"
	"fmt"
	"image"
	"image/color"
	"log"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gioui.org/font"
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
	h2hPanelTitle       = "Head-to-Head TT Analysis"
	h2hRunButtonText    = "Run 10,000 Trials"
	h2hRecentRoundCount = 8
	h2hTableRowHeight   = unit.Dp(26)
	h2hSlotPaddingX     = unit.Dp(10)
	h2hSlotPaddingY     = unit.Dp(6)
	h2hCardBorderWidth  = unit.Dp(3)
	h2hKpiStripPadding  = unit.Dp(8)
	h2hKpiRowHeight     = unit.Dp(18)
	h2hSplitColGap      = unit.Dp(12)
	h2hMiniPillPaddingX = unit.Dp(7)
	h2hMiniPillPaddingY = unit.Dp(2)
)

// Slots of the head-to-head comparison
const (
	h2hSlotA = iota
	h2hSlotB
	h2hSlotCount
)

// Left panel chart views
const (
	h2hChartScore = iota
	h2hChartDelta
	h2hChartPlacement
	h2hChartCount
)

var h2hChartNames = [h2hChartCount]string{
	h2hChartScore:     "Score Dist",
	h2hChartDelta:     "Diff (A−B)",
	h2hChartPlacement: "Placements",
}

// Right panel breakdown views
const (
	h2hDetailBreakdown = iota
	h2hDetailCourses
	h2hDetailSkills
	h2hDetailBuildMood
	h2hDetailCount
)

var h2hDetailNames = [h2hDetailCount]string{
	h2hDetailBreakdown: "Score Breakdown",
	h2hDetailCourses:   "By Course",
	h2hDetailSkills:    "Skills",
	h2hDetailBuildMood: "Build & Mood",
}

// Mood modes offered in the H2H toolbar
var h2hMoodOptions = [...]struct {
	mode  racesim.H2HMoodMode
	label string
}{
	{racesim.H2HMoodRandom, "Random"},
	{racesim.H2HMoodGreat, "Great"},
	{racesim.H2HMoodGood, "Good"},
	{racesim.H2HMoodNormal, "Normal"},
	{racesim.H2HMoodBad, "Bad"},
	{racesim.H2HMoodAwful, "Awful"},
}

// Opponent pool modes
const (
	h2hOpponentsRecent = iota
	h2hOpponentsLatest
	h2hOpponentsCount
)

var h2hOpponentLabels = [h2hOpponentsCount]string{
	h2hOpponentsRecent: "Recent TT (8)",
	h2hOpponentsLatest: "Latest TT (1)",
}

var h2hSlotHighlights = [h2hSlotCount]highlightColors{
	h2hSlotA: selectionHighlight,
	h2hSlotB: comparisonHighlight,
}

var h2hSlotAccents = [h2hSlotCount]color.NRGBA{
	h2hSlotA: colorAccent,
	h2hSlotB: colorCompare,
}

// Course breakdown table columns
const (
	courseColName = iota
	courseColDist
	courseColTrials
	courseColMeanA
	courseColMeanB
	courseColDelta
	courseColAAhead
	courseColWinA
	courseColWinB
	courseColSpurtA
	courseColSpurtB
	courseColHPOutA
	courseColHPOutB
	courseColCount
)

var h2hCourseHeaders = []string{
	courseColName:   "Course",
	courseColDist:   "Dist",
	courseColTrials: "N",
	courseColMeanA:  "A Avg",
	courseColMeanB:  "B Avg",
	courseColDelta:  "Δ",
	courseColAAhead: "A Ahead",
	courseColWinA:   "A 1st",
	courseColWinB:   "B 1st",
	courseColSpurtA: "A Spurt",
	courseColSpurtB: "B Spurt",
	courseColHPOutA: "A HP0",
	courseColHPOutB: "B HP0",
}

var h2hCourseStyles = []tableColumn{
	courseColName:   {fill: true, fillFitsCells: true},
	courseColDist:   {alignment: text.End, sample: "3600m"},
	courseColTrials: {alignment: text.End, sample: "1000"},
	courseColMeanA:  {alignment: text.End, sample: "99,999"},
	courseColMeanB:  {alignment: text.End, sample: "99,999"},
	courseColDelta:  {alignment: text.End, sample: "+99,999"},
	courseColAAhead: {alignment: text.End, sample: "100.0%"},
	courseColWinA:   {alignment: text.End, sample: "100.0%"},
	courseColWinB:   {alignment: text.End, sample: "100.0%"},
	courseColSpurtA: {alignment: text.End, sample: "100.0%"},
	courseColSpurtB: {alignment: text.End, sample: "100.0%"},
	courseColHPOutA: {alignment: text.End, sample: "100.0%"},
	courseColHPOutB: {alignment: text.End, sample: "100.0%"},
}

// Skill comparison table columns
const (
	h2hSkillColName = iota
	h2hSkillColRarity
	h2hSkillColOwner
	h2hSkillColProcA
	h2hSkillColProcB
	h2hSkillColPtsA
	h2hSkillColPtsB
	h2hSkillColDelta
	h2hSkillColCount
)

var h2hSkillHeaders = []string{
	h2hSkillColName:   "Skill",
	h2hSkillColRarity: "Type",
	h2hSkillColOwner:  "Owner",
	h2hSkillColProcA:  "A Proc%",
	h2hSkillColProcB:  "B Proc%",
	h2hSkillColPtsA:   "A Pts",
	h2hSkillColPtsB:   "B Pts",
	h2hSkillColDelta:  "Δ Pts",
}

var h2hSkillStyles = []tableColumn{
	h2hSkillColName:   {fill: true},
	h2hSkillColRarity: {alignment: text.Middle, sample: "Evolved"},
	h2hSkillColOwner:  {alignment: text.Middle, sample: "Both"},
	h2hSkillColProcA:  {alignment: text.End, sample: "100.0%"},
	h2hSkillColProcB:  {alignment: text.End, sample: "100.0%"},
	h2hSkillColPtsA:   {alignment: text.End, sample: "9999"},
	h2hSkillColPtsB:   {alignment: text.End, sample: "9999"},
	h2hSkillColDelta:  {alignment: text.End, sample: "+9,999"},
}

// h2hRunResult delivers a finished H2H simulation to the window goroutine
type h2hRunResult struct {
	report racesim.H2HReport
	err    error
}

// h2hSlot holds one selected contestant and its UI controls
type h2hSlot struct {
	entry         *rosterEntry
	styleOverride races.RunStyle
	pickButton    widget.Clickable
	styleButtons  [races.End + 1]widget.Clickable
}

// contestant returns a copy of the slot's contestant with any style override applied
func (s *h2hSlot) contestant() racesim.Contestant {
	c := s.entry.contestant
	if s.styleOverride != races.NoneStyle {
		c.RunningStyle = int(s.styleOverride)
	}
	return c
}

// headToHeadPage compares two veterans over 10,000 simulated Team Trials races on any category
type headToHeadPage struct {
	dataStore  *data.DataStore
	engines    *engineHolder
	resultsDir string
	vets       *veteran.VeteranSlice
	ttSummary  races.TTUmaSummary
	roster     []rosterEntry

	panel      panel
	slots      [h2hSlotCount]h2hSlot
	swapButton widget.Clickable

	// Category selection (always one of Sprint..Dirt)
	categoryButtons [races.Dirt + 1]widget.Clickable
	category        races.DistanceType

	// Mood and opponent pool selectors
	moodButtons     [len(h2hMoodOptions)]widget.Clickable
	moodMode        racesim.H2HMoodMode
	opponentButtons [h2hOpponentsCount]widget.Clickable
	opponentMode    int

	runButton  widget.Clickable
	loadButton widget.Clickable
	choosing   bool
	vetLoads   chan veteranLoad

	// Picker state: pickerSlot >= 0 shows the full veteran selection table for that slot
	pickerSlot        int
	closePickerButton widget.Clickable
	retiredToggle     widget.Clickable
	includeRetiredTT  bool
	filter            rosterFilter
	pickerShown       []int
	pickerTable       tableView

	// Background simulation state
	running   bool
	stop      *atomic.Bool
	results   chan h2hRunResult
	errText   string
	hasReport bool
	stale     bool
	report    racesim.H2HReport
	// Contestants and category that produced report
	reportNameA, reportNameB string
	reportCategory           races.DistanceType
	reportMoodMode           racesim.H2HMoodMode

	// Visualizations & detail tables built from report
	chartTabs      [h2hChartCount]widget.Clickable
	activeChart    int
	scoreChart     h2hScoreChart
	deltaChart     h2hDeltaChart
	placementChart h2hPlacementChart

	detailTabs    [h2hDetailCount]widget.Clickable
	activeDetail  int
	breakdownView h2hBreakdownView
	courseRows    []racesim.H2HCourseSummary
	courseTable   tableView
	skillRows     []racesim.H2HSkillComparison
	skillTable    tableView
	buildList     widget.List

	// Callback when user loads a veterans file from this page
	onVeteransLoaded func(*veteran.VeteranSlice)
}

// newHeadToHeadPage creates the head-to-head page with initial veterans and TT summary
func newHeadToHeadPage(
	dataStore *data.DataStore,
	engines *engineHolder,
	resultsDir string,
	vets *veteran.VeteranSlice,
	summary races.TTUmaSummary,
	onVeteransLoaded func(*veteran.VeteranSlice),
) *headToHeadPage {
	p := &headToHeadPage{
		dataStore:        dataStore,
		engines:          engines,
		resultsDir:       resultsDir,
		vets:             vets,
		ttSummary:        summary,
		panel:            panel{title: h2hPanelTitle},
		category:         races.Mile,
		moodMode:         racesim.H2HMoodRandom,
		opponentMode:     h2hOpponentsRecent,
		pickerSlot:       h2hSlotA,
		includeRetiredTT: true,
		vetLoads:         make(chan veteranLoad, 1),
		results:          make(chan h2hRunResult, 1),
		pickerTable:      newTableView(rosterTableHeaders, rosterTableStyles, rosterRowHeight, true),
		courseTable:      newTableView(h2hCourseHeaders, h2hCourseStyles, h2hTableRowHeight, false),
		skillTable:       newTableView(h2hSkillHeaders, h2hSkillStyles, h2hTableRowHeight, false),
		buildList:        widget.List{List: layout.List{Axis: layout.Vertical}},
		onVeteransLoaded: onVeteransLoaded,
	}
	initRosterFilter(&p.filter)
	p.pickerTable.sortColumn = rosterColTT
	p.pickerTable.sortState = races.Descending
	p.courseTable.sortColumn = courseColDist
	p.courseTable.sortState = races.Ascending
	p.skillTable.sortColumn = h2hSkillColDelta
	p.skillTable.sortState = races.Descending
	p.rebuildRoster()
	return p
}

// applyVeterans updates the veteran roster when a new veterans.json is loaded
func (p *headToHeadPage) applyVeterans(vets *veteran.VeteranSlice) {
	p.vets = vets
	p.rebuildRoster()
}

// applyTTSummary updates TT membership and real history when TT results reload
func (p *headToHeadPage) applyTTSummary(summary races.TTUmaSummary) {
	p.ttSummary = summary
	p.rebuildRoster()
}

// rebuildRoster reconstructs the merged roster while preserving selected contestants by ID
func (p *headToHeadPage) rebuildRoster() {
	var idA, idB int
	if p.slots[h2hSlotA].entry != nil {
		idA = p.slots[h2hSlotA].entry.id
	}
	if p.slots[h2hSlotB].entry != nil {
		idB = p.slots[h2hSlotB].entry.id
	}
	p.roster = buildVeteranRoster(p.dataStore, p.vets, p.ttSummary)
	p.slots[h2hSlotA].entry = p.findByID(idA)
	p.slots[h2hSlotB].entry = p.findByID(idB)
	p.pickerTable.widths = nil
	p.refreshPicker()
}

// findByID returns a pointer into p.roster for trainedCharaId, or nil
func (p *headToHeadPage) findByID(id int) *rosterEntry {
	if id == 0 {
		return nil
	}
	for i := range p.roster {
		if p.roster[i].id == id {
			return &p.roster[i]
		}
	}
	return nil
}

// openWithSelection sets Uma A (and optionally Uma B) from TT Chart or Veteran List, defaults the
// surface category to Uma A's original category, and opens the picker for B if B is unset.
func (p *headToHeadPage) openWithSelection(idA, idB int) {
	if entryA := p.findByID(idA); entryA != nil {
		p.assignSlot(h2hSlotA, entryA)
	}
	if idB != 0 {
		if entryB := p.findByID(idB); entryB != nil {
			p.assignSlot(h2hSlotB, entryB)
		}
	} else if p.slots[h2hSlotB].entry != nil && p.slots[h2hSlotA].entry != nil &&
		p.slots[h2hSlotB].entry.id == p.slots[h2hSlotA].entry.id {
		p.slots[h2hSlotB].entry = nil
	}
	switch {
	case p.slots[h2hSlotA].entry == nil:
		p.pickerSlot = h2hSlotA
	case p.slots[h2hSlotB].entry == nil:
		p.pickerSlot = h2hSlotB
	default:
		p.pickerSlot = -1
	}
	p.syncPickerHighlights()
}

// assignSlot places entry into slot A or B, sets default style, and defaults category when setting A
func (p *headToHeadPage) assignSlot(slot int, entry *rosterEntry) {
	p.slots[slot].entry = entry
	p.slots[slot].styleOverride = races.RunStyle(entry.contestant.RunningStyle)
	if slot == h2hSlotA && entry.defaultCategory != races.NoneDistance {
		p.category = entry.defaultCategory
	}
	p.stale = p.hasReport
	p.errText = ""
}

// refreshPicker filters and sorts the picker table rows
func (p *headToHeadPage) refreshPicker() {
	p.pickerShown = p.pickerShown[:0]
	for i := range p.roster {
		if p.filter.matches(&p.roster[i], p.includeRetiredTT) {
			p.pickerShown = append(p.pickerShown, i)
		}
	}
	sortRosterIndices(p.roster, p.pickerShown, p.pickerTable.sortColumn, p.pickerTable.sortState)
	p.pickerTable.setColumns(buildRosterColumns(p.roster, p.pickerShown))
	p.syncPickerHighlights()
}

// syncPickerHighlights marks Slot A (orange) and Slot B (blue) rows in the picker table
func (p *headToHeadPage) syncPickerHighlights() {
	p.pickerTable.selectedRow = -1
	p.pickerTable.comparedRow = -1
	var idA, idB int
	if p.slots[h2hSlotA].entry != nil {
		idA = p.slots[h2hSlotA].entry.id
	}
	if p.slots[h2hSlotB].entry != nil {
		idB = p.slots[h2hSlotB].entry.id
	}
	for row, idx := range p.pickerShown {
		id := p.roster[idx].id
		if idA != 0 && id == idA {
			p.pickerTable.selectedRow = row
		}
		if idB != 0 && id == idB {
			p.pickerTable.comparedRow = row
		}
	}
}

// update handles clicks, filters, simulation start/stop and background results
func (p *headToHeadPage) update(gtx layout.Context, picker *explorer.Explorer, invalidate func()) {
	if !p.running {
		for slot := range h2hSlotCount {
			if p.slots[slot].pickButton.Clicked(gtx) {
				if p.pickerSlot == slot && p.slots[h2hSlotA].entry != nil && p.slots[h2hSlotB].entry != nil {
					p.pickerSlot = -1
				} else {
					p.pickerSlot = slot
				}
			}
			for style := range races.RunStyleIter() {
				if p.slots[slot].styleButtons[style].Clicked(gtx) && p.slots[slot].entry != nil {
					if p.slots[slot].styleOverride != style {
						p.slots[slot].styleOverride = style
						p.stale = p.hasReport
					}
				}
			}
		}
		if p.swapButton.Clicked(gtx) && (p.slots[h2hSlotA].entry != nil || p.slots[h2hSlotB].entry != nil) {
			p.slots[h2hSlotA].entry, p.slots[h2hSlotB].entry = p.slots[h2hSlotB].entry, p.slots[h2hSlotA].entry
			p.slots[h2hSlotA].styleOverride, p.slots[h2hSlotB].styleOverride = p.slots[h2hSlotB].styleOverride, p.slots[h2hSlotA].styleOverride
			p.stale = p.hasReport
			p.syncPickerHighlights()
		}
		for dist := range races.DistanceTypeIter() {
			if p.categoryButtons[dist].Clicked(gtx) && p.category != dist {
				p.category = dist
				p.stale = p.hasReport
			}
		}
		for i, opt := range h2hMoodOptions {
			if p.moodButtons[i].Clicked(gtx) && p.moodMode != opt.mode {
				p.moodMode = opt.mode
				p.stale = p.hasReport
			}
		}
		for mode := range h2hOpponentsCount {
			if p.opponentButtons[mode].Clicked(gtx) && p.opponentMode != mode {
				p.opponentMode = mode
				p.stale = p.hasReport
			}
		}
		if p.loadButton.Clicked(gtx) && !p.choosing {
			p.choosing = true
			go p.chooseVeteransFile(picker, invalidate)
		}
	}

	if p.runButton.Clicked(gtx) {
		if p.running {
			p.stop.Store(true)
		} else if p.slots[h2hSlotA].entry != nil && p.slots[h2hSlotB].entry != nil {
			p.pickerSlot = -1
			p.startSimulation(invalidate)
		}
	}

	if p.pickerSlot >= 0 {
		if p.closePickerButton.Clicked(gtx) && p.slots[h2hSlotA].entry != nil && p.slots[h2hSlotB].entry != nil {
			p.pickerSlot = -1
		}
		if p.retiredToggle.Clicked(gtx) {
			p.includeRetiredTT = !p.includeRetiredTT
			p.refreshPicker()
			p.pickerTable.scrollToTop()
		}
		if p.filter.update(gtx) {
			p.refreshPicker()
			p.pickerTable.scrollToTop()
		}
		sortCol, row, _ := p.pickerTable.update(gtx)
		if sortCol >= 0 {
			if p.pickerTable.sortColumn == sortCol {
				if p.pickerTable.sortState == races.Descending {
					p.pickerTable.sortState = races.Ascending
				} else {
					p.pickerTable.sortState = races.Descending
				}
			} else {
				p.pickerTable.sortColumn = sortCol
				if sortCol == rosterColName || sortCol == rosterColCat || sortCol == rosterColStyle {
					p.pickerTable.sortState = races.Ascending
				} else {
					p.pickerTable.sortState = races.Descending
				}
			}
			p.refreshPicker()
		}
		if row >= 0 && row < len(p.pickerShown) && !p.running {
			chosen := &p.roster[p.pickerShown[row]]
			p.assignSlot(p.pickerSlot, chosen)
			if p.pickerSlot == h2hSlotA && p.slots[h2hSlotB].entry == nil {
				p.pickerSlot = h2hSlotB
			} else if p.pickerSlot == h2hSlotB && p.slots[h2hSlotA].entry == nil {
				p.pickerSlot = h2hSlotA
			} else {
				p.pickerSlot = -1
			}
			p.syncPickerHighlights()
		}
	} else {
		for tab := range h2hChartCount {
			if p.chartTabs[tab].Clicked(gtx) {
				p.activeChart = tab
			}
		}
		for tab := range h2hDetailCount {
			if p.detailTabs[tab].Clicked(gtx) {
				p.activeDetail = tab
			}
		}
		if p.hasReport {
			if p.activeDetail == h2hDetailCourses {
				if col, _, _ := p.courseTable.update(gtx); col >= 0 {
					p.sortCourses(col)
				}
			}
			if p.activeDetail == h2hDetailSkills {
				if col, _, _ := p.skillTable.update(gtx); col >= 0 {
					p.sortSkills(col)
				}
			}
		}
	}

	select {
	case load := <-p.vetLoads:
		p.choosing = false
		switch {
		case errors.Is(load.err, explorer.ErrUserDecline):
		case load.err != nil:
			p.errText = load.err.Error()
		default:
			p.errText = ""
			p.applyVeterans(load.vets)
			if p.onVeteransLoaded != nil {
				p.onVeteransLoaded(load.vets)
			}
		}
	default:
	}

	select {
	case res := <-p.results:
		p.running = false
		switch {
		case errors.Is(res.err, racesim.ErrH2HStopped):
			p.errText = ""
		case res.err != nil:
			log.Printf("h2h simulation: %v", res.err)
			p.errText = res.err.Error()
		default:
			p.errText = ""
			p.applyReport(res.report)
		}
	default:
	}
}

// chooseVeteransFile opens a file picker for veterans.json outside the window goroutine
func (p *headToHeadPage) chooseVeteransFile(picker *explorer.Explorer, invalidate func()) {
	defer invalidate()
	file, err := picker.ChooseFile(".json")
	if err != nil {
		p.vetLoads <- veteranLoad{err: err}
		return
	}
	defer file.Close()
	vets, err := veteran.Decode(file)
	if err != nil {
		p.vetLoads <- veteranLoad{err: fmt.Errorf("load veterans: %w", err)}
		return
	}
	p.vetLoads <- veteranLoad{vets: vets}
}

// startSimulation launches a 10,000-trial paired H2H run outside the window goroutine
func (p *headToHeadPage) startSimulation(invalidate func()) {
	files := racesim.Locate()
	if len(files.Missing()) > 0 {
		p.errText = missingEngineText
		return
	}
	courses := p.poolCourses(p.category)
	if len(courses) == 0 {
		p.errText = fmt.Sprintf("no team trial courses found for %s", p.category)
		return
	}
	cA := p.slots[h2hSlotA].contestant()
	cB := p.slots[h2hSlotB].contestant()
	category := p.category
	moodMode := p.moodMode
	maxRounds := h2hRecentRoundCount
	if p.opponentMode == h2hOpponentsLatest {
		maxRounds = 1
	}

	p.reportNameA = cA.Name
	p.reportNameB = cB.Name
	p.reportCategory = category
	p.reportMoodMode = moodMode
	p.errText = ""
	p.running = true
	p.stop = &atomic.Bool{}
	stop := p.stop

	go func() {
		defer invalidate()
		roundsByCat, err := racesim.ReadRecentTeamRounds(p.resultsDir, maxRounds)
		if err != nil {
			p.results <- h2hRunResult{err: err}
			return
		}
		rounds := roundsByCat[int(category)]
		if len(rounds) == 0 {
			p.results <- h2hRunResult{err: fmt.Errorf("no saved team trial rounds found for %s", category)}
			return
		}
		engine, err := p.engines.open(files)
		if err != nil {
			p.results <- h2hRunResult{err: err}
			return
		}
		cfg := racesim.H2HConfig{
			Engine:      engine,
			ContestantA: cA,
			ContestantB: cB,
			Category:    category,
			Trials:      racesim.DefaultH2HTrials,
			MoodMode:    moodMode,
			Rounds:      rounds,
			Courses:     courses,
			Conditions:  p.dataStore.RaceConditions(),
			ScoreRules:  p.dataStore.ScoreRules(),
			TrackName:   shortTrackName(p.dataStore),
			SkillName:   p.dataStore.SkillName,
			SkillRarity: p.dataStore.SkillRarity,
			Seed:        time.Now().UnixNano(),
		}
		report, err := racesim.RunH2H(&cfg, stop)
		p.results <- h2hRunResult{report: report, err: err}
	}()
}

// poolCourses returns the Team Trial courses matching category
func (p *headToHeadPage) poolCourses(category races.DistanceType) []db.TeamTrialRace {
	var courses []db.TeamTrialRace
	for _, course := range p.dataStore.TeamTrialPool() {
		if races.TeamTrialCategory(course.Distance, course.Ground) == category {
			courses = append(courses, course)
		}
	}
	return courses
}

// applyReport installs a completed H2HReport and rebuilds charts and tables
func (p *headToHeadPage) applyReport(report racesim.H2HReport) {
	p.report = report
	p.hasReport = true
	p.stale = false
	p.scoreChart = newH2HScoreChart(report.ScoresA, report.ScoresB, report.StatsA.Mean, report.StatsB.Mean, p.reportNameA, p.reportNameB)
	p.deltaChart = newH2HDeltaChart(report.Deltas, report.Delta.Mean, p.reportNameA, p.reportNameB)
	p.placementChart = newH2HPlacementChart(report.StatsA.PlaceCounts, report.StatsB.PlaceCounts, report.TotalTrials, p.reportNameA, p.reportNameB)
	p.breakdownView = newH2HBreakdownView(report.StatsA, report.StatsB)

	p.courseRows = slices.Clone(report.Courses)
	p.courseTable.widths = nil
	p.refreshCourseCells()
	p.courseTable.scrollToTop()

	p.skillRows = slices.Clone(report.Skills)
	p.skillTable.widths = nil
	p.refreshSkillCells()
	p.skillTable.scrollToTop()
}

// sortCourses toggles sorting on the per-course table
func (p *headToHeadPage) sortCourses(col int) {
	if p.courseTable.sortColumn == col {
		if p.courseTable.sortState == races.Descending {
			p.courseTable.sortState = races.Ascending
		} else {
			p.courseTable.sortState = races.Descending
		}
	} else {
		p.courseTable.sortColumn = col
		if col == courseColName || col == courseColDist {
			p.courseTable.sortState = races.Ascending
		} else {
			p.courseTable.sortState = races.Descending
		}
	}
	p.refreshCourseCells()
}

// refreshCourseCells orders courseRows and fills courseTable cells
func (p *headToHeadPage) refreshCourseCells() {
	col := p.courseTable.sortColumn
	sign := 1
	if p.courseTable.sortState == races.Descending {
		sign = -1
	}
	slices.SortStableFunc(p.courseRows, func(a, b racesim.H2HCourseSummary) int {
		var order int
		switch col {
		case courseColName:
			order = cmp.Compare(a.Name, b.Name)
		case courseColDist:
			order = cmp.Compare(a.Distance, b.Distance)
		case courseColTrials:
			order = cmp.Compare(a.Trials, b.Trials)
		case courseColMeanA:
			order = cmp.Compare(a.MeanA, b.MeanA)
		case courseColMeanB:
			order = cmp.Compare(a.MeanB, b.MeanB)
		case courseColDelta:
			order = cmp.Compare(a.Delta, b.Delta)
		case courseColAAhead:
			order = cmp.Compare(a.AAheadRate, b.AAheadRate)
		case courseColWinA:
			order = cmp.Compare(a.WinRateA, b.WinRateA)
		case courseColWinB:
			order = cmp.Compare(a.WinRateB, b.WinRateB)
		case courseColSpurtA:
			order = cmp.Compare(a.SpurtRateA, b.SpurtRateA)
		case courseColSpurtB:
			order = cmp.Compare(a.SpurtRateB, b.SpurtRateB)
		case courseColHPOutA:
			order = cmp.Compare(a.HPOutRateA, b.HPOutRateA)
		case courseColHPOutB:
			order = cmp.Compare(a.HPOutRateB, b.HPOutRateB)
		}
		return cmp.Or(sign*order, cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.Name, b.Name))
	})
	cols := make([][]string, courseColCount)
	n := len(p.courseRows)
	for c := range cols {
		cols[c] = make([]string, n)
	}
	for i := range p.courseRows {
		r := &p.courseRows[i]
		cols[courseColName][i] = r.Name
		cols[courseColDist][i] = fmt.Sprintf("%dm", r.Distance)
		cols[courseColTrials][i] = strconv.Itoa(r.Trials)
		cols[courseColMeanA][i] = groupedDigits(int(math.Round(r.MeanA)))
		cols[courseColMeanB][i] = groupedDigits(int(math.Round(r.MeanB)))
		cols[courseColDelta][i] = formatSignedInt(int(math.Round(r.Delta)))
		cols[courseColAAhead][i] = fmt.Sprintf("%.1f%%", r.AAheadRate*100)
		cols[courseColWinA][i] = fmt.Sprintf("%.1f%%", r.WinRateA*100)
		cols[courseColWinB][i] = fmt.Sprintf("%.1f%%", r.WinRateB*100)
		cols[courseColSpurtA][i] = fmt.Sprintf("%.1f%%", r.SpurtRateA*100)
		cols[courseColSpurtB][i] = fmt.Sprintf("%.1f%%", r.SpurtRateB*100)
		cols[courseColHPOutA][i] = fmt.Sprintf("%.1f%%", r.HPOutRateA*100)
		cols[courseColHPOutB][i] = fmt.Sprintf("%.1f%%", r.HPOutRateB*100)
	}
	p.courseTable.setColumns(cols)
}

// sortSkills toggles sorting on the skill comparison table
func (p *headToHeadPage) sortSkills(col int) {
	if p.skillTable.sortColumn == col {
		if p.skillTable.sortState == races.Descending {
			p.skillTable.sortState = races.Ascending
		} else {
			p.skillTable.sortState = races.Descending
		}
	} else {
		p.skillTable.sortColumn = col
		if col == h2hSkillColName {
			p.skillTable.sortState = races.Ascending
		} else {
			p.skillTable.sortState = races.Descending
		}
	}
	p.refreshSkillCells()
}

// refreshSkillCells orders skillRows and fills skillTable cells
func (p *headToHeadPage) refreshSkillCells() {
	col := p.skillTable.sortColumn
	sign := 1
	if p.skillTable.sortState == races.Descending {
		sign = -1
	}
	slices.SortStableFunc(p.skillRows, func(a, b racesim.H2HSkillComparison) int {
		var order int
		switch col {
		case h2hSkillColName:
			order = cmp.Compare(a.Name, b.Name)
		case h2hSkillColRarity:
			order = cmp.Compare(a.Rarity, b.Rarity)
		case h2hSkillColOwner:
			order = cmp.Compare(skillOwnerOrder(a), skillOwnerOrder(b))
		case h2hSkillColProcA:
			order = cmp.Compare(a.ProcRateA, b.ProcRateA)
		case h2hSkillColProcB:
			order = cmp.Compare(a.ProcRateB, b.ProcRateB)
		case h2hSkillColPtsA:
			order = cmp.Compare(a.AvgPointsA, b.AvgPointsA)
		case h2hSkillColPtsB:
			order = cmp.Compare(a.AvgPointsB, b.AvgPointsB)
		case h2hSkillColDelta:
			order = cmp.Compare(math.Abs(a.DeltaPoints), math.Abs(b.DeltaPoints))
		}
		return cmp.Or(sign*order, cmp.Compare(math.Abs(b.DeltaPoints), math.Abs(a.DeltaPoints)), cmp.Compare(a.Name, b.Name))
	})
	cols := make([][]string, h2hSkillColCount)
	n := len(p.skillRows)
	for c := range cols {
		cols[c] = make([]string, n)
	}
	for i := range p.skillRows {
		s := &p.skillRows[i]
		cols[h2hSkillColName][i] = s.Name
		cols[h2hSkillColRarity][i] = skillRarityLabel(s.Rarity)
		cols[h2hSkillColOwner][i] = skillOwnerLabel(s.OwnedA, s.OwnedB)
		if s.OwnedA || s.ProcRateA > 0 {
			cols[h2hSkillColProcA][i] = fmt.Sprintf("%.1f%%", s.ProcRateA*100)
			cols[h2hSkillColPtsA][i] = fmt.Sprintf("%.0f", s.AvgPointsA)
		} else {
			cols[h2hSkillColProcA][i] = "-"
			cols[h2hSkillColPtsA][i] = "-"
		}
		if s.OwnedB || s.ProcRateB > 0 {
			cols[h2hSkillColProcB][i] = fmt.Sprintf("%.1f%%", s.ProcRateB*100)
			cols[h2hSkillColPtsB][i] = fmt.Sprintf("%.0f", s.AvgPointsB)
		} else {
			cols[h2hSkillColProcB][i] = "-"
			cols[h2hSkillColPtsB][i] = "-"
		}
		cols[h2hSkillColDelta][i] = formatSignedInt(int(math.Round(s.DeltaPoints)))
	}
	p.skillTable.setColumns(cols)
}

func skillOwnerOrder(s racesim.H2HSkillComparison) int {
	switch {
	case s.OwnedA && s.OwnedB:
		return 0
	case s.OwnedA:
		return 1
	default:
		return 2
	}
}

func skillOwnerLabel(a, b bool) string {
	switch {
	case a && b:
		return "Both"
	case a:
		return "A"
	case b:
		return "B"
	default:
		return "-"
	}
}

func skillRarityLabel(rarity int) string {
	switch {
	case rarity == 1:
		return "White"
	case rarity == 2:
		return "Gold"
	case rarity == 6:
		return "Evolved"
	case rarity >= 3 && rarity <= 5:
		return "Unique"
	default:
		return "-"
	}
}

// detailText formats the panel header right-hand summary text
func (p *headToHeadPage) detailText() string {
	if !p.hasReport {
		return ""
	}
	device := "CPU"
	if p.report.UsedGPU {
		device = "GPU"
	}
	suffix := ""
	if p.stale {
		suffix = " · settings changed"
	}
	return fmt.Sprintf("%s · %s paired trials (%s races · %s · %.2fs)%s",
		p.reportCategory,
		groupedDigits(p.report.TotalTrials),
		groupedDigits(p.report.RacesSimulated),
		device,
		p.report.Elapsed.Seconds(),
		suffix,
	)
}

// layout draws the matchup bar, simulation controls, and either the veteran picker or dashboard
func (p *headToHeadPage) layout(
	gtx layout.Context,
	theme *material.Theme,
	picker *explorer.Explorer,
	invalidate func(),
) layout.Dimensions {
	p.update(gtx, picker, invalidate)
	return p.panel.layout(gtx, theme, true, p.detailText(), func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return p.layoutMatchupBar(gtx, theme)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return p.layoutControlBar(gtx, theme)
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				if p.pickerSlot >= 0 {
					return p.layoutPicker(gtx, theme)
				}
				return p.layoutDashboard(gtx, theme)
			}),
		)
	})
}

// layoutMatchupBar draws Contestant A card, Swap button, and Contestant B card side-by-side
func (p *headToHeadPage) layoutMatchupBar(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layoutPageToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return p.layoutSlotCard(gtx, theme, h2hSlotA)
			}),
			layout.Rigid(layout.Spacer{Width: gutterWidth}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				return layoutPill(gtx, theme, &p.swapButton, "⇄", highlightColors{})
			}),
			layout.Rigid(layout.Spacer{Width: gutterWidth}.Layout),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return p.layoutSlotCard(gtx, theme, h2hSlotB)
			}),
		)
	})
}

// layoutSlotCard renders one contestant header strip with inline style override and Change button
func (p *headToHeadPage) layoutSlotCard(gtx layout.Context, theme *material.Theme, slot int) layout.Dimensions {
	s := &p.slots[slot]
	accent := h2hSlotAccents[slot]
	tag := "A"
	if slot == h2hSlotB {
		tag = "B"
	}
	activePick := p.pickerSlot == slot
	bg := colorStripe
	border := colorBorder
	if activePick {
		bg = h2hSlotHighlights[slot].fill
		border = accent
	}

	macro := op.Record(gtx.Ops)
	dims := layout.Inset{
		Top:    h2hSlotPaddingY,
		Bottom: h2hSlotPaddingY,
		Left:   h2hSlotPaddingX,
		Right:  h2hSlotPaddingX,
	}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						lbl := textLabel(theme, smallTextSize, tag, colorTextBright)
						lbl.Font.Weight = font.ExtraBold
						pad := image.Pt(gtx.Dp(unit.Dp(6)), gtx.Dp(unit.Dp(1)))
						m := op.Record(gtx.Ops)
						o := op.Offset(pad).Push(gtx.Ops)
						d := lbl.Layout(gtx)
						o.Pop()
						c := m.Stop()
						box := image.Rectangle{Max: d.Size.Add(pad.Mul(2))}
						paint.FillShape(gtx.Ops, accent, clip.UniformRRect(box, gtx.Dp(controlRadius)).Op(gtx.Ops))
						c.Add(gtx.Ops)
						return layout.Dimensions{Size: box.Max}
					}),
					layout.Rigid(layout.Spacer{Width: toolbarLabelGap}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						if s.entry == nil {
							return textLabel(theme, textSize, fmt.Sprintf("Select Uma %s from veteran list", tag), colorTextMuted).Layout(gtx)
						}
						name := textLabel(theme, textSize, s.entry.name, colorTextBright)
						name.Font.Weight = font.SemiBold
						return name.Layout(gtx)
					}),
					layout.Rigid(layout.Spacer{Width: filterGap}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if p.running {
							gtx = gtx.Disabled()
						}
						btnText := "Change"
						if s.entry == nil {
							btnText = "Pick"
						} else if activePick && p.slots[h2hSlotA].entry != nil && p.slots[h2hSlotB].entry != nil {
							btnText = "Done"
						}
						var hl highlightColors
						if activePick {
							hl = h2hSlotHighlights[slot]
						}
						return layoutPill(gtx, theme, &s.pickButton, btnText, hl)
					}),
				)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if s.entry == nil {
					return layout.Dimensions{}
				}
				return layout.Inset{Top: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					c := s.contestant()
					ttBadge := ""
					if s.entry.ttStatus == ttStatusFielded {
						ttBadge = fmt.Sprintf("TT %s · ", s.entry.inTTCategory)
					} else if s.entry.ttStatus == ttStatusHistory {
						ttBadge = fmt.Sprintf("Hist %s · ", s.entry.inTTCategory)
					}
					meta := fmt.Sprintf("#%d · %s%s · %d/%d/%d/%d/%d",
						s.entry.id, ttBadge, categoryAptitudeText(&c, p.category),
						c.Speed, c.Stamina, c.Power, c.Guts, c.Wit,
					)
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1, textLabel(theme, captionTextSize, meta, colorTextMuted).Layout),
						layout.Rigid(layout.Spacer{Width: filterGap}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							if p.running {
								gtx = gtx.Disabled()
							}
							return p.layoutMiniStylePills(gtx, theme, slot)
						}),
					)
				})
			}),
		)
	})
	call := macro.Stop()

	bounds := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, dims.Size.Y)}
	radius := gtx.Dp(controlRadius)
	paint.FillShape(gtx.Ops, bg, clip.UniformRRect(bounds, radius).Op(gtx.Ops))
	barW := gtx.Dp(h2hCardBorderWidth)
	fillRect(gtx, accent, image.Rect(0, 0, barW, bounds.Max.Y))
	strokeRRect(gtx, border, bounds, radius)
	call.Add(gtx.Ops)
	return layout.Dimensions{Size: bounds.Max}
}

// layoutMiniStylePills draws compact Front/Pace/Late/End override toggles inside a slot card
func (p *headToHeadPage) layoutMiniStylePills(gtx layout.Context, theme *material.Theme, slot int) layout.Dimensions {
	s := &p.slots[slot]
	gap := gtx.Dp(unit.Dp(3))
	pad := image.Pt(gtx.Dp(h2hMiniPillPaddingX), gtx.Dp(h2hMiniPillPaddingY))
	hl := h2hSlotHighlights[slot]
	var size image.Point
	for style := range races.RunStyleIter() {
		btn := &s.styleButtons[style]
		active := s.styleOverride == style
		offset := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		dims := btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			c := colorTextFaint
			if active || btn.Hovered() {
				c = colorText
			}
			gtx.Constraints.Min = image.Point{}
			m := op.Record(gtx.Ops)
			o := op.Offset(pad).Push(gtx.Ops)
			d := textLabel(theme, captionTextSize, style.String(), c).Layout(gtx)
			o.Pop()
			call := m.Stop()
			b := image.Rectangle{Max: d.Size.Add(pad.Mul(2))}
			r := b.Dy() / 2
			border := colorBorder
			if active {
				paint.FillShape(gtx.Ops, hl.fill, clip.UniformRRect(b, r).Op(gtx.Ops))
				border = hl.accent
			} else if btn.Hovered() {
				paint.FillShape(gtx.Ops, colorHover, clip.UniformRRect(b, r).Op(gtx.Ops))
			}
			strokeRRect(gtx, border, b, r)
			call.Add(gtx.Ops)
			return layout.Dimensions{Size: b.Max}
		})
		offset.Pop()
		size.X += dims.Size.X + gap
		size.Y = max(size.Y, dims.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

// layoutControlBar draws Surface pills, Mood pills, Opponent pool toggle, Run/Stop button and status
func (p *headToHeadPage) layoutControlBar(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
		gap := layout.Rigid(layout.Spacer{Width: filterGroupGap}.Layout)
		smallGap := layout.Rigid(layout.Spacer{Width: toolbarLabelGap}.Layout)
		children := make([]layout.FlexChild, 0, 20)

		// Surface / Category selector
		children = append(children,
			layout.Rigid(layoutSectionLabel(theme, "Surface")),
			smallGap,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				return p.layoutCategoryPills(gtx, theme)
			}),
			gap,
			layout.Rigid(layoutSectionLabel(theme, "Mood")),
			smallGap,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				return p.layoutMoodPills(gtx, theme)
			}),
			gap,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if p.running {
					gtx = gtx.Disabled()
				}
				return p.layoutOpponentPills(gtx, theme)
			}),
			gap,
		)

		runLabel := h2hRunButtonText
		if p.running {
			runLabel = stopAnalysisText
		}
		ready := p.running || (p.slots[h2hSlotA].entry != nil && p.slots[h2hSlotB].entry != nil)
		children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layoutActionButton(gtx, theme, &p.runButton, runLabel, !ready)
		}))

		if p.running {
			children = append(children, smallGap, layout.Rigid(layoutAnalysisIndicator))
		}
		if p.vets == nil || p.vets.Len() == 0 {
			children = append(children, smallGap, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layoutActionButton(gtx, theme, &p.loadButton, loadButtonText, p.choosing || p.running)
			}))
		}

		status := p.errText
		statusColor := colorError
		if status == "" && p.running {
			status = fmt.Sprintf("Simulating 10,000 paired %s trials…", p.category)
			statusColor = colorTextMuted
		}
		children = append(children,
			smallGap,
			layout.Flexed(1, textLabel(theme, smallTextSize, status, statusColor).Layout),
		)
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx, children...)
	})
}

func (p *headToHeadPage) layoutCategoryPills(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	gap := gtx.Dp(filterGap)
	var size image.Point
	for dist := range races.DistanceTypeIter() {
		var hl highlightColors
		if dist == p.category {
			hl = selectionHighlight
		}
		offset := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		dims := layoutPill(gtx, theme, &p.categoryButtons[dist], dist.String(), hl)
		offset.Pop()
		size.X += dims.Size.X + gap
		size.Y = max(size.Y, dims.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

func (p *headToHeadPage) layoutMoodPills(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	gap := gtx.Dp(filterGap)
	var size image.Point
	for i, opt := range h2hMoodOptions {
		var hl highlightColors
		if p.moodMode == opt.mode {
			hl = selectionHighlight
		}
		offset := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		dims := layoutPill(gtx, theme, &p.moodButtons[i], opt.label, hl)
		offset.Pop()
		size.X += dims.Size.X + gap
		size.Y = max(size.Y, dims.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

func (p *headToHeadPage) layoutOpponentPills(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	gap := gtx.Dp(filterGap)
	var size image.Point
	for mode := range h2hOpponentsCount {
		var hl highlightColors
		if p.opponentMode == mode {
			hl = selectionHighlight
		}
		offset := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		dims := layoutPill(gtx, theme, &p.opponentButtons[mode], h2hOpponentLabels[mode], hl)
		offset.Pop()
		size.X += dims.Size.X + gap
		size.Y = max(size.Y, dims.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

// layoutPicker renders the full filterable veteran selection table for pickerSlot
func (p *headToHeadPage) layoutPicker(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	slotName := "Uma A"
	accent := colorAccent
	if p.pickerSlot == h2hSlotB {
		slotName = "Uma B"
		accent = colorCompare
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
				gap := layout.Rigid(layout.Spacer{Width: filterGroupGap}.Layout)
				smallGap := layout.Rigid(layout.Spacer{Width: toolbarLabelGap}.Layout)
				children := []layout.FlexChild{
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						lbl := textLabel(theme, smallTextSize, "Selecting "+slotName, accent)
						lbl.Font.Weight = font.SemiBold
						return lbl.Layout(gtx)
					}),
					gap,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return p.filter.layoutSearchBox(gtx, theme, "Search name or ID…")
					}),
					gap,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return p.filter.layoutTTFilterPills(gtx, theme)
					}),
					gap,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						var hl highlightColors
						if p.includeRetiredTT {
							hl = selectionHighlight
						}
						return layoutPill(gtx, theme, &p.retiredToggle, "+Retired TT", hl)
					}),
				}
				if p.slots[h2hSlotA].entry != nil && p.slots[h2hSlotB].entry != nil {
					children = append(children, smallGap, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutPill(gtx, theme, &p.closePickerButton, "Back to Results", highlightColors{})
					}))
				}
				children = append(children, layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					lbl := textLabel(theme, smallTextSize, fmt.Sprintf("%d shown", len(p.pickerShown)), colorTextMuted)
					lbl.Alignment = text.End
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return lbl.Layout(gtx)
				}))
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx, children...)
			})
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
				gap := layout.Rigid(layout.Spacer{Width: filterGroupGap}.Layout)
				smallGap := layout.Rigid(layout.Spacer{Width: toolbarLabelGap}.Layout)
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(layoutSectionLabel(theme, "Category")),
					smallGap,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return p.filter.distance.layout(gtx, theme)
					}),
					gap,
					layout.Rigid(layoutSectionLabel(theme, "Style")),
					smallGap,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return p.filter.layoutStyleFilterPills(gtx, theme)
					}),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						lbl := textLabel(theme, captionTextSize, "Click any row to assign "+slotName, colorTextFaint)
						lbl.Alignment = text.End
						gtx.Constraints.Min.X = gtx.Constraints.Max.X
						return lbl.Layout(gtx)
					}),
				)
			})
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			if len(p.roster) == 0 {
				return layoutCenteredText(gtx, theme, emptyListText, colorTextMuted)
			}
			if len(p.pickerShown) == 0 {
				return layoutCenteredText(gtx, theme, emptyFilterText, colorTextMuted)
			}
			return p.pickerTable.layout(gtx, theme)
		}),
	)
}

// layoutDashboard renders the top KPI verdict strip and the 50/50 split charts & breakdown panels
func (p *headToHeadPage) layoutDashboard(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	if !p.hasReport {
		return p.layoutPreRunView(gtx, theme)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return p.layoutVerdictStrip(gtx, theme)
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			return layout.UniformInset(gutterWidth).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{}.Layout(gtx,
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return p.layoutChartPane(gtx, theme)
					}),
					layout.Rigid(layout.Spacer{Width: gutterWidth}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return p.layoutDetailPane(gtx, theme)
					}),
				)
			})
		}),
	)
}

// layoutPreRunView shows a clean side-by-side build summary before the first simulation runs
func (p *headToHeadPage) layoutPreRunView(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	if p.slots[h2hSlotA].entry == nil || p.slots[h2hSlotB].entry == nil {
		return layoutCenteredText(gtx, theme, "Select Uma A and Uma B to run a 10,000-trial head-to-head comparison", colorTextMuted)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
				msg := fmt.Sprintf("Ready to simulate 10,000 paired %s trials (%s mood). Click %q to start.",
					p.category, moodModeLabel(p.moodMode), h2hRunButtonText)
				return textLabel(theme, smallTextSize, msg, colorTextMuted).Layout(gtx)
			})
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			return layout.UniformInset(unit.Dp(12)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return p.layoutBuildAndMood(gtx, theme, false)
			})
		}),
	)
}

// layoutVerdictStrip draws the dense 3-column KPI header: Verdict + Win Bar | Score Stats | Race Stats
func (p *headToHeadPage) layoutVerdictStrip(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	r := &p.report
	sA, sB, d := &r.StatsA, &r.StatsB, &r.Delta
	inset := layout.Inset{
		Top:    h2hKpiStripPadding,
		Bottom: h2hKpiStripPadding,
		Left:   pageToolbarPaddingX,
		Right:  pageToolbarPaddingX,
	}
	dims := inset.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Alignment: layout.Start}.Layout(gtx,
			// Column 1: Verdict + Confidence + Split bar
			layout.Flexed(1.15, func(gtx layout.Context) layout.Dimensions {
				return p.layoutVerdictBlock(gtx, theme)
			}),
			layout.Rigid(layout.Spacer{Width: h2hSplitColGap}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layoutVerticalDivider(gtx, gtx.Dp(unit.Dp(108)))
			}),
			layout.Rigid(layout.Spacer{Width: h2hSplitColGap}.Layout),
			// Column 2: Score quantiles & ceiling
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				rows := []kpiRow{
					{"Mean Raw TT", fmtScore(sA.Mean), fmtScore(sB.Mean), formatSignedInt(int(math.Round(d.Mean))), deltaColor(d.Mean, 1)},
					{"Median", groupedDigits(sA.Median), groupedDigits(sB.Median), formatSignedInt(sA.Median - sB.Median), deltaColor(float64(sA.Median-sB.Median), 1)},
					{"P90", groupedDigits(sA.P90), groupedDigits(sB.P90), formatSignedInt(sA.P90 - sB.P90), deltaColor(float64(sA.P90-sB.P90), 1)},
					{"P99 / Max", fmt.Sprintf("%s / %s", formatShortK(sA.P99), formatShortK(sA.Max)), fmt.Sprintf("%s / %s", formatShortK(sB.P99), formatShortK(sB.Max)), formatSignedInt(sA.P99 - sB.P99), deltaColor(float64(sA.P99-sB.P99), 1)},
					{"Best-of-5", fmtScore(sA.BestOf5Mean), fmtScore(sB.BestOf5Mean), formatSignedInt(int(math.Round(sA.BestOf5Mean - sB.BestOf5Mean))), deltaColor(sA.BestOf5Mean-sB.BestOf5Mean, 1)},
					{"Std Dev", fmtScore(sA.StdDev), fmtScore(sB.StdDev), formatSignedInt(int(math.Round(sA.StdDev - sB.StdDev))), colorTextMuted},
				}
				return layoutKpiTable(gtx, theme, rows)
			}),
			layout.Rigid(layout.Spacer{Width: h2hSplitColGap}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layoutVerticalDivider(gtx, gtx.Dp(unit.Dp(108)))
			}),
			layout.Rigid(layout.Spacer{Width: h2hSplitColGap}.Layout),
			// Column 3: Race execution metrics
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				rows := []kpiRow{
					{"1st Place", fmtPct(sA.WinRate), fmtPct(sB.WinRate), fmtSignedPct(sA.WinRate - sB.WinRate), deltaColor(sA.WinRate-sB.WinRate, 0.001)},
					{"Top 3", fmtPct(sA.Top3Rate), fmtPct(sB.Top3Rate), fmtSignedPct(sA.Top3Rate - sB.Top3Rate), deltaColor(sA.Top3Rate-sB.Top3Rate, 0.001)},
					{"Avg Finish", fmt.Sprintf("%.2f", sA.AvgPlace), fmt.Sprintf("%.2f", sB.AvgPlace), fmt.Sprintf("%+.2f", sA.AvgPlace-sB.AvgPlace), deltaColor(sB.AvgPlace-sA.AvgPlace, 0.02)},
					{"Full Spurt", fmtPct(sA.FullSpurtRate), fmtPct(sB.FullSpurtRate), fmtSignedPct(sA.FullSpurtRate - sB.FullSpurtRate), deltaColor(sA.FullSpurtRate-sB.FullSpurtRate, 0.002)},
					{"HP Out", fmtPct(sA.HPOutRate), fmtPct(sB.HPOutRate), fmtSignedPct(sA.HPOutRate - sB.HPOutRate), deltaColor(sB.HPOutRate-sA.HPOutRate, 0.002)},
					{"Rushed / Start", fmt.Sprintf("%.1f%% / %.1f%%", sA.RushedRate*100, sA.StrongStartRate*100), fmt.Sprintf("%.1f%% / %.1f%%", sB.RushedRate*100, sB.StrongStartRate*100), fmtSignedPct(sA.StrongStartRate - sB.StrongStartRate), colorTextMuted},
				}
				return layoutKpiTable(gtx, theme, rows)
			}),
		)
	})
	line := gtx.Dp(borderWidth)
	fillRect(gtx, colorBorder, image.Rect(0, dims.Size.Y-line, dims.Size.X, dims.Size.Y))
	return dims
}

// layoutVerdictBlock draws the winner headline, statistical significance, and A-vs-B split bar
func (p *headToHeadPage) layoutVerdictBlock(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	r := &p.report
	d := &r.Delta
	var headline string
	var headColor color.NRGBA
	switch {
	case d.Mean > 0.5:
		headline = fmt.Sprintf("Uma A leads by +%s pts", groupedDigits(int(math.Round(d.Mean))))
		headColor = colorAccentBright
		if !d.Significant {
			headColor = colorText
		}
	case d.Mean < -0.5:
		headline = fmt.Sprintf("Uma B leads by +%s pts", groupedDigits(int(math.Round(-d.Mean))))
		headColor = colorCompare
		if !d.Significant {
			headColor = colorText
		}
	default:
		headline = "Dead even (0 pts)"
		headColor = colorTextMuted
	}

	pText := fmt.Sprintf("p = %.4f", d.PValue)
	if d.PValue < 0.0001 {
		pText = "p < 0.0001"
	}
	sigTag := "significant"
	if !d.Significant {
		sigTag = "not significant"
	}
	statLine := fmt.Sprintf("95%% CI: %s ± %s · z = %+.1f · %s (%s)",
		formatSignedInt(int(math.Round(d.Mean))),
		groupedDigits(int(math.Round(d.CI95Half))),
		d.ZScore, pText, sigTag,
	)

	// Real TT history line if either contestant has recorded TT races
	realLine := ""
	eA, eB := p.slots[h2hSlotA].entry, p.slots[h2hSlotB].entry
	if (eA != nil && eA.realRaces > 0) || (eB != nil && eB.realRaces > 0) {
		aStr, bStr := "-", "-"
		if eA != nil && eA.realRaces > 0 {
			aStr = fmt.Sprintf("%s (%d)", groupedDigits(eA.realAvg), eA.realRaces)
		}
		if eB != nil && eB.realRaces > 0 {
			bStr = fmt.Sprintf("%s (%d)", groupedDigits(eB.realAvg), eB.realRaces)
		}
		realLine = fmt.Sprintf("Real TT Avg (w/ bonuses): A %s · B %s", aStr, bStr)
	}

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			lbl := textLabel(theme, unit.Sp(15), headline, headColor)
			lbl.Font.Weight = font.ExtraBold
			return lbl.Layout(gtx)
		}),
		layout.Rigid(layout.Spacer{Height: unit.Dp(3)}.Layout),
		layout.Rigid(textLabel(theme, captionTextSize, statLine, colorTextMuted).Layout),
		layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layoutH2HSplitBar(gtx, theme, r.AAheadRate, r.TieRate, r.BAheadRate)
		}),
		layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := textLabel(theme, captionTextSize, fmt.Sprintf("A Ahead %.1f%% (%s)", r.AAheadRate*100, groupedDigits(r.AAheadCount)), colorAccentBright)
					lbl.Font.Weight = font.SemiBold
					return lbl.Layout(gtx)
				}),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					tie := ""
					if r.TieCount > 0 {
						tie = fmt.Sprintf("Tie %.1f%%", r.TieRate*100)
					}
					lbl := textLabel(theme, captionTextSize, tie, colorTextFaint)
					lbl.Alignment = text.Middle
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return lbl.Layout(gtx)
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := textLabel(theme, captionTextSize, fmt.Sprintf("B Ahead %.1f%% (%s)", r.BAheadRate*100, groupedDigits(r.BAheadCount)), colorCompare)
					lbl.Font.Weight = font.SemiBold
					return lbl.Layout(gtx)
				}),
			)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if realLine == "" {
				return layout.Dimensions{}
			}
			return layout.Inset{Top: unit.Dp(5)}.Layout(gtx, textLabel(theme, captionTextSize, realLine, colorTextMuted).Layout)
		}),
	)
}

type kpiRow struct {
	label, valA, valB, delta string
	deltaCol                 color.NRGBA
}

// layoutKpiTable draws a compact 4-column micro-table (Metric | A | B | Δ)
func layoutKpiTable(gtx layout.Context, theme *material.Theme, rows []kpiRow) layout.Dimensions {
	rowH := gtx.Dp(h2hKpiRowHeight)
	drawRow := func(label, a, b, d string, cLabel, cA, cB, cD color.NRGBA, bold bool) layout.FlexChild {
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
				layout.Flexed(1.15, cell(label, cLabel, text.Start)),
				layout.Flexed(1, cell(a, cA, text.End)),
				layout.Flexed(1, cell(b, cB, text.End)),
				layout.Flexed(0.85, cell(d, cD, text.End)),
			)
		})
	}
	children := make([]layout.FlexChild, 0, len(rows)+1)
	children = append(children, drawRow("Metric", "Uma A", "Uma B", "Δ", colorTextFaint, colorAccentBright, colorCompare, colorTextFaint, true))
	for _, row := range rows {
		children = append(children, drawRow(row.label, row.valA, row.valB, row.delta, colorTextMuted, colorText, colorText, row.deltaCol, false))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
}

func layoutVerticalDivider(gtx layout.Context, height int) layout.Dimensions {
	w := gtx.Dp(borderWidth)
	fillRect(gtx, colorBorder, image.Rect(0, 0, w, height))
	return layout.Dimensions{Size: image.Pt(w, height)}
}

// layoutChartPane draws the left tabbed panel (Score Dist / Diff (A-B) / Placements)
func (p *headToHeadPage) layoutChartPane(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layoutFramedSubpane(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
					gap := gtx.Dp(filterGap)
					var size image.Point
					for tab := range h2hChartCount {
						var hl highlightColors
						if tab == p.activeChart {
							hl = selectionHighlight
						}
						o := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
						d := layoutPill(gtx, theme, &p.chartTabs[tab], h2hChartNames[tab], hl)
						o.Pop()
						size.X += d.Size.X + gap
						size.Y = max(size.Y, d.Size.Y)
					}
					size.X = max(size.X-gap, 0)
					return layout.Dimensions{Size: size}
				})
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				switch p.activeChart {
				case h2hChartDelta:
					return p.deltaChart.layout(gtx, theme)
				case h2hChartPlacement:
					return p.placementChart.layout(gtx, theme)
				default:
					return p.scoreChart.layout(gtx, theme)
				}
			}),
		)
	})
}

// layoutDetailPane draws the right tabbed panel (Score Breakdown / By Course / Skills / Build & Mood)
func (p *headToHeadPage) layoutDetailPane(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layoutFramedSubpane(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
					gap := gtx.Dp(filterGap)
					var size image.Point
					for tab := range h2hDetailCount {
						var hl highlightColors
						if tab == p.activeDetail {
							hl = selectionHighlight
						}
						o := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
						d := layoutPill(gtx, theme, &p.detailTabs[tab], h2hDetailNames[tab], hl)
						o.Pop()
						size.X += d.Size.X + gap
						size.Y = max(size.Y, d.Size.Y)
					}
					size.X = max(size.X-gap, 0)
					return layout.Dimensions{Size: size}
				})
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				switch p.activeDetail {
				case h2hDetailCourses:
					return p.courseTable.layout(gtx, theme)
				case h2hDetailSkills:
					return p.skillTable.layout(gtx, theme)
				case h2hDetailBuildMood:
					return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(6), Left: unit.Dp(10), Right: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return p.layoutBuildAndMood(gtx, theme, true)
					})
				default:
					return p.breakdownView.layout(gtx, theme)
				}
			}),
		)
	})
}

// layoutFramedSubpane draws a bordered dark sub-container inside the main H2H panel
func layoutFramedSubpane(gtx layout.Context, body layout.Widget) layout.Dimensions {
	size := gtx.Constraints.Max
	radius := gtx.Dp(controlRadius)
	bounds := image.Rectangle{Max: size}
	paint.FillShape(gtx.Ops, colorWindow, clip.UniformRRect(bounds, radius).Op(gtx.Ops))
	line := gtx.Dp(borderWidth)
	inner := image.Pt(max(size.X-2*line, 0), max(size.Y-2*line, 0))
	o := op.Offset(image.Pt(line, line)).Push(gtx.Ops)
	cl := clip.UniformRRect(image.Rectangle{Max: inner}, max(radius-line, 0)).Push(gtx.Ops)
	innerGtx := gtx
	innerGtx.Constraints = layout.Exact(inner)
	body(innerGtx)
	cl.Pop()
	o.Pop()
	strokeRRect(gtx, colorBorder, bounds, radius)
	return layout.Dimensions{Size: size}
}

// layoutBuildAndMood renders side-by-side stat/aptitude diffs and per-mood TT score sensitivity
func (p *headToHeadPage) layoutBuildAndMood(gtx layout.Context, theme *material.Theme, includeMood bool) layout.Dimensions {
	eA, eB := p.slots[h2hSlotA].entry, p.slots[h2hSlotB].entry
	if eA == nil || eB == nil {
		return layout.Dimensions{}
	}
	cA, cB := p.slots[h2hSlotA].contestant(), p.slots[h2hSlotB].contestant()

	statRows := []kpiRow{
		{"Speed", strconv.Itoa(cA.Speed), strconv.Itoa(cB.Speed), formatSignedInt(cA.Speed - cB.Speed), deltaColor(float64(cA.Speed-cB.Speed), 1)},
		{"Stamina", strconv.Itoa(cA.Stamina), strconv.Itoa(cB.Stamina), formatSignedInt(cA.Stamina - cB.Stamina), deltaColor(float64(cA.Stamina-cB.Stamina), 1)},
		{"Power", strconv.Itoa(cA.Power), strconv.Itoa(cB.Power), formatSignedInt(cA.Power - cB.Power), deltaColor(float64(cA.Power-cB.Power), 1)},
		{"Guts", strconv.Itoa(cA.Guts), strconv.Itoa(cB.Guts), formatSignedInt(cA.Guts - cB.Guts), deltaColor(float64(cA.Guts-cB.Guts), 1)},
		{"Wit", strconv.Itoa(cA.Wit), strconv.Itoa(cB.Wit), formatSignedInt(cA.Wit - cB.Wit), deltaColor(float64(cA.Wit-cB.Wit), 1)},
		{"Stat Total", groupedDigits(statSum(&cA)), groupedDigits(statSum(&cB)), formatSignedInt(statSum(&cA) - statSum(&cB)), deltaColor(float64(statSum(&cA)-statSum(&cB)), 1)},
		{"Rank Score", fmtOptionalInt(eA.rankScore), fmtOptionalInt(eB.rankScore), fmtOptionalDelta(eA.rankScore, eB.rankScore), colorTextMuted},
		{"Skills (SP)", fmt.Sprintf("%d (%s)", len(cA.Skills), groupedDigits(eA.skillPoints)), fmt.Sprintf("%d (%s)", len(cB.Skills), groupedDigits(eB.skillPoints)), formatSignedInt(eA.skillPoints - eB.skillPoints), colorTextMuted},
		{"Aptitudes", categoryAptitudeText(&cA, p.category), categoryAptitudeText(&cB, p.category), "", colorTextMuted},
	}

	list := material.List(theme, &p.buildList)
	styleScrollbar(&list.ScrollbarStyle)
	sections := 1
	if includeMood && p.hasReport {
		sections = 2
	}
	return list.Layout(gtx, sections, func(gtx layout.Context, idx int) layout.Dimensions {
		if idx == 0 {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := textLabel(theme, smallTextSize, "Stats & Build Comparison", colorText)
					lbl.Font.Weight = font.SemiBold
					return lbl.Layout(gtx)
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layoutKpiTable(gtx, theme, statRows)
				}),
			)
		}
		// Mood breakdown section
		moodNames := [5]string{"Awful", "Bad", "Normal", "Good", "Great"}
		moodRows := make([]kpiRow, 0, 5)
		for m := 4; m >= 0; m-- {
			ms := p.report.Moods[m]
			if ms.Trials == 0 {
				continue
			}
			moodRows = append(moodRows, kpiRow{
				label:    fmt.Sprintf("%s (%d)", moodNames[m], ms.Trials),
				valA:     fmtScore(ms.MeanA),
				valB:     fmtScore(ms.MeanB),
				delta:    fmt.Sprintf("%s (%.0f%%)", formatSignedInt(int(math.Round(ms.Delta))), ms.AAheadRate*100),
				deltaCol: deltaColor(ms.Delta, 1),
			})
		}
		return layout.Inset{Top: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := textLabel(theme, smallTextSize, "TT Score by Mood (Δ · A Ahead%)", colorText)
					lbl.Font.Weight = font.SemiBold
					return lbl.Layout(gtx)
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layoutKpiTable(gtx, theme, moodRows)
				}),
			)
		})
	})
}

func statSum(c *racesim.Contestant) int {
	return c.Speed + c.Stamina + c.Power + c.Guts + c.Wit
}

func fmtScore(v float64) string {
	return groupedDigits(int(math.Round(v)))
}

func formatSignedInt(v int) string {
	switch {
	case v > 0:
		return "+" + groupedDigits(v)
	case v < 0:
		return "-" + groupedDigits(-v)
	default:
		return "0"
	}
}

func formatShortK(v int) string {
	return fmt.Sprintf("%.1fk", float64(v)/1000)
}

func fmtPct(rate float64) string {
	return fmt.Sprintf("%.1f%%", rate*100)
}

func fmtSignedPct(delta float64) string {
	return fmt.Sprintf("%+.1f%%", delta*100)
}

func fmtOptionalInt(v int) string {
	if v <= 0 {
		return "-"
	}
	return groupedDigits(v)
}

func fmtOptionalDelta(a, b int) string {
	if a <= 0 || b <= 0 {
		return "-"
	}
	return formatSignedInt(a - b)
}

func deltaColor(v, eps float64) color.NRGBA {
	switch {
	case v > eps:
		return colorAccentBright
	case v < -eps:
		return colorCompare
	default:
		return colorTextMuted
	}
}

func shortTrackName(ds *data.DataStore) func(int) string {
	return func(trackId int) string {
		name := ds.RaceTrackName(trackId)
		return strings.TrimSuffix(name, " Racecourse")
	}
}

func moodModeLabel(m racesim.H2HMoodMode) string {
	for _, opt := range h2hMoodOptions {
		if opt.mode == m {
			return opt.label
		}
	}
	return "Random"
}
