package ui

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"log"
	"slices"

	"gioui.org/font"
	"gioui.org/io/key"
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
	"github.com/cicadaclock/umango/internal/races"
	"github.com/cicadaclock/umango/internal/veteran"
)

const (
	// Bounds of the content width in factors view, in percent of the page width
	contentMinPercent = 60
	contentMaxPercent = 80

	veteranPadding = unit.Dp(10)
	chipGap        = unit.Dp(4)
	chipPaddingX   = unit.Dp(13)
	chipPaddingY   = unit.Dp(5)
	// Legacy positions of the veteran's two parents
	parentAPosition = 10
	parentBPosition = 20
	// Display rows of factor chips: blue, red, green, race and white
	factorRowCount = 5
	// Highest star count that a star suffix shows
	maxStarSuffixLen = 9
	// A star suffix is a prefix of this string, so suffixes never allocate
	starSuffixes = " ★★★★★★★★★"

	veteranPanelTitle = "Veteran List"
	loadButtonText    = "Load veterans…"
	emptyListText     = "Load a veterans.json file to browse veterans and factors"
	emptyFilterText   = "No veterans match the active filters"
	loadErrorGap      = unit.Dp(10)
)

// Display modes of the veteran page
const (
	veteranViewTable = iota
	veteranViewFactors
	veteranViewCount
)

var veteranViewLabels = [veteranViewCount]string{
	veteranViewTable:   "Table",
	veteranViewFactors: "Factors",
}

// factorType is a succession_factor factor_type, which selects the color and display row of a
// factor chip
type factorType uint8

const (
	noneFactor factorType = iota
	blueFactor
	redFactor
	greenFactor
	whiteFactor
	raceFactor
)

var (
	colorFactorBackground = rgb(0x232323)
	// Star colors of the veteran's own factors and of inherited factors
	colorFactorOwnStars   = color.NRGBA{R: 0xff, G: 0xcf, B: 0x33, A: 0xff}
	colorFactorParentStar = color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}

	factorColors = [...]color.NRGBA{
		blueFactor:  {R: 0x37, G: 0xb7, B: 0xf4, A: 0xff},
		redFactor:   {R: 0xff, G: 0x76, B: 0xb2, A: 0xff},
		greenFactor: {R: 0xad, G: 0xe2, B: 0x60, A: 0xff},
		whiteFactor: {R: 0xff, G: 0xff, B: 0xff, A: 0xff},
		raceFactor:  {R: 0xc8, G: 0xa2, B: 0xc8, A: 0xff},
	}
	// Display row of each factor type; -1 hides the factor
	factorRows = [...]int8{
		noneFactor:  -1,
		blueFactor:  0,
		redFactor:   1,
		greenFactor: 2,
		raceFactor:  3,
		whiteFactor: 4,
	}
)

// factorRow returns the display row of a factor type, or -1 to hide the factor
func factorRow(kind int) int {
	if kind < 0 || kind >= len(factorRows) {
		return -1
	}
	return int(factorRows[kind])
}

// starSuffix returns the star text of a factor level
func starSuffix(level int) string {
	return starSuffixes[:len(" ")+len("★")*min(max(level, 0), maxStarSuffixLen)]
}

// factorChips holds the factor chips of every loaded veteran in display order. The chips of
// veteran v in display row r end at rowEnds[v*factorRowCount+r].
type factorChips struct {
	names []string
	stars []string
	kinds []factorType
	// Whether the factor belongs to a parent rather than the veteran
	inherited []bool
	rowEnds   []int
}

// newFactorChips maps the factors of every veteran and its two parents in one batch, then
// groups the chips of each veteran by display row, own factors first
func newFactorChips(dataStore *data.DataStore, vets *veteran.VeteranSlice) factorChips {
	if vets == nil || vets.Len() == 0 {
		return factorChips{}
	}
	n := vets.Len()
	var ids []int
	ownEnds := make([]int, n)
	veteranEnds := make([]int, n)
	for v := range n {
		ids = append(ids, vets.FactorIdArray[v]...)
		ownEnds[v] = len(ids)
		for _, position := range [...]int{parentAPosition, parentBPosition} {
			for _, parent := range vets.SuccessionCharaArray[v] {
				if parent.PositionId == position {
					ids = append(ids, parent.FactorIdArray...)
				}
			}
		}
		veteranEnds[v] = len(ids)
	}
	names := dataStore.FactorNames(ids)
	kinds := dataStore.FactorClass(ids)
	levels := dataStore.FactorLevels(ids)

	chips := factorChips{
		names:     make([]string, 0, len(ids)),
		stars:     make([]string, 0, len(ids)),
		kinds:     make([]factorType, 0, len(ids)),
		inherited: make([]bool, 0, len(ids)),
		rowEnds:   make([]int, 0, n*factorRowCount),
	}
	start := 0
	for v := range n {
		for row := range factorRowCount {
			for i := start; i < veteranEnds[v]; i++ {
				if factorRow(kinds[i]) != row {
					continue
				}
				chips.names = append(chips.names, names[i])
				chips.stars = append(chips.stars, starSuffix(levels[i]))
				chips.kinds = append(chips.kinds, factorType(kinds[i]))
				chips.inherited = append(chips.inherited, i >= ownEnds[v])
			}
			chips.rowEnds = append(chips.rowEnds, len(chips.names))
		}
		start = veteranEnds[v]
	}
	return chips
}

// veteranCount returns the number of loaded veterans
func (c *factorChips) veteranCount() int {
	return len(c.rowEnds) / factorRowCount
}

// row returns the chip range of a display row of a veteran
func (c *factorChips) row(veteran, row int) (start, end int) {
	i := veteran*factorRowCount + row
	if i > 0 {
		start = c.rowEnds[i-1]
	}
	return start, c.rowEnds[i]
}

// veteranLoad carries a loaded veterans file to the window goroutine
type veteranLoad struct {
	vets  *veteran.VeteranSlice
	chips factorChips
	err   error
}

// veteranPage lists the loaded veterans as a sortable, filterable table or as factor cards
type veteranPage struct {
	dataStore   *data.DataStore
	panel       panel
	loadButton  widget.Clickable
	h2hButton   widget.Clickable
	viewButtons [veteranViewCount]widget.Clickable
	viewMode    int
	// Whether the file picker is open
	choosing   bool
	loads      chan veteranLoad
	loadError  string
	vets       *veteran.VeteranSlice
	ttSummary  races.TTUmaSummary
	roster     []rosterEntry
	shown      []int
	chips      factorChips
	filter     rosterFilter
	table      tableView
	selectedId int
	comparedId int
	// Loaded and filtered veteran count text
	veteranCount string
	list         widget.List
	// Content width in pixels for factors view, kept between the content width bounds
	width int
	// Callbacks to share loaded veterans and jump to Head-to-Head
	onVeteransLoaded func(vets *veteran.VeteranSlice)
	onCompareH2H     func(idA, idB int)
}

// newVeteranPage builds a veteran page with the initial veterans (if auto-loaded) and TT summary
func newVeteranPage(
	dataStore *data.DataStore,
	vets *veteran.VeteranSlice,
	summary races.TTUmaSummary,
	onVeteransLoaded func(*veteran.VeteranSlice),
	onCompareH2H func(idA, idB int),
) *veteranPage {
	p := &veteranPage{
		dataStore:        dataStore,
		panel:            panel{title: veteranPanelTitle},
		loads:            make(chan veteranLoad, 1),
		ttSummary:        summary,
		table:            newTableView(rosterTableHeaders, rosterTableStyles, rosterRowHeight, true),
		list:             widget.List{List: layout.List{Axis: layout.Vertical}},
		onVeteransLoaded: onVeteransLoaded,
		onCompareH2H:     onCompareH2H,
	}
	initRosterFilter(&p.filter)
	p.table.sortColumn = rosterColRank
	p.table.sortState = races.Descending
	if vets != nil {
		p.applyVeterans(vets, newFactorChips(dataStore, vets))
	}
	return p
}

// applyTTSummary updates TT membership and history metadata when TT results reload
func (p *veteranPage) applyTTSummary(summary races.TTUmaSummary) {
	p.ttSummary = summary
	if p.vets != nil {
		p.roster = buildVeteranRoster(p.dataStore, p.vets, p.ttSummary)
		p.refreshShown()
	}
}

// applyVeterans installs a newly loaded veterans slice and its prebuilt factor chips
func (p *veteranPage) applyVeterans(vets *veteran.VeteranSlice, chips factorChips) {
	p.vets = vets
	p.chips = chips
	p.roster = buildVeteranRoster(p.dataStore, vets, p.ttSummary)
	p.table.widths = nil
	p.refreshShown()
	p.list.Position = layout.Position{}
	p.table.scrollToTop()
}

// refreshShown applies the active filters and sort order and refreshes the table cells
func (p *veteranPage) refreshShown() {
	p.shown = p.shown[:0]
	total := 0
	for i := range p.roster {
		if p.roster[i].vetIndex < 0 {
			continue
		}
		total++
		if p.filter.matches(&p.roster[i], false) {
			p.shown = append(p.shown, i)
		}
	}
	sortRosterIndices(p.roster, p.shown, p.table.sortColumn, p.table.sortState)
	p.table.setColumns(buildRosterColumns(p.roster, p.shown))
	p.syncSelectionRows()
	switch {
	case total == 0:
		p.veteranCount = ""
	case len(p.shown) == total:
		p.veteranCount = fmt.Sprintf("%d veterans", total)
	default:
		p.veteranCount = fmt.Sprintf("%d of %d veterans", len(p.shown), total)
	}
}

// syncSelectionRows highlights selectedId and comparedId in the table view
func (p *veteranPage) syncSelectionRows() {
	p.table.selectedRow = -1
	p.table.comparedRow = -1
	for row, idx := range p.shown {
		id := p.roster[idx].id
		if id == p.selectedId && p.selectedId != 0 {
			p.table.selectedRow = row
		}
		if id == p.comparedId && p.comparedId != 0 {
			p.table.comparedRow = row
		}
	}
}

// update handles toolbar, filter, table and Escape input and applies finished file loads
func (p *veteranPage) update(gtx layout.Context, picker *explorer.Explorer, invalidate func()) {
	if p.loadButton.Clicked(gtx) && !p.choosing {
		p.choosing = true
		go p.chooseFile(picker, invalidate)
	}
	if p.h2hButton.Clicked(gtx) && p.selectedId != 0 && p.onCompareH2H != nil {
		p.onCompareH2H(p.selectedId, p.comparedId)
	}
	for mode := range veteranViewCount {
		if p.viewButtons[mode].Clicked(gtx) {
			p.viewMode = mode
		}
	}
	if p.filter.update(gtx) {
		p.refreshShown()
		p.table.scrollToTop()
		p.list.Position = layout.Position{}
	}
	if p.viewMode == veteranViewTable {
		sortCol, row, mods := p.table.update(gtx)
		if sortCol >= 0 {
			if p.table.sortColumn == sortCol {
				if p.table.sortState == races.Descending {
					p.table.sortState = races.Ascending
				} else {
					p.table.sortState = races.Descending
				}
			} else {
				p.table.sortColumn = sortCol
				if sortCol == rosterColName || sortCol == rosterColCat || sortCol == rosterColStyle {
					p.table.sortState = races.Ascending
				} else {
					p.table.sortState = races.Descending
				}
			}
			p.refreshShown()
		}
		if row >= 0 && row < len(p.shown) {
			id := p.roster[p.shown[row]].id
			if mods.Contain(key.ModShortcut) {
				if id == p.comparedId {
					p.comparedId = 0
				} else if id != p.selectedId {
					p.comparedId = id
				}
			} else {
				p.selectedId = id
				if p.comparedId == id {
					p.comparedId = 0
				}
			}
			p.syncSelectionRows()
		}
	}
	for {
		e, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			break
		}
		if e, ok := e.(key.Event); ok && e.State == key.Press && p.comparedId != 0 {
			p.comparedId = 0
			p.syncSelectionRows()
		}
	}
	select {
	case result := <-p.loads:
		p.choosing = false
		switch {
		case errors.Is(result.err, explorer.ErrUserDecline):
		case result.err != nil:
			log.Printf("load veterans: %v", result.err)
			p.loadError = result.err.Error()
		default:
			p.loadError = ""
			p.applyVeterans(result.vets, result.chips)
			if p.onVeteransLoaded != nil {
				p.onVeteransLoaded(result.vets)
			}
		}
	default:
	}
}

// chooseFile waits for the file picker, then reads and maps the chosen veterans file outside
// the window goroutine
func (p *veteranPage) chooseFile(picker *explorer.Explorer, invalidate func()) {
	defer invalidate()
	file, err := picker.ChooseFile(".json")
	if err != nil {
		p.loads <- veteranLoad{err: err}
		return
	}
	defer file.Close()
	vets, err := veteran.Decode(file)
	if err != nil {
		p.loads <- veteranLoad{err: fmt.Errorf("load veterans: %w", err)}
		return
	}
	p.loads <- veteranLoad{vets: vets, chips: newFactorChips(p.dataStore, vets)}
}

// layout draws the filterable toolbar above the veteran table or factor cards
func (p *veteranPage) layout(
	gtx layout.Context,
	theme *material.Theme,
	picker *explorer.Explorer,
	invalidate func(),
) layout.Dimensions {
	p.update(gtx, picker, invalidate)
	return p.panel.layout(gtx, theme, true, p.veteranCount,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return p.layoutToolbar(gtx, theme)
				}),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					if p.vets == nil || p.vets.Len() == 0 {
						return layoutCenteredText(gtx, theme, emptyListText, colorTextMuted)
					}
					if len(p.shown) == 0 {
						return layoutCenteredText(gtx, theme, emptyFilterText, colorTextMuted)
					}
					if p.viewMode == veteranViewFactors {
						return p.layoutFactorList(gtx, theme)
					}
					return p.table.layout(gtx, theme)
				}),
			)
		},
	)
}

// layoutToolbar draws the two-row compact filter and action strip
func (p *veteranPage) layoutToolbar(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layoutPageToolbar(gtx, func(gtx layout.Context) layout.Dimensions {
				gap := layout.Rigid(layout.Spacer{Width: filterGroupGap}.Layout)
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutActionButton(gtx, theme, &p.loadButton, loadButtonText, p.choosing)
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
						return p.layoutViewToggle(gtx, theme)
					}),
					gap,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						label := "Compare H2H"
						if p.selectedId != 0 && p.comparedId != 0 {
							label = "Compare Pair H2H"
						}
						return layoutActionButton(gtx, theme, &p.h2hButton, label, p.selectedId == 0)
					}),
					layout.Rigid(layout.Spacer{Width: loadErrorGap}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						if p.loadError != "" {
							return textLabel(theme, smallTextSize, p.loadError, colorError).Layout(gtx)
						}
						return layout.Dimensions{}
					}),
				)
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
						hint := ""
						if p.viewMode == veteranViewTable {
							hint = "Click to select · Ctrl+click to pair"
						}
						lbl := textLabel(theme, captionTextSize, hint, colorTextFaint)
						lbl.Alignment = text.End
						gtx.Constraints.Min.X = gtx.Constraints.Max.X
						return lbl.Layout(gtx)
					}),
				)
			})
		}),
	)
}

// layoutViewToggle draws Table and Factors mode pills
func (p *veteranPage) layoutViewToggle(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	gap := gtx.Dp(filterGap)
	var size image.Point
	for mode := range veteranViewCount {
		var hl highlightColors
		if mode == p.viewMode {
			hl = selectionHighlight
		}
		offset := op.Offset(image.Pt(size.X, 0)).Push(gtx.Ops)
		dims := layoutPill(gtx, theme, &p.viewButtons[mode], veteranViewLabels[mode], hl)
		offset.Pop()
		size.X += dims.Size.X + gap
		size.Y = max(size.Y, dims.Size.Y)
	}
	size.X = max(size.X-gap, 0)
	return layout.Dimensions{Size: size}
}

// layoutFactorList draws the filtered veterans' factor chips centered in the content width
func (p *veteranPage) layoutFactorList(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	available := gtx.Constraints.Max.X
	p.width = steppedWidth(p.width, available)
	defer op.Offset(image.Pt((available-p.width)/2, 0)).Push(gtx.Ops).Pop()
	gtx.Constraints.Min.X = p.width
	gtx.Constraints.Max.X = p.width
	list := material.List(theme, &p.list)
	styleScrollbar(&list.ScrollbarStyle)
	dims := list.Layout(gtx, len(p.shown),
		func(gtx layout.Context, row int) layout.Dimensions {
			return p.layoutVeteran(gtx, theme, &p.roster[p.shown[row]])
		},
	)
	dims.Size.X = available
	return dims
}

// steppedWidth keeps width within the content width bounds of available. A width outside the
// bounds moves to the opposite bound, so the chip rows reflow in steps, not at every resize.
func steppedWidth(width, available int) int {
	switch {
	case width*100 < available*contentMinPercent:
		return available * contentMaxPercent / 100
	case width*100 > available*contentMaxPercent:
		return available * contentMinPercent / 100
	}
	return width
}

// layoutVeteran draws a compact metadata header and the non-empty chip rows of entry above a divider
func (p *veteranPage) layoutVeteran(gtx layout.Context, theme *material.Theme, entry *rosterEntry) layout.Dimensions {
	v := entry.vetIndex
	padding, gap := gtx.Dp(veteranPadding), gtx.Dp(chipGap)
	width := gtx.Constraints.Max.X
	y := padding

	// Compact 1-line metadata header: Name · #ID · Rank · TT status · Stats
	ttTag := ""
	switch entry.ttStatus {
	case ttStatusFielded:
		ttTag = fmt.Sprintf(" · TT %s", entry.inTTCategory)
	case ttStatusHistory:
		ttTag = fmt.Sprintf(" · Hist %s", entry.inTTCategory)
	}
	c := &entry.contestant
	metaText := fmt.Sprintf("#%d · Rank %d%s · %d/%d/%d/%d/%d · %s",
		entry.id, entry.rankScore, ttTag,
		c.Speed, c.Stamina, c.Power, c.Guts, c.Wit,
		races.RunStyle(c.RunningStyle).String(),
	)
	offset := op.Offset(image.Pt(0, y)).Push(gtx.Ops)
	headerDims := layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			lbl := textLabel(theme, textSize, entry.name, colorTextBright)
			lbl.Font.Weight = font.SemiBold
			return lbl.Layout(gtx)
		}),
		layout.Rigid(layout.Spacer{Width: toolbarLabelGap}.Layout),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			lbl := textLabel(theme, smallTextSize, metaText, colorTextMuted)
			if entry.ttStatus == ttStatusFielded {
				lbl.Color = colorAccentBright
			}
			return lbl.Layout(gtx)
		}),
	)
	offset.Pop()
	y += headerDims.Size.Y + gap

	for row := range factorRowCount {
		start, end := p.chips.row(v, row)
		if start == end {
			continue
		}
		if y > padding+headerDims.Size.Y+gap {
			y += gap
		}
		offset := op.Offset(image.Pt(0, y)).Push(gtx.Ops)
		y += p.layoutChipRow(gtx, theme, start, end)
		offset.Pop()
	}
	y += padding
	separator := image.Rect(0, y, width, y+gtx.Dp(borderWidth))
	fillRect(gtx, colorBorder, separator)
	return layout.Dimensions{Size: image.Pt(width, separator.Max.Y)}
}

// layoutChipRow places chips start through end-1 from left to right, wrapping at the maximum
// width, and returns the row height
func (p *veteranPage) layoutChipRow(gtx layout.Context, theme *material.Theme, start, end int) int {
	gap := gtx.Dp(chipGap)
	maxWidth := gtx.Constraints.Max.X
	gtx.Constraints.Min = image.Point{}
	var x, y, lineHeight int
	for i := start; i < end; i++ {
		macro := op.Record(gtx.Ops)
		size := p.layoutChip(gtx, theme, i)
		chip := macro.Stop()
		if x > 0 && x+size.X > maxWidth {
			x, y, lineHeight = 0, y+lineHeight+gap, 0
		}
		offset := op.Offset(image.Pt(x, y)).Push(gtx.Ops)
		chip.Add(gtx.Ops)
		offset.Pop()
		x += size.X + gap
		lineHeight = max(lineHeight, size.Y)
	}
	return y + lineHeight
}

// layoutChip draws chip i as its name and stars on a rounded background
func (p *veteranPage) layoutChip(gtx layout.Context, theme *material.Theme, i int) image.Point {
	paddingX, paddingY := gtx.Dp(chipPaddingX), gtx.Dp(chipPaddingY)

	name := textLabel(theme, textSize, p.chips.names[i], factorColors[p.chips.kinds[i]])
	starColor := colorFactorOwnStars
	if p.chips.inherited[i] {
		starColor = colorFactorParentStar
	}
	stars := textLabel(theme, textSize, p.chips.stars[i], starColor)

	macro := op.Record(gtx.Ops)
	nameDims := name.Layout(gtx)
	starsOffset := op.Offset(image.Pt(nameDims.Size.X, 0)).Push(gtx.Ops)
	starsDims := stars.Layout(gtx)
	starsOffset.Pop()
	text := macro.Stop()

	size := image.Pt(
		nameDims.Size.X+starsDims.Size.X+2*paddingX,
		max(nameDims.Size.Y, starsDims.Size.Y)+2*paddingY,
	)
	background := clip.UniformRRect(image.Rectangle{Max: size}, size.Y/2)
	paint.FillShape(gtx.Ops, colorFactorBackground, background.Op(gtx.Ops))
	offset := op.Offset(image.Pt(paddingX, paddingY)).Push(gtx.Ops)
	text.Add(gtx.Ops)
	offset.Pop()
	return size
}

// selectedVeteranIDs returns the currently selected and compared IDs (unused helper guard)
func (p *veteranPage) hasVeteran(id int) bool {
	return slices.ContainsFunc(p.roster, func(e rosterEntry) bool { return e.id == id })
}
