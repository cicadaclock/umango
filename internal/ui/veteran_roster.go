package ui

import (
	"cmp"
	"fmt"
	"image"
	"slices"
	"strconv"
	"strings"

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
	"github.com/cicadaclock/umango/internal/data"
	"github.com/cicadaclock/umango/internal/races"
	"github.com/cicadaclock/umango/internal/racesim"
	"github.com/cicadaclock/umango/internal/veteran"
)

const (
	searchBoxWidth    = unit.Dp(190)
	searchBoxPaddingX = unit.Dp(8)
	searchBoxPaddingY = unit.Dp(4)
	filterGroupGap    = unit.Dp(12)
	rosterRowHeight   = unit.Dp(28)
)

// ttStatus classifies how a veteran relates to saved team trial results
type ttStatus uint8

const (
	ttStatusNone ttStatus = iota
	ttStatusHistory
	ttStatusFielded
)

// ttFilterMode selects which veterans pass the TT membership filter
type ttFilterMode int

const (
	ttFilterAll ttFilterMode = iota
	ttFilterFielded
	ttFilterHistory
	ttFilterNotInTT
	ttFilterCount
)

var ttFilterLabels = [ttFilterCount]string{
	ttFilterAll:     "All",
	ttFilterFielded: "In TT",
	ttFilterHistory: "TT History",
	ttFilterNotInTT: "Not in TT",
}

// rosterEntry holds the combined veteran file data and team trial summary data of one uma
type rosterEntry struct {
	id int
	// Index in the loaded VeteranSlice, or -1 for a retired TT veteran absent from veterans.json
	vetIndex int
	// Index in TTUmaSummary, or -1 if the veteran has no recorded TT races
	ttIndex      int
	ttStatus     ttStatus
	inTTCategory races.DistanceType
	// Default TT category: the recorded TT category if in TT, else best aptitude category
	defaultCategory races.DistanceType
	name            string
	nameLower       string
	idText          string
	rankScore       int
	skillPoints     int
	contestant      racesim.Contestant
	// Real TT history when ttIndex >= 0
	realRaces int
	realAvg   int
	realMax   int
	realSpurt float32
}

// rosterColumn identifies columns of the shared dense veteran table
const (
	rosterColId = iota
	rosterColTT
	rosterColName
	rosterColCat
	rosterColStyle
	rosterColRank
	rosterColSpeed
	rosterColStamina
	rosterColPower
	rosterColGuts
	rosterColWit
	rosterColApt
	rosterColTTAvg
	rosterColCount
)

var rosterTableHeaders = []string{
	rosterColId:      "ID",
	rosterColTT:      "TT",
	rosterColName:    "Name",
	rosterColCat:     "Cat",
	rosterColStyle:   "Style",
	rosterColRank:    "Rank",
	rosterColSpeed:   "SPD",
	rosterColStamina: "STA",
	rosterColPower:   "POW",
	rosterColGuts:    "GUT",
	rosterColWit:     "WIT",
	rosterColApt:     "T/D · S/M/M/L",
	rosterColTTAvg:   "TT Avg",
}

var rosterTableStyles = []tableColumn{
	rosterColId:      {alignment: text.End, sample: "99999"},
	rosterColTT:      {alignment: text.Middle, sample: "Hist"},
	rosterColName:    {fill: true},
	rosterColCat:     {alignment: text.Start, sample: "Medium"},
	rosterColStyle:   {alignment: text.Start, sample: "Front"},
	rosterColRank:    {alignment: text.End, sample: "99999"},
	rosterColSpeed:   {alignment: text.End, sample: "1800"},
	rosterColStamina: {alignment: text.End, sample: "1800"},
	rosterColPower:   {alignment: text.End, sample: "1800"},
	rosterColGuts:    {alignment: text.End, sample: "1800"},
	rosterColWit:     {alignment: text.End, sample: "1800"},
	rosterColApt:     {alignment: text.Middle, sample: "S/A · S/A/A/B"},
	rosterColTTAvg:   {alignment: text.End, sample: "99999"},
}

// buildVeteranRoster merges the loaded veterans file with the TT summary. Entries from veterans.json
// come first (preserving file order), followed by any retired TT veterans absent from veterans.json.
func buildVeteranRoster(
	dataStore *data.DataStore,
	vets *veteran.VeteranSlice,
	summary races.TTUmaSummary,
) []rosterEntry {
	ttById := make(map[int]int, summary.Len())
	for i, id := range summary.TrainedCharaIds {
		if summary.Scores[i].Len() > 0 {
			ttById[id] = i
		}
	}

	vetCount := 0
	if vets != nil {
		vetCount = vets.Len()
	}
	entries := make([]rosterEntry, 0, vetCount+summary.Len())
	seen := make(map[int]struct{}, vetCount)

	if vets != nil {
		names := dataStore.VeteranCardCharaTitle(vets.CardId)
		for i := range vetCount {
			v := vets.Get(i)
			charaId := dataStore.CardChara(v.CardId)
			name := names[i]
			c := racesim.ContestantFromVeteran(v, charaId, name)
			entry := rosterEntry{
				id:              v.LocalVeteranId,
				vetIndex:        i,
				ttIndex:         -1,
				ttStatus:        ttStatusNone,
				defaultCategory: races.DistanceType(v.BestTTCategory()),
				name:            name,
				nameLower:       strings.ToLower(name),
				idText:          strconv.Itoa(v.LocalVeteranId),
				rankScore:       v.RankScore,
				skillPoints:     contestantSkillPoints(dataStore, c.Skills),
				contestant:      c,
			}
			if ttIdx, ok := ttById[v.LocalVeteranId]; ok {
				applyTTMeta(&entry, summary, ttIdx)
			}
			entries = append(entries, entry)
			seen[v.LocalVeteranId] = struct{}{}
		}
	}

	// Append retired TT veterans that are no longer in veterans.json so TT Chart selections always work
	for ttIdx, id := range summary.TrainedCharaIds {
		if summary.Scores[ttIdx].Len() == 0 {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		horse := summary.CharaData[ttIdx]
		name := dataStore.VeteranCardCharaTitle([]int{horse.CardId})[0]
		c := racesim.ContestantFromRaceHorse(horse, name)
		if c.CharaId == 0 {
			c.CharaId = dataStore.CardChara(horse.CardId)
		}
		entry := rosterEntry{
			id:              id,
			vetIndex:        -1,
			ttIndex:         ttIdx,
			defaultCategory: summary.DistanceTypes[ttIdx],
			name:            name,
			nameLower:       strings.ToLower(name),
			idText:          strconv.Itoa(id),
			rankScore:       0,
			skillPoints:     contestantSkillPoints(dataStore, c.Skills),
			contestant:      c,
		}
		applyTTMeta(&entry, summary, ttIdx)
		entries = append(entries, entry)
	}
	return entries
}

// applyTTMeta attaches real Team Trials summary data to a roster entry and adopts its TT style
func applyTTMeta(entry *rosterEntry, summary races.TTUmaSummary, ttIdx int) {
	entry.ttIndex = ttIdx
	if ttIdx < summary.FieldedCount {
		entry.ttStatus = ttStatusFielded
	} else {
		entry.ttStatus = ttStatusHistory
	}
	entry.inTTCategory = summary.DistanceTypes[ttIdx]
	entry.defaultCategory = summary.DistanceTypes[ttIdx]
	if style := int(summary.CharaData[ttIdx].RunningStyle); style >= int(races.Front) && style <= int(races.End) {
		entry.contestant.RunningStyle = style
	}
	scores := summary.Scores[ttIdx]
	entry.realRaces = scores.Len()
	entry.realAvg = scores.Average()
	entry.realMax = scores.Max()
	if summary.SpurtRaces[ttIdx] > 0 {
		entry.realSpurt = float32(summary.FullSpurts[ttIdx]) / float32(summary.SpurtRaces[ttIdx])
	}
}

// contestantSkillPoints returns the total SP cost of a contestant's skills before discounts
func contestantSkillPoints(dataStore *data.DataStore, skills []veteran.Skill) int {
	if len(skills) == 0 {
		return 0
	}
	ids := make([]int, len(skills))
	for i := range skills {
		ids[i] = skills[i].SkillId
	}
	return dataStore.TotalSkillPoints(ids)
}

// aptitudeSummary formats Turf/Dirt and Short/Mile/Medium/Long aptitudes compactly
func aptitudeSummary(c *racesim.Contestant) string {
	return fmt.Sprintf("%s/%s · %s/%s/%s/%s",
		veteran.AptitudeLetter(c.ProperGround[0]),
		veteran.AptitudeLetter(c.ProperGround[1]),
		veteran.AptitudeLetter(c.ProperDistance[0]),
		veteran.AptitudeLetter(c.ProperDistance[1]),
		veteran.AptitudeLetter(c.ProperDistance[2]),
		veteran.AptitudeLetter(c.ProperDistance[3]),
	)
}

// categoryAptitudeText formats ground, distance and running-style aptitudes for a specific category
func categoryAptitudeText(c *racesim.Contestant, category races.DistanceType) string {
	groundName, groundGrade := "Turf", c.ProperGround[0]
	if category == races.Dirt {
		groundName, groundGrade = "Dirt", c.ProperGround[1]
	}
	var distGrade int
	switch category {
	case races.Sprint:
		distGrade = c.ProperDistance[0]
	case races.Mile:
		distGrade = c.ProperDistance[1]
	case races.Medium:
		distGrade = c.ProperDistance[2]
	case races.Long:
		distGrade = c.ProperDistance[3]
	default:
		distGrade = max(c.ProperDistance[0], c.ProperDistance[1], c.ProperDistance[2], c.ProperDistance[3])
	}
	styleGrade := 0
	if c.RunningStyle >= 1 && c.RunningStyle <= 4 {
		styleGrade = c.ProperRunningStyle[c.RunningStyle-1]
	}
	return fmt.Sprintf("%s %s · %s %s · %s %s",
		groundName, veteran.AptitudeLetter(groundGrade),
		category.String(), veteran.AptitudeLetter(distGrade),
		races.RunStyle(c.RunningStyle).String(), veteran.AptitudeLetter(styleGrade),
	)
}

// matchesCategory reports whether entry runs in category in TT or has A/S aptitude for that surface+distance
func (e *rosterEntry) matchesCategory(category races.DistanceType) bool {
	if category == races.NoneDistance {
		return true
	}
	if e.inTTCategory == category {
		return true
	}
	if category == races.Dirt {
		return e.contestant.ProperGround[1] >= 7
	}
	if e.contestant.ProperGround[0] < 7 {
		return false
	}
	switch category {
	case races.Sprint:
		return e.contestant.ProperDistance[0] >= 7
	case races.Mile:
		return e.contestant.ProperDistance[1] >= 7
	case races.Medium:
		return e.contestant.ProperDistance[2] >= 7
	case races.Long:
		return e.contestant.ProperDistance[3] >= 7
	}
	return false
}

// rosterFilter holds the search, TT status, category and running-style filter controls
type rosterFilter struct {
	search       widget.Editor
	searchText   string
	clearSearch  widget.Clickable
	ttButtons    [ttFilterCount]widget.Clickable
	ttMode       ttFilterMode
	distance     distanceFilter
	styleButtons [races.End + 1]widget.Clickable
	style        races.RunStyle
}

// initRosterFilter configures the single-line search editor
func initRosterFilter(f *rosterFilter) {
	f.search.SingleLine = true
	f.search.Submit = false
}

// update processes clicks and search text edits and reports whether any filter changed
func (f *rosterFilter) update(gtx layout.Context) bool {
	changed := false
	if f.clearSearch.Clicked(gtx) {
		f.search.SetText("")
		if f.searchText != "" {
			f.searchText = ""
			changed = true
		}
	}
	for {
		_, ok := f.search.Update(gtx)
		if !ok {
			break
		}
	}
	if text := strings.TrimSpace(strings.ToLower(f.search.Text())); text != f.searchText {
		f.searchText = text
		changed = true
	}
	for mode := range ttFilterCount {
		if f.ttButtons[mode].Clicked(gtx) && f.ttMode != mode {
			f.ttMode = mode
			changed = true
		}
	}
	if f.distance.update(gtx) {
		changed = true
	}
	for style := range races.RunStyleIter() {
		if f.styleButtons[style].Clicked(gtx) {
			if f.style == style {
				f.style = races.NoneStyle
			} else {
				f.style = style
			}
			changed = true
		}
	}
	return changed
}

// matches reports whether entry satisfies all active filters
func (f *rosterFilter) matches(entry *rosterEntry, includeRetiredTT bool) bool {
	if !includeRetiredTT && entry.vetIndex < 0 {
		return false
	}
	switch f.ttMode {
	case ttFilterFielded:
		if entry.ttStatus != ttStatusFielded {
			return false
		}
	case ttFilterHistory:
		if entry.ttStatus == ttStatusNone {
			return false
		}
	case ttFilterNotInTT:
		if entry.ttStatus != ttStatusNone {
			return false
		}
	}
	if f.distance.selected != races.NoneDistance && !entry.matchesCategory(f.distance.selected) {
		return false
	}
	if f.style != races.NoneStyle && races.RunStyle(entry.contestant.RunningStyle) != f.style {
		return false
	}
	if f.searchText != "" {
		if !strings.Contains(entry.nameLower, f.searchText) && !strings.Contains(entry.idText, f.searchText) {
			return false
		}
	}
	return true
}

// layoutSearchBox draws the compact search input with a clear button when non-empty
func (f *rosterFilter) layoutSearchBox(gtx layout.Context, theme *material.Theme, placeholder string) layout.Dimensions {
	width := gtx.Dp(searchBoxWidth)
	gtx.Constraints.Min.X = width
	gtx.Constraints.Max.X = width
	padX, padY := gtx.Dp(searchBoxPaddingX), gtx.Dp(searchBoxPaddingY)
	focused := gtx.Focused(&f.search)
	border := colorBorderStrong
	if focused {
		border = colorAccent
	}
	macro := op.Record(gtx.Ops)
	inner := layout.Inset{Top: searchBoxPaddingY, Bottom: searchBoxPaddingY, Left: searchBoxPaddingX, Right: searchBoxPaddingX}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				ed := material.Editor(theme, &f.search, placeholder)
				ed.TextSize = smallTextSize
				ed.Color = colorText
				ed.HintColor = colorTextFaint
				return ed.Layout(gtx)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				if f.searchText == "" {
					return layout.Dimensions{}
				}
				return f.clearSearch.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					lbl := textLabel(theme, smallTextSize, "×", colorTextMuted)
					if f.clearSearch.Hovered() {
						lbl.Color = colorText
					}
					dims := lbl.Layout(gtx)
					defer clip.Rect{Max: dims.Size}.Push(gtx.Ops).Pop()
					pointer.CursorPointer.Add(gtx.Ops)
					return dims
				})
			}),
		)
	})
	call := macro.Stop()
	_ = padX
	_ = padY
	bounds := image.Rectangle{Max: image.Pt(width, inner.Size.Y)}
	radius := gtx.Dp(controlRadius)
	paint.FillShape(gtx.Ops, colorWindow, clip.UniformRRect(bounds, radius).Op(gtx.Ops))
	strokeRRect(gtx, border, bounds, radius)
	call.Add(gtx.Ops)
	return layout.Dimensions{Size: bounds.Max}
}

// layoutTTFilterPills draws the All / In TT / TT History / Not in TT pills
func (f *rosterFilter) layoutTTFilterPills(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	gap := gtx.Dp(filterGap)
	var size image.Point
	for mode := range ttFilterCount {
		var hl highlightColors
		if mode == f.ttMode {
			hl = selectionHighlight
		}
		offset := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		dims := layoutPill(gtx, theme, &f.ttButtons[mode], ttFilterLabels[mode], hl)
		offset.Pop()
		size.X += dims.Size.X + gap
		size.Y = max(size.Y, dims.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

// layoutStyleFilterPills draws the Front / Pace / Late / End pills
func (f *rosterFilter) layoutStyleFilterPills(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	gap := gtx.Dp(filterGap)
	var size image.Point
	for style := range races.RunStyleIter() {
		var hl highlightColors
		if style == f.style {
			hl = selectionHighlight
		}
		offset := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		dims := layoutPill(gtx, theme, &f.styleButtons[style], style.String(), hl)
		offset.Pop()
		size.X += dims.Size.X + gap
		size.Y = max(size.Y, dims.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

// sortRosterIndices sorts a slice of indices into entries by column and sort state
func sortRosterIndices(entries []rosterEntry, indices []int, col int, state races.SortState) {
	if state == races.Unsorted {
		return
	}
	sign := 1
	if state == races.Descending {
		sign = -1
	}
	slices.SortStableFunc(indices, func(ia, ib int) int {
		a, b := &entries[ia], &entries[ib]
		var order int
		switch col {
		case rosterColId:
			order = cmp.Compare(a.id, b.id)
		case rosterColTT:
			order = cmp.Compare(a.ttStatus, b.ttStatus)
		case rosterColName:
			order = cmp.Compare(a.name, b.name)
		case rosterColCat:
			order = cmp.Compare(a.defaultCategory, b.defaultCategory)
		case rosterColStyle:
			order = cmp.Compare(a.contestant.RunningStyle, b.contestant.RunningStyle)
		case rosterColRank:
			order = cmp.Compare(a.rankScore, b.rankScore)
		case rosterColSpeed:
			order = cmp.Compare(a.contestant.Speed, b.contestant.Speed)
		case rosterColStamina:
			order = cmp.Compare(a.contestant.Stamina, b.contestant.Stamina)
		case rosterColPower:
			order = cmp.Compare(a.contestant.Power, b.contestant.Power)
		case rosterColGuts:
			order = cmp.Compare(a.contestant.Guts, b.contestant.Guts)
		case rosterColWit:
			order = cmp.Compare(a.contestant.Wit, b.contestant.Wit)
		case rosterColApt:
			order = cmp.Compare(aptitudeSummary(&a.contestant), aptitudeSummary(&b.contestant))
		case rosterColTTAvg:
			order = cmp.Compare(a.realAvg, b.realAvg)
		}
		return cmp.Or(sign*order, cmp.Compare(b.rankScore, a.rankScore), cmp.Compare(b.id, a.id))
	})
}

// buildRosterColumns formats the visible roster rows into tableView column slices
func buildRosterColumns(entries []rosterEntry, indices []int) [][]string {
	cols := make([][]string, rosterColCount)
	n := len(indices)
	for c := range cols {
		cols[c] = make([]string, n)
	}
	for row, idx := range indices {
		e := &entries[idx]
		cols[rosterColId][row] = e.idText
		switch e.ttStatus {
		case ttStatusFielded:
			cols[rosterColTT][row] = "TT"
		case ttStatusHistory:
			cols[rosterColTT][row] = "Hist"
		default:
			cols[rosterColTT][row] = "-"
		}
		cols[rosterColName][row] = e.name
		cols[rosterColCat][row] = e.defaultCategory.String()
		cols[rosterColStyle][row] = races.RunStyle(e.contestant.RunningStyle).String()
		if e.rankScore > 0 {
			cols[rosterColRank][row] = strconv.Itoa(e.rankScore)
		} else {
			cols[rosterColRank][row] = "-"
		}
		cols[rosterColSpeed][row] = strconv.Itoa(e.contestant.Speed)
		cols[rosterColStamina][row] = strconv.Itoa(e.contestant.Stamina)
		cols[rosterColPower][row] = strconv.Itoa(e.contestant.Power)
		cols[rosterColGuts][row] = strconv.Itoa(e.contestant.Guts)
		cols[rosterColWit][row] = strconv.Itoa(e.contestant.Wit)
		cols[rosterColApt][row] = aptitudeSummary(&e.contestant)
		if e.realRaces > 0 {
			cols[rosterColTTAvg][row] = strconv.Itoa(e.realAvg)
		} else {
			cols[rosterColTTAvg][row] = "-"
		}
	}
	return cols
}

// layoutSectionLabel draws a compact muted label before a filter group
func layoutSectionLabel(theme *material.Theme, text string) layout.Widget {
	lbl := textLabel(theme, smallTextSize, text, colorTextMuted)
	lbl.Font.Weight = font.SemiBold
	return lbl.Layout
}
