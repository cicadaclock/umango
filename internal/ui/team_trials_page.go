package ui

import (
	"fmt"
	"image"
	"image/color"
	"slices"

	"gioui.org/f32"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"gioui.org/x/component"
	"github.com/cicadaclock/umango/internal/data"
	"github.com/cicadaclock/umango/internal/races"
)

const (
	// Fixed width of the sidebar, so the histogram and the skill table do not reflow
	sidebarWidth = unit.Dp(400)
	// Initial, minimum and maximum share of the sidebar height given to the histogram panel
	histogramRatio, minHistogramRatio, maxHistogramRatio = 0.45, 0.2, 0.8

	vetRowHeight        = unit.Dp(32)
	skillRowHeight      = unit.Dp(28)
	fieldedMarkSize     = unit.Dp(14)
	toolbarPadding      = unit.Dp(6)
	toolbarLabelGap     = unit.Dp(8)
	splitGripLength     = unit.Dp(32)
	splitGripThickness  = unit.Dp(2)
	distanceFilterLabel = "Distance"
)

// Panels of the TT page, indexing teamTrialsPage.panels
const (
	vetPanel = iota
	histogramPanel
	skillPanel
	teamTrialsPanelCount
)

// Roles of the veterans chosen in the vet table, indexing teamTrialsPage.chosen
const (
	selectedVet = iota
	comparedVet
	chosenVetCount
)

// Views of the histogram panel, indexing teamTrialsPage.scoreViewTabs
const (
	distributionView = iota
	breakdownView
	scoreViewCount
)

var (
	vetColumns = [...]tableColumn{
		races.VetIdColumn:      {alignment: text.End},
		races.VetFieldedColumn: {icon: fieldedMarkSize, alignment: text.Middle},
		races.VetNameColumn:    {fill: true},
		races.VetRacesColumn:   {alignment: text.End},
		races.VetMaxColumn:     {alignment: text.End},
		races.VetAvgColumn:     {alignment: text.End},
		races.VetSpurtColumn:   {alignment: text.End},
	}
	// Procs fits four digits and Rate two decimals; Name takes the remaining width
	skillColumns = [...]tableColumn{
		races.SkillNameColumn:  {fill: true},
		races.SkillProcsColumn: {sample: "0000", alignment: text.End},
		races.SkillRateColumn:  {sample: "0.00", alignment: text.End},
	}
	// Highlight of the skill tab of each chosen veteran, by role
	skillTabHighlights = [chosenVetCount]highlightColors{
		selectedVet: selectionHighlight,
		comparedVet: comparisonHighlight,
	}
	// Value of a role with no chosen veteran
	noVet = chosenVet{index: -1}
	// Tab label and panel title of each histogram panel view
	scoreViewNames = [scoreViewCount]string{
		distributionView: "Distribution",
		breakdownView:    "Breakdown",
	}
	scoreViewTitles = [scoreViewCount]string{
		distributionView: "Score Distribution",
		breakdownView:    "Score Breakdown",
	}
)

// chosenVet is a veteran chosen in the vet table
type chosenVet struct {
	// Summary index, -1 when no veteran is chosen
	index int
	id    int
	name  string
}

// loadTeamTrialResults loads the team trial result files from the game's save directory and
// returns the directory with the results
func loadTeamTrialResults() (dir string, resultSet races.TeamTrialResultSet, err error) {
	dir, err = races.TeamTrialResultsDirectory()
	if err != nil {
		return "", resultSet, err
	}
	resultSet, err = races.LoadRacesFolder(dir)
	return dir, resultSet, err
}

// teamTrialsData holds everything the TT page derives from the team trial results. It is
// built outside the window goroutine, at load and at each reload.
type teamTrialsData struct {
	summary races.TTUmaSummary
	// Every veteran, in the order of the vet table sort
	vetTable  *races.Table[races.VetTableData]
	histogram scoreHistogram
	breakdown scoreBreakdown
}

// newTeamTrialsData summarizes the team trial results into the tables and charts of the TT page
func newTeamTrialsData(dataStore *data.DataStore, resultSet races.TeamTrialResultSet) teamTrialsData {
	summary := resultSet.Summarize(dataStore)
	return teamTrialsData{
		summary:   summary,
		vetTable:  races.NewVetTable(dataStore, summary),
		histogram: newScoreHistogram(summary),
		breakdown: newScoreBreakdown(summary),
	}
}

// teamTrialsPage shows the vet table beside the score histogram or score breakdown and the skill
// activations. Ctrl+click compares a veteran with the selected one; Escape ends the comparison.
type teamTrialsPage struct {
	teamTrialsData
	dataStore *data.DataStore
	// vetTable rows that pass distanceFilter, or vetTable itself when no filter is active
	vetShown *races.Table[races.VetTableData]
	// Scratch buffer of the vetTable row indices in vetShown
	vetRows    []int
	skillTable *races.Table[races.SkillTableData]
	// Tabs of the histogram panel views, and the view shown
	scoreViewTabs  [scoreViewCount]widget.Clickable
	scoreView      int
	distanceFilter distanceFilter
	vetView        tableView
	skillView      tableView
	sidebarSplit   component.Resize
	panels         [teamTrialsPanelCount]panel
	focus          int
	chosen         [chosenVetCount]chosenVet
	// Tabs over the skill table while comparing, by role
	skillTabs [chosenVetCount]widget.Clickable
	// Role of the chosen veteran whose skills the skill table shows
	skillVet int
	// Opens the Head-to-Head tab with the chosen veteran(s)
	h2hButton widget.Clickable
	onOpenH2H func(idA, idB int)
	// Panel captions, formatted when the rows or the chosen veterans change
	vetCount, histogramCaption, skillCaption string
}

// newTeamTrialsPage builds the TT page and selects the first vet table row. It does not
// access the window, so it runs on the loader goroutine.
func newTeamTrialsPage(dataStore *data.DataStore, resultSet races.TeamTrialResultSet) *teamTrialsPage {
	p := &teamTrialsPage{
		teamTrialsData: newTeamTrialsData(dataStore, resultSet),
		dataStore:      dataStore,
		skillTable:     races.NewSkillTable(),
		sidebarSplit:   component.Resize{Axis: layout.Vertical, Ratio: histogramRatio},
		panels: [teamTrialsPanelCount]panel{
			vetPanel:       {title: "Veterans"},
			histogramPanel: {title: scoreViewTitles[distributionView]},
			skillPanel:     {title: "Skill Activations"},
		},
		chosen: [chosenVetCount]chosenVet{noVet, noVet},
	}
	p.vetView = newTableView(p.vetTable.Headers(), vetColumns[:], vetRowHeight, true)
	p.vetView.layoutIcon = p.layoutFieldedMark
	p.showVetRows()
	p.skillView = newTableView(p.skillTable.Headers(), skillColumns[:], skillRowHeight, false)
	p.syncSkillView()
	if p.vetShown.Len() > 0 {
		p.selectRow(0)
	}
	return p
}

// applyData replaces the page data with reloaded data, keeping the chosen veterans that remain,
// the sorts, the filter, the views and the scroll positions
func (p *teamTrialsPage) applyData(loaded teamTrialsData) {
	vetColumn, vetState := p.vetTable.SortedColumn()
	skillColumn, skillState := p.skillTable.SortedColumn()
	skillPosition := p.skillView.grid.Vertical
	breakdownPosition := p.breakdown.list.Position
	p.teamTrialsData = loaded
	p.breakdown.list.Position = breakdownPosition
	p.vetTable.SortBy(vetColumn, vetState)
	// New rows can hold wider values, so the columns fit again at the next layout
	p.vetView.widths = nil
	for role := range p.chosen {
		if p.chosen[role].index >= 0 {
			p.chosen[role].index = slices.Index(p.summary.TrainedCharaIds, p.chosen[role].id)
		}
	}
	p.showVetRows()
	switch {
	case p.chosen[selectedVet].index >= 0:
		role := p.skillVet
		if p.chosen[role].index < 0 {
			role = selectedVet
		}
		p.showChosen(role)
	case p.vetShown.Len() > 0:
		p.selectRow(0)
	}
	p.skillTable.SortBy(skillColumn, skillState)
	p.syncSkillView()
	p.skillView.grid.Vertical = skillPosition
}

// showVetRows shows the vet table rows that pass the distance filter
func (p *teamTrialsPage) showVetRows() {
	p.vetShown = p.vetTable
	p.vetCount = fmt.Sprintf("%d veterans", p.vetTable.Len())
	if p.distanceFilter.selected != races.NoneDistance {
		p.vetRows = p.vetRows[:0]
		for row, distance := range p.vetTable.Data().DistanceTypes {
			if distance == p.distanceFilter.selected {
				p.vetRows = append(p.vetRows, row)
			}
		}
		p.vetShown = p.vetTable.Filter(p.vetRows)
		p.vetCount = fmt.Sprintf("%d of %d veterans", p.vetShown.Len(), p.vetTable.Len())
	}
	p.vetView.setColumns(p.vetShown.Columns())
	p.markChosenRows()
}

// markChosenRows highlights the shown rows of the chosen veterans
func (p *teamTrialsPage) markChosenRows() {
	p.vetView.selectedRow = p.shownRow(selectedVet)
	p.vetView.comparedRow = p.shownRow(comparedVet)
}

// shownRow returns the shown row of the veteran chosen for role, or -1 when none is chosen
// or the filter hides it
func (p *teamTrialsPage) shownRow(role int) int {
	if p.chosen[role].index < 0 {
		return -1
	}
	return slices.Index(p.vetShown.Data().TrainedCharaIds, p.chosen[role].id)
}

// rowVet returns the veteran in a shown row
func (p *teamTrialsPage) rowVet(row int) chosenVet {
	shown := p.vetShown.Data()
	id := shown.GetTrainedCharaId(row)
	return chosenVet{
		index: slices.Index(p.summary.TrainedCharaIds, id),
		id:    id,
		name:  shown.Names[row],
	}
}

// selectRow selects the veteran in a shown row and ends a comparison with that veteran
func (p *teamTrialsPage) selectRow(row int) {
	p.chosen[selectedVet] = p.rowVet(row)
	if p.chosen[comparedVet].index == p.chosen[selectedVet].index {
		p.chosen[comparedVet] = noVet
	}
	p.showChosen(selectedVet)
}

// compareRow compares the veteran in a shown row with the selected veteran, or ends the
// comparison when that veteran is already compared
func (p *teamTrialsPage) compareRow(row int) {
	vet := p.rowVet(row)
	switch vet.index {
	case p.chosen[selectedVet].index:
		// A veteran is not compared to itself
	case p.chosen[comparedVet].index:
		p.endComparison()
	default:
		p.chosen[comparedVet] = vet
		p.showChosen(comparedVet)
	}
}

// endComparison shows the selected veteran alone
func (p *teamTrialsPage) endComparison() {
	p.chosen[comparedVet] = noVet
	p.showChosen(selectedVet)
}

// releaseHiddenVets ends a comparison with a veteran that the filter hides, and selects the
// first shown row when the filter hides the selected veteran
func (p *teamTrialsPage) releaseHiddenVets() {
	if p.chosen[comparedVet].index >= 0 && p.vetView.comparedRow < 0 {
		p.endComparison()
	}
	if p.vetView.selectedRow < 0 && p.vetShown.Len() > 0 {
		p.selectRow(0)
	}
}

// showChosen shows the chosen veterans in the vet table, histogram and breakdown, and the
// skills of the veteran chosen for skillRole
func (p *teamTrialsPage) showChosen(skillRole int) {
	selected, compared := p.chosen[selectedVet], p.chosen[comparedVet]
	p.markChosenRows()
	p.histogram.show(selected.index, compared.index)
	p.breakdown.show(selected.index, compared.index)
	p.histogramCaption = selected.name
	if compared.index >= 0 {
		p.histogramCaption = selected.name + " vs " + compared.name
	}
	p.showSkills(skillRole)
	p.syncSkillView()
	p.skillView.scrollToTop()
}

// showSkills fills the skill table, unsorted, with the skill activations of the veteran
// chosen for role
func (p *teamTrialsPage) showSkills(role int) {
	index := p.chosen[role].index
	raceCount := p.summary.Scores[index].Len()
	p.skillVet = role
	p.skillCaption = formatRaceCount(raceCount)
	races.RefillSkillTable(p.skillTable, p.dataStore, p.summary.SkillActivations[index], raceCount)
}

// switchSkills shows the skill activations of the veteran chosen for role, keeping the sort
func (p *teamTrialsPage) switchSkills(role int) {
	col, state := p.skillTable.SortedColumn()
	p.showSkills(role)
	p.skillTable.SortBy(col, state)
	p.syncSkillView()
	p.skillView.scrollToTop()
}

// syncSkillView copies the skill table rows and sort state into the skill view
func (p *teamTrialsPage) syncSkillView() {
	p.skillView.setColumns(p.skillTable.Columns())
	p.skillView.sortColumn, p.skillView.sortState = p.skillTable.SortedColumn()
}

// layoutFieldedMark draws a check mark in the Fielded column of a fielded veteran's row
func (p *teamTrialsPage) layoutFieldedMark(gtx layout.Context, row, _ int) {
	if p.vetShown.Data().Fielded[row] {
		drawCheckMark(gtx, colorAccent)
	}
}

// drawCheckMark strokes a check mark across the square of the exact constraints
func drawCheckMark(gtx layout.Context, c color.NRGBA) {
	side := float32(gtx.Constraints.Max.X)
	var path clip.Path
	path.Begin(gtx.Ops)
	path.MoveTo(f32.Pt(side*0.14, side*0.54))
	path.LineTo(f32.Pt(side*0.40, side*0.78))
	path.LineTo(f32.Pt(side*0.88, side*0.24))
	paint.FillShape(gtx.Ops, c, clip.Stroke{Path: path.End(), Width: side * 0.16}.Op())
}

// update applies the row, header, filter, tab and Escape input since the last frame
func (p *teamTrialsPage) update(gtx layout.Context) {
	p.focus = focusPanel(gtx, p.panels[:], p.focus)
	sortColumn, row, modifiers := p.vetView.update(gtx)
	switch {
	case row < 0:
	case modifiers.Contain(key.ModShortcut):
		p.compareRow(row)
	default:
		p.selectRow(row)
	}
	if sortColumn >= 0 {
		p.vetTable.Sort(sortColumn)
		p.vetView.sortColumn, p.vetView.sortState = p.vetTable.SortedColumn()
		p.showVetRows()
	}
	if p.distanceFilter.update(gtx) {
		p.showVetRows()
		p.vetView.scrollToTop()
		p.releaseHiddenVets()
	}
	if p.h2hButton.Clicked(gtx) && p.chosen[selectedVet].index >= 0 && p.onOpenH2H != nil {
		idA := p.chosen[selectedVet].id
		idB := 0
		if p.chosen[comparedVet].index >= 0 {
			idB = p.chosen[comparedVet].id
		}
		p.onOpenH2H(idA, idB)
	}
	for {
		e, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			break
		}
		if e, ok := e.(key.Event); ok && e.State == key.Press && p.chosen[comparedVet].index >= 0 {
			p.endComparison()
		}
	}
	for view := range p.scoreViewTabs {
		if p.scoreViewTabs[view].Clicked(gtx) {
			p.scoreView = view
			p.panels[histogramPanel].title = scoreViewTitles[view]
		}
	}
	for role := range p.skillTabs {
		if p.skillTabs[role].Clicked(gtx) && role != p.skillVet && p.chosen[role].index >= 0 {
			p.switchSkills(role)
		}
	}
	if sortColumn, _, _ := p.skillView.update(gtx); sortColumn >= 0 {
		p.skillTable.Sort(sortColumn)
		p.syncSkillView()
	}
}

// layout draws the vet panel beside the sidebar
func (p *teamTrialsPage) layout(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	p.update(gtx)
	sidebar := min(gtx.Dp(sidebarWidth), gtx.Constraints.Max.X/2)
	return layout.Flex{}.Layout(gtx,
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			return p.layoutPanel(gtx, theme, vetPanel, "", func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
							return p.layoutVetToolbar(gtx, theme)
						})
					}),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return p.vetView.layout(gtx, theme)
					}),
				)
			})
		}),
		layout.Rigid(layout.Spacer{Width: gutterWidth}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints = layout.Exact(image.Pt(sidebar, gtx.Constraints.Max.Y))
			return p.layoutSidebar(gtx, theme)
		}),
	)
}

// layoutSidebar stacks the histogram panel over the skill panel, divided by a draggable split
func (p *teamTrialsPage) layoutSidebar(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	p.sidebarSplit.Ratio = min(max(p.sidebarSplit.Ratio, minHistogramRatio), maxHistogramRatio)
	return p.sidebarSplit.Layout(gtx,
		func(gtx layout.Context) layout.Dimensions {
			return p.layoutPanel(gtx, theme, histogramPanel, p.histogramCaption,
				func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
								return p.layoutScoreViewTabs(gtx, theme)
							})
						}),
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							if p.scoreView == breakdownView {
								return p.breakdown.layout(gtx, theme)
							}
							return p.histogram.layout(gtx, theme)
						}),
					)
				},
			)
		},
		func(gtx layout.Context) layout.Dimensions {
			return p.layoutPanel(gtx, theme, skillPanel, p.skillCaption,
				func(gtx layout.Context) layout.Dimensions {
					if p.chosen[comparedVet].index < 0 {
						return p.skillView.layout(gtx, theme)
					}
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layoutTableToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
								return p.layoutSkillTabs(gtx, theme)
							})
						}),
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							return p.skillView.layout(gtx, theme)
						}),
					)
				},
			)
		},
		layoutSplitHandle,
	)
}

// layoutPanel draws panel index with its focus state
func (p *teamTrialsPage) layoutPanel(
	gtx layout.Context,
	theme *material.Theme,
	index int,
	detail string,
	body layout.Widget,
) layout.Dimensions {
	return p.panels[index].layout(gtx, theme, p.focus == index, detail, body)
}

// layoutTableToolbar draws content in a padded strip across the constraints, ruled off from
// the table below
func layoutTableToolbar(gtx layout.Context, content layout.Widget) layout.Dimensions {
	inset := layout.Inset{
		Top:    toolbarPadding,
		Bottom: toolbarPadding,
		Left:   tableCellPadding,
		Right:  tableCellPadding,
	}
	dims := inset.Layout(gtx, content)
	dims.Size.X = gtx.Constraints.Max.X
	line := gtx.Dp(borderWidth)
	fillRect(gtx, colorBorder, image.Rect(0, dims.Size.Y-line, dims.Size.X, dims.Size.Y))
	return dims
}

// layoutVetToolbar draws the distance filter, the H2H shortcut button and the shown veteran count
func (p *teamTrialsPage) layoutVetToolbar(
	gtx layout.Context,
	theme *material.Theme,
) layout.Dimensions {
	h2hLabel := "Head-to-Head"
	if p.chosen[comparedVet].index >= 0 {
		h2hLabel = "Compare Pair H2H"
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(textLabel(theme, smallTextSize, distanceFilterLabel, colorTextMuted).Layout),
		layout.Rigid(layout.Spacer{Width: toolbarLabelGap}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return p.distanceFilter.layout(gtx, theme)
		}),
		layout.Rigid(layout.Spacer{Width: filterGroupGap}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layoutActionButton(gtx, theme, &p.h2hButton, h2hLabel, p.chosen[selectedVet].index < 0)
		}),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			label := textLabel(theme, smallTextSize, p.vetCount, colorTextMuted)
			label.Alignment = text.End
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return label.Layout(gtx)
		}),
	)
}

// layoutSkillTabs draws one pill per chosen veteran that shows its skills in the skill table
func (p *teamTrialsPage) layoutSkillTabs(
	gtx layout.Context,
	theme *material.Theme,
) layout.Dimensions {
	tabWidth := max((gtx.Constraints.Max.X-gtx.Dp(filterGap))/2, 0)
	layoutTab := func(role int) layout.Widget {
		return func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Max.X = tabWidth
			var highlight highlightColors
			if role == p.skillVet {
				highlight = skillTabHighlights[role]
			}
			return layoutPill(gtx, theme, &p.skillTabs[role], p.chosen[role].name, highlight)
		}
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(layoutTab(selectedVet)),
		layout.Rigid(layout.Spacer{Width: filterGap}.Layout),
		layout.Rigid(layoutTab(comparedVet)),
	)
}

// layoutScoreViewTabs draws one pill per histogram panel view, highlighting the shown view
func (p *teamTrialsPage) layoutScoreViewTabs(
	gtx layout.Context,
	theme *material.Theme,
) layout.Dimensions {
	layoutTab := func(view int) layout.Widget {
		return func(gtx layout.Context) layout.Dimensions {
			var highlight highlightColors
			if view == p.scoreView {
				highlight = selectionHighlight
			}
			return layoutPill(gtx, theme, &p.scoreViewTabs[view], scoreViewNames[view], highlight)
		}
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(layoutTab(distributionView)),
		layout.Rigid(layout.Spacer{Width: filterGap}.Layout),
		layout.Rigid(layoutTab(breakdownView)),
	)
}

// layoutSplitHandle draws the gutter between the sidebar panels with a grip at its center
func layoutSplitHandle(gtx layout.Context) layout.Dimensions {
	size := image.Pt(gtx.Constraints.Max.X, gtx.Dp(gutterWidth))
	grip := image.Rectangle{Max: image.Pt(gtx.Dp(splitGripLength), gtx.Dp(splitGripThickness))}
	grip = grip.Add(size.Sub(grip.Max).Div(2))
	paint.FillShape(gtx.Ops, colorBorderStrong, clip.UniformRRect(grip, grip.Dy()/2).Op(gtx.Ops))
	return layout.Dimensions{Size: size}
}
