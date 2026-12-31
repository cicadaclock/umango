package ui

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"slices"
	"strconv"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"github.com/cicadaclock/umango/internal/racesim"
)

const (
	// Most and fewest buckets that a score or delta chart divides its range into
	h2hcMaxBuckets = 28
	h2hcMinBuckets = 4
	// Places in a team trial race
	h2hcPlaceCount = 12

	h2hcScoreTitle     = "Score"
	h2hcDeltaTitle     = "Score difference (A − B)"
	h2hcPlaceTitle     = "Finishing place"
	h2hcDeltaShareName = "% of trials"
	h2hcPlaceShareName = "% of races"

	h2hcMarkerGap     = unit.Dp(3)
	h2hcMarkerLift    = unit.Dp(2)
	h2hcZeroLineWidth = unit.Dp(2)
	h2hcSplitHeight   = unit.Dp(10)
	h2hcSplitRadius   = unit.Dp(3)
	h2hcInnerBarGap   = unit.Dp(2)

	h2hbValueSample = "-00,000"
	h2hbDeltaHeader = "Δ (A−B)"
	h2hbTotalName   = "Total (Raw TT)"
)

var (
	// Bucket widths in points, from which a chart takes the finest that fits h2hcMaxBuckets
	h2hcBucketWidths = [...]int{500, 1000, 2000, 2500, 5000, 10000, 20000, 25000, 50000, 100000}
	// Mean markers, dimmer than the bars they cross, and the brighter blue of a hovered blue bar
	h2hcMeanA       = rgb(0xa6460f)
	h2hcMeanB       = rgb(0x3a78b5)
	h2hcCompareHigh = rgb(0x88c8ff)
	// Names of the score categories, by H2HScore constant
	h2hbCategoryNames = [racesim.H2HScoreCategories]string{
		racesim.H2HScorePlace:       "Placement",
		racesim.H2HScoreMargin:      "Winning Margin",
		racesim.H2HScoreTargetTime:  "Target Time",
		racesim.H2HScoreLongShot:    "Long Shot",
		racesim.H2HScoreUniqueSkill: "Unique Skill",
		racesim.H2HScoreRareSkill:   "Rare / Evolved",
		racesim.H2HScoreNormalSkill: "Normal Skills",
		racesim.H2HScoreStrongStart: "Strong Start",
		racesim.H2HScorePositioning: "Positioning",
		racesim.H2HScoreRushed:      "Rushed",
	}
)

// h2hcHover tracks the pointer over the plot of a chart
type h2hcHover struct {
	// Pointer position, valid while hovering
	pointer  f32.Point
	hovering bool
}

// update reads the pointer events of tag
func (h *h2hcHover) update(gtx layout.Context, tag event.Tag) {
	for {
		e, ok := gtx.Event(pointer.Filter{
			Target: tag,
			Kinds:  pointer.Enter | pointer.Move | pointer.Leave,
		})
		if !ok {
			return
		}
		if e, ok := e.(pointer.Event); ok {
			h.hovering = e.Kind == pointer.Enter || e.Kind == pointer.Move
			h.pointer = e.Position
		}
	}
}

// column returns which of n equal columns of the plot the pointer is over, or -1
func (h *h2hcHover) column(plot image.Rectangle, n int) int {
	x, y := int(h.pointer.X)-plot.Min.X, int(h.pointer.Y)
	if !h.hovering || x < 0 || x >= plot.Dx() || y < plot.Min.Y || y >= plot.Max.Y {
		return -1
	}
	return x * n / plot.Dx()
}

// floorDiv returns a / b rounded toward negative infinity, for b > 0
func floorDiv(a, b int) int {
	if a < 0 && a%b != 0 {
		return a/b - 1
	}
	return a / b
}

// h2hcBuckets returns the lower bound, width and count of the buckets that hold lowest to highest,
// aligned to multiples of the width
func h2hcBuckets(lowest, highest int) (lo, width, n int) {
	for _, width = range h2hcBucketWidths {
		if floorDiv(highest, width)-floorDiv(lowest, width)+1 <= h2hcMaxBuckets {
			break
		}
	}
	first, last := floorDiv(lowest, width), floorDiv(highest, width)
	for last-first+1 < h2hcMinBuckets {
		first--
		last++
	}
	return first * width, width, last - first + 1
}

// h2hcInt formats v with thousands separators
func h2hcInt(v int) string {
	s := strconv.Itoa(max(v, -v))
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if v < 0 {
		return "-" + s
	}
	return s
}

// h2hcSigned formats v with a sign unless it is 0
func h2hcSigned(v int) string {
	if v > 0 {
		return "+" + h2hcInt(v)
	}
	return h2hcInt(v)
}

// h2hcK formats points in thousands, such as 24k or 2.5k, with a plus sign on positive values
// when signed
func h2hcK(v int, signed bool) string {
	if v == 0 {
		return "0"
	}
	s := strconv.FormatFloat(float64(v)/1000, 'f', -1, 64) + "k"
	if signed && v > 0 {
		return "+" + s
	}
	return s
}

// h2hcShare returns count as a percentage of total
func h2hcShare(count, total int) float64 {
	return 100 * float64(count) / float64(total)
}

// h2hcShareAxis returns the axis of shares in tenths of a percent that fits the largest count
func h2hcShareAxis(maxCount, total int) histogramAxis {
	permille := (maxCount*100*permillePerPercent + total - 1) / total
	return newHistogramAxis(permille+permillePerPercent, formatPermille)
}

// h2hcBarTop returns the top of a bar of count races out of total
func h2hcBarTop(plot image.Rectangle, axis histogramAxis, count, total int) int {
	height := float64(count) * 100 * permillePerPercent * float64(plot.Dy()) / (float64(total) * float64(axis.span))
	return plot.Max.Y - int(height+0.5)
}

// h2hcPlot returns the plot area of a chart that fills size
func h2hcPlot(gtx layout.Context, size image.Point) image.Rectangle {
	return image.Rect(
		gtx.Dp(plotMarginLeft), gtx.Dp(plotMarginTop),
		size.X-gtx.Dp(plotMarginRight), size.Y-gtx.Dp(plotMarginBottom),
	)
}

// h2hcDrawGrid draws the share gridlines and labels, the vertical axis title and the baseline
func h2hcDrawGrid(gtx layout.Context, theme *material.Theme, plot image.Rectangle, axis histogramAxis, title string) {
	line, tick := gtx.Dp(borderWidth), gtx.Dp(tickLength)
	stride := axis.labelStride(plot.Dy(), 2*measureLabel(gtx, axisLabel(theme, "0")).Y)
	for i, v := range axis.ticks {
		if i%stride != 0 {
			continue
		}
		y := plot.Max.Y - axis.offset(v, plot.Dy())
		if v > 0 {
			fillRect(gtx, colorGridLine, image.Rect(plot.Min.X, y, plot.Max.X, y+line))
		}
		drawLabel(gtx, axisLabel(theme, axis.labels[i]), image.Pt(plot.Min.X-2*tick, y), 1, 0.5)
	}
	fillRect(gtx, colorBorderStrong, image.Rect(plot.Min.X, plot.Max.Y, plot.Max.X, plot.Max.Y+line))
	drawVerticalLabel(gtx, axisTitle(theme, title), image.Pt(gtx.Dp(countTitleCenter), (plot.Min.Y+plot.Max.Y)/2))
}

// h2hcDrawBoundaryAxis draws ticks at the n+1 bucket boundaries, labels every stride-th starting
// from the boundary anchor, and the horizontal axis title
func h2hcDrawBoundaryAxis(
	gtx layout.Context,
	theme *material.Theme,
	size image.Point,
	plot image.Rectangle,
	labels []string,
	anchor int,
	title string,
) {
	line, tick := gtx.Dp(borderWidth), gtx.Dp(tickLength)
	n := len(labels) - 1
	widest := slices.MaxFunc(labels, func(a, b string) int { return len(a) - len(b) })
	spacing := max(plot.Dx()/n, 1)
	stride := max((measureLabel(gtx, axisLabel(theme, widest)).X+4*tick+spacing-1)/spacing, 1)
	for i, label := range labels {
		x := plot.Min.X + i*plot.Dx()/n
		fillRect(gtx, colorBorderStrong, image.Rect(x, plot.Max.Y, x+line, plot.Max.Y+tick))
		if (i-anchor)%stride == 0 {
			drawLabel(gtx, axisLabel(theme, label), image.Pt(x, plot.Max.Y+tick), 0.5, 0)
		}
	}
	drawLabel(gtx, axisTitle(theme, title), image.Pt((plot.Min.X+plot.Max.X)/2, size.Y-gtx.Dp(scoreTitleInset)), 0.5, 1)
}

// h2hcDrawMarker draws a vertical line at x with a caption above the plot, on the right of the
// line when side is 1 and on its left when side is -1
func h2hcDrawMarker(
	gtx layout.Context,
	theme *material.Theme,
	plot image.Rectangle,
	x, side int,
	lineColor, textColor color.NRGBA,
	caption string,
) {
	fillRect(gtx, lineColor, image.Rect(x, plot.Min.Y, x+gtx.Dp(borderWidth), plot.Max.Y))
	label := textLabel(theme, captionTextSize, caption, textColor)
	label.Font.Weight = font.SemiBold
	drawLabel(gtx, label, image.Pt(x+side*gtx.Dp(h2hcMarkerGap), plot.Min.Y-gtx.Dp(h2hcMarkerLift)), float32(1-side)/2, 1)
}

// h2hcDrawTooltip draws a tooltip of lines above top, centered on column and kept within the plot
// width. The second and third lines are led by swatches unless transparent.
func h2hcDrawTooltip(
	gtx layout.Context,
	theme *material.Theme,
	plot, column image.Rectangle,
	top int,
	lines [3]string,
	swatches [2]color.NRGBA,
) {
	title := textLabel(theme, smallTextSize, lines[0], colorText)
	title.Font.Weight = font.SemiBold
	macro := op.Record(gtx.Ops)
	textDims := layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(title.Layout),
		layout.Rigid(tooltipLine(theme, lines[1], swatches[0])),
		layout.Rigid(tooltipLine(theme, lines[2], swatches[1])),
	)
	text := macro.Stop()

	paddingX, paddingY := gtx.Dp(tooltipPaddingX), gtx.Dp(tooltipPaddingY)
	box := image.Rectangle{Max: textDims.Size.Add(image.Pt(2*paddingX, 2*paddingY))}
	origin := image.Pt(
		min(max((column.Min.X+column.Max.X-box.Dx())/2, plot.Min.X), max(plot.Max.X-box.Dx(), plot.Min.X)),
		max(top-gtx.Dp(tooltipLift)-box.Dy(), 0),
	)
	defer op.Offset(origin).Push(gtx.Ops).Pop()
	radius := gtx.Dp(controlRadius)
	paint.FillShape(gtx.Ops, colorTooltip, clip.UniformRRect(box, radius).Op(gtx.Ops))
	strokeRRect(gtx, colorBorderStrong, box, radius)
	defer op.Offset(image.Pt(paddingX, paddingY)).Push(gtx.Ops).Pop()
	text.Add(gtx.Ops)
}

// h2hcDrawBars fills the bars of rects with c, rounded at the top
func h2hcDrawBars(gtx layout.Context, c color.NRGBA, bars []image.Rectangle) {
	radius := float32(gtx.Dp(barRadius))
	var path clip.Path
	path.Begin(gtx.Ops)
	for _, bar := range bars {
		appendBar(&path, bar, 0, radius)
	}
	paint.FillShape(gtx.Ops, c, clip.Outline{Path: path.End()}.Op())
}

// h2hScoreChart overlays the score distributions of two contestants as shares of their own races
type h2hScoreChart struct {
	h2hcHover
	// Lowest bucket bound and bucket width in points
	lo, width int
	// Races by bucket, and races at or above the start of each bucket
	countsA, countsB   []int
	atLeastA, atLeastB []int
	totalA, totalB     int
	meanA, meanB       float64
	axis               histogramAxis
	// Bucket boundary labels
	labels []string
	// Bucket that tipLines describe, -1 for none
	tipBucket int
	tipLines  [3]string
}

// newH2HScoreChart buckets the scores of both contestants onto one shared axis
func newH2HScoreChart(scoresA, scoresB []int, meanA, meanB float64, nameA, nameB string) h2hScoreChart {
	lo, width, n := h2hcBuckets(
		min(slices.Min(scoresA), slices.Min(scoresB)),
		max(slices.Max(scoresA), slices.Max(scoresB)),
	)
	c := h2hScoreChart{
		lo:        lo,
		width:     width,
		countsA:   make([]int, n),
		countsB:   make([]int, n),
		atLeastA:  make([]int, n),
		atLeastB:  make([]int, n),
		totalA:    len(scoresA),
		totalB:    len(scoresB),
		meanA:     meanA,
		meanB:     meanB,
		labels:    make([]string, n+1),
		tipBucket: -1,
	}
	for _, s := range scoresA {
		c.countsA[(s-lo)/width]++
	}
	for _, s := range scoresB {
		c.countsB[(s-lo)/width]++
	}
	for i := n - 1; i >= 0; i-- {
		c.atLeastA[i], c.atLeastB[i] = c.countsA[i], c.countsB[i]
		if i < n-1 {
			c.atLeastA[i] += c.atLeastA[i+1]
			c.atLeastB[i] += c.atLeastB[i+1]
		}
	}
	for i := range c.labels {
		c.labels[i] = h2hcK(lo+i*width, false)
	}
	c.axis = newHistogramAxis(
		max(
			(slices.Max(c.countsA)*100*permillePerPercent+c.totalA-1)/c.totalA,
			(slices.Max(c.countsB)*100*permillePerPercent+c.totalB-1)/c.totalB,
		)+permillePerPercent,
		formatPermille,
	)
	return c
}

// layout draws the bars of A, the outline of B, the mean markers and the tooltip of the bucket
// under the pointer
func (c *h2hScoreChart) layout(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	c.update(gtx, c)
	size := gtx.Constraints.Max
	plot := h2hcPlot(gtx, size)
	if plot.Dx() <= 0 || plot.Dy() <= 0 {
		return layout.Dimensions{Size: size}
	}
	gtx.Constraints.Min = image.Point{}

	n := len(c.countsA)
	column := func(i int) image.Rectangle {
		return image.Rect(plot.Min.X+i*plot.Dx()/n, plot.Min.Y, plot.Min.X+(i+1)*plot.Dx()/n, plot.Max.Y)
	}
	hovered := c.column(plot, n)
	if hovered >= 0 && c.countsA[hovered]+c.countsB[hovered] == 0 {
		hovered = -1
	}
	if hovered >= 0 {
		fillRect(gtx, colorHoverColumn, column(hovered))
	}
	h2hcDrawGrid(gtx, theme, plot, c.axis, shareAxisTitle)

	gap, radius := float32(gtx.Dp(barGap)), float32(gtx.Dp(barRadius))
	barA := func(i int) image.Rectangle {
		bar := column(i)
		bar.Min.Y = h2hcBarTop(plot, c.axis, c.countsA[i], c.totalA)
		return bar
	}
	var path clip.Path
	path.Begin(gtx.Ops)
	for i := range n {
		if c.countsA[i] > 0 {
			appendBar(&path, barA(i), gap, radius)
		}
	}
	bars := clip.Outline{Path: path.End()}.Op().Push(gtx.Ops)
	paint.LinearGradientOp{
		Stop1:  f32.Pt(0, float32(plot.Min.Y)),
		Color1: colorBarTop,
		Stop2:  f32.Pt(0, float32(plot.Max.Y)),
		Color2: colorBarBase,
	}.Add(gtx.Ops)
	paint.PaintOp{}.Add(gtx.Ops)
	bars.Pop()
	if hovered >= 0 && c.countsA[hovered] > 0 {
		path.Begin(gtx.Ops)
		appendBar(&path, barA(hovered), gap, radius)
		paint.FillShape(gtx.Ops, colorAccentBright, clip.Outline{Path: path.End()}.Op())
	}

	// B is traced from its first to its last nonempty bucket as pixel aligned rectangles
	width := gtx.Dp(outlineWidth)
	segment := func(from, to image.Point) {
		r := image.Rectangle{Min: from, Max: to}.Canon()
		fillRect(gtx, colorCompare, image.Rectangle{
			Min: r.Min.Sub(image.Pt(width/2, width/2)),
			Max: r.Max.Sub(image.Pt(width/2, width/2)).Add(image.Pt(width, width)),
		})
	}
	first := slices.IndexFunc(c.countsB, func(v int) bool { return v > 0 })
	last := first
	for i, count := range c.countsB {
		if count > 0 {
			last = i
		}
	}
	edge := plot.Max.Y
	for i := first; i <= last; i++ {
		col := column(i)
		y := h2hcBarTop(plot, c.axis, c.countsB[i], c.totalB)
		segment(image.Pt(col.Min.X, edge), image.Pt(col.Min.X, y))
		segment(image.Pt(col.Min.X, y), image.Pt(col.Max.X, y))
		edge = y
		if i == last {
			segment(image.Pt(col.Max.X, y), image.Pt(col.Max.X, plot.Max.Y))
		}
	}

	xA := plot.Min.X + int((c.meanA-float64(c.lo))/float64(n*c.width)*float64(plot.Dx())+0.5)
	xB := plot.Min.X + int((c.meanB-float64(c.lo))/float64(n*c.width)*float64(plot.Dx())+0.5)
	sideA := 1
	if xA <= xB {
		sideA = -1
	}
	h2hcDrawMarker(gtx, theme, plot, xA, sideA, h2hcMeanA, colorAccentBright, "μA "+h2hcInt(int(math.Round(c.meanA))))
	h2hcDrawMarker(gtx, theme, plot, xB, -sideA, h2hcMeanB, h2hcCompareHigh, "μB "+h2hcInt(int(math.Round(c.meanB))))

	h2hcDrawBoundaryAxis(gtx, theme, size, plot, c.labels, 0, h2hcScoreTitle)
	if hovered >= 0 {
		if hovered != c.tipBucket {
			c.tipBucket = hovered
			start := c.lo + hovered*c.width
			c.tipLines = [3]string{
				h2hcK(start, false) + " – " + h2hcK(start+c.width, false),
				fmt.Sprintf("A: %.1f%% (%s) · %.1f%% ≥ %s",
					h2hcShare(c.countsA[hovered], c.totalA), h2hcInt(c.countsA[hovered]),
					h2hcShare(c.atLeastA[hovered], c.totalA), h2hcK(start, false)),
				fmt.Sprintf("B: %.1f%% (%s) · %.1f%% ≥ %s",
					h2hcShare(c.countsB[hovered], c.totalB), h2hcInt(c.countsB[hovered]),
					h2hcShare(c.atLeastB[hovered], c.totalB), h2hcK(start, false)),
			}
		}
		top := min(
			h2hcBarTop(plot, c.axis, c.countsA[hovered], c.totalA),
			h2hcBarTop(plot, c.axis, c.countsB[hovered], c.totalB),
		)
		h2hcDrawTooltip(gtx, theme, plot, column(hovered), top, c.tipLines, [2]color.NRGBA{colorAccent, colorCompare})
	}

	area := clip.Rect(plot).Push(gtx.Ops)
	event.Op(gtx.Ops, c)
	area.Pop()
	return layout.Dimensions{Size: size}
}

// h2hDeltaChart shows the distribution of the paired score difference A minus B around 0
type h2hDeltaChart struct {
	h2hcHover
	// Lowest bucket bound and bucket width in points
	lo, width int
	counts    []int
	// Every difference in ascending order, from which the lead shares are counted
	sorted    []int
	meanDelta float64
	axis      histogramAxis
	labels    []string
	// Boundary index of 0
	zero int
	// Bucket that tipLines describe, -1 for none
	tipBucket int
	tipLines  [3]string
}

// newH2HDeltaChart buckets the differences so that 0 is a bucket boundary, over the 0.5th to 99.5th
// percentile and 0
func newH2HDeltaChart(deltas []int, meanDelta float64, nameA, nameB string) h2hDeltaChart {
	sorted := slices.Sorted(slices.Values(deltas))
	trim := len(sorted) * 5 / 1000
	lo, width, n := h2hcBuckets(min(sorted[trim], 0), max(sorted[len(sorted)-1-trim], 0))
	c := h2hDeltaChart{
		lo:        lo,
		width:     width,
		counts:    make([]int, n),
		sorted:    sorted,
		meanDelta: meanDelta,
		labels:    make([]string, n+1),
		zero:      -lo / width,
		tipBucket: -1,
	}
	for _, d := range deltas {
		if d >= lo && d < lo+n*width {
			c.counts[(d-lo)/width]++
		}
	}
	for i := range c.labels {
		c.labels[i] = h2hcK(lo+i*width, true)
	}
	c.axis = h2hcShareAxis(slices.Max(c.counts), len(deltas))
	return c
}

// layout draws the bars of the differences with the zero line, the mean marker and the tooltip of
// the bucket under the pointer
func (c *h2hDeltaChart) layout(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	c.update(gtx, c)
	size := gtx.Constraints.Max
	plot := h2hcPlot(gtx, size)
	if plot.Dx() <= 0 || plot.Dy() <= 0 {
		return layout.Dimensions{Size: size}
	}
	gtx.Constraints.Min = image.Point{}

	n, total := len(c.counts), len(c.sorted)
	column := func(i int) image.Rectangle {
		return image.Rect(plot.Min.X+i*plot.Dx()/n, plot.Min.Y, plot.Min.X+(i+1)*plot.Dx()/n, plot.Max.Y)
	}
	hovered := c.column(plot, n)
	if hovered >= 0 && c.counts[hovered] == 0 {
		hovered = -1
	}
	if hovered >= 0 {
		fillRect(gtx, colorHoverColumn, column(hovered))
	}
	h2hcDrawGrid(gtx, theme, plot, c.axis, h2hcDeltaShareName)

	gap, radius := float32(gtx.Dp(barGap)), float32(gtx.Dp(barRadius))
	for i, count := range c.counts {
		if count == 0 {
			continue
		}
		bar := column(i)
		bar.Min.Y = h2hcBarTop(plot, c.axis, count, total)
		fill := colorAccent
		switch {
		case i < c.zero && i == hovered:
			fill = h2hcCompareHigh
		case i < c.zero:
			fill = colorCompare
		case i == hovered:
			fill = colorAccentBright
		}
		var path clip.Path
		path.Begin(gtx.Ops)
		appendBar(&path, bar, gap, radius)
		paint.FillShape(gtx.Ops, fill, clip.Outline{Path: path.End()}.Op())
	}

	zeroWidth := gtx.Dp(h2hcZeroLineWidth)
	zeroX := plot.Min.X + c.zero*plot.Dx()/n
	fillRect(gtx, colorTextMuted, image.Rect(zeroX-zeroWidth/2, plot.Min.Y, zeroX-zeroWidth/2+zeroWidth, plot.Max.Y))
	meanX := plot.Min.X + int((c.meanDelta-float64(c.lo))/float64(n*c.width)*float64(plot.Dx())+0.5)
	side := 1
	if meanX > (plot.Min.X+plot.Max.X)/2 {
		side = -1
	}
	h2hcDrawMarker(gtx, theme, plot, meanX, side, colorText, colorText, "μΔ "+h2hcSigned(int(math.Round(c.meanDelta))))

	h2hcDrawBoundaryAxis(gtx, theme, size, plot, c.labels, c.zero, h2hcDeltaTitle)
	if hovered >= 0 {
		if hovered != c.tipBucket {
			c.tipBucket = hovered
			start := c.lo + hovered*c.width
			end := start + c.width
			lead := fmt.Sprintf("A leads or ties in %.1f%% of trials", h2hcShare(total-c.rank(start), total))
			switch {
			case end == 0:
				lead = fmt.Sprintf("B leads or ties in %.1f%% of trials", h2hcShare(c.rank(end+1), total))
			case end <= 0:
				lead = fmt.Sprintf("B leads by ≥ %s in %.1f%% of trials", h2hcK(-end, false), h2hcShare(c.rank(end+1), total))
			case start > 0:
				lead = fmt.Sprintf("A leads by ≥ %s in %.1f%% of trials", h2hcK(start, true), h2hcShare(total-c.rank(start), total))
			}
			c.tipLines = [3]string{
				h2hcK(start, true) + " to " + h2hcK(end, true),
				fmt.Sprintf("%s trials (%.1f%%)", h2hcInt(c.counts[hovered]), h2hcShare(c.counts[hovered], total)),
				lead,
			}
		}
		h2hcDrawTooltip(gtx, theme, plot, column(hovered), h2hcBarTop(plot, c.axis, c.counts[hovered], total), c.tipLines, [2]color.NRGBA{})
	}

	area := clip.Rect(plot).Push(gtx.Ops)
	event.Op(gtx.Ops, c)
	area.Pop()
	return layout.Dimensions{Size: size}
}

// rank returns how many differences are below v
func (c *h2hDeltaChart) rank(v int) int {
	i, _ := slices.BinarySearch(c.sorted, v)
	return i
}

// h2hPlacementChart compares how often two contestants finish at each place
type h2hPlacementChart struct {
	h2hcHover
	// Races by contestant and place
	counts [2][h2hcPlaceCount]int
	total  int
	axis   histogramAxis
	labels [h2hcPlaceCount]string
	// Place that tipLines describe, -1 for none
	tipPlace int
	tipLines [3]string
}

// h2hcOrdinal returns place n counted from 1 as 1st, 2nd, 3rd, 4th ...
func h2hcOrdinal(n int) string {
	switch {
	case n%100 >= 11 && n%100 <= 13:
		return strconv.Itoa(n) + "th"
	case n%10 == 1:
		return strconv.Itoa(n) + "st"
	case n%10 == 2:
		return strconv.Itoa(n) + "nd"
	case n%10 == 3:
		return strconv.Itoa(n) + "rd"
	}
	return strconv.Itoa(n) + "th"
}

// newH2HPlacementChart fits the axis to the more frequent contestant
func newH2HPlacementChart(placesA, placesB [12]int, total int, nameA, nameB string) h2hPlacementChart {
	c := h2hPlacementChart{
		counts:   [2][h2hcPlaceCount]int{placesA, placesB},
		total:    total,
		axis:     h2hcShareAxis(max(slices.Max(placesA[:]), slices.Max(placesB[:])), total),
		tipPlace: -1,
	}
	for i := range c.labels {
		c.labels[i] = h2hcOrdinal(i + 1)
	}
	return c
}

// layout draws two bars per place with a legend and the tooltip of the place under the pointer
func (c *h2hPlacementChart) layout(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	c.update(gtx, c)
	size := gtx.Constraints.Max
	plot := h2hcPlot(gtx, size)
	if plot.Dx() <= 0 || plot.Dy() <= 0 {
		return layout.Dimensions{Size: size}
	}
	gtx.Constraints.Min = image.Point{}

	column := func(i int) image.Rectangle {
		return image.Rect(
			plot.Min.X+i*plot.Dx()/h2hcPlaceCount, plot.Min.Y,
			plot.Min.X+(i+1)*plot.Dx()/h2hcPlaceCount, plot.Max.Y,
		)
	}
	hovered := c.column(plot, h2hcPlaceCount)
	if hovered >= 0 {
		fillRect(gtx, colorHoverColumn, column(hovered))
	}
	h2hcDrawGrid(gtx, theme, plot, c.axis, h2hcPlaceShareName)

	var bars [2][h2hcPlaceCount]image.Rectangle
	inner := gtx.Dp(h2hcInnerBarGap)
	for i := range h2hcPlaceCount {
		col := column(i)
		pad := col.Dx() / 6
		barWidth := max((col.Dx()-2*pad-inner)/2, 1)
		for side := range bars {
			left := col.Min.X + pad + side*(barWidth+inner)
			bars[side][i] = image.Rect(
				left, h2hcBarTop(plot, c.axis, c.counts[side][i], c.total), left+barWidth, plot.Max.Y,
			)
		}
	}
	h2hcDrawBars(gtx, colorAccent, bars[0][:])
	h2hcDrawBars(gtx, colorCompare, bars[1][:])

	tick := gtx.Dp(tickLength)
	for i, label := range c.labels {
		col := column(i)
		drawLabel(gtx, axisLabel(theme, label), image.Pt((col.Min.X+col.Max.X)/2, plot.Max.Y+tick), 0.5, 0)
	}
	drawLabel(gtx, axisTitle(theme, h2hcPlaceTitle), image.Pt((plot.Min.X+plot.Max.X)/2, size.Y-gtx.Dp(scoreTitleInset)), 0.5, 1)

	side, centerY := gtx.Dp(swatchSize), plot.Min.Y/2
	x := plot.Max.X
	for i := 1; i >= 0; i-- {
		label := textLabel(theme, captionTextSize, string(rune('A'+i)), colorText)
		drawLabel(gtx, label, image.Pt(x, centerY), 1, 0.5)
		x -= measureLabel(gtx, label).X + gtx.Dp(swatchGap)
		swatch := image.Rect(x-side, centerY-side/2, x, centerY-side/2+side)
		paint.FillShape(gtx.Ops, [2]color.NRGBA{colorAccent, colorCompare}[i], clip.UniformRRect(swatch, gtx.Dp(barRadius)).Op(gtx.Ops))
		x -= side + 3*gtx.Dp(swatchGap)
	}

	if hovered >= 0 {
		if hovered != c.tipPlace {
			c.tipPlace = hovered
			a, b := c.counts[0][hovered], c.counts[1][hovered]
			c.tipLines = [3]string{
				c.labels[hovered] + " Place",
				fmt.Sprintf("A: %.1f%% (%s)", h2hcShare(a, c.total), h2hcInt(a)),
				fmt.Sprintf("B: %.1f%% (%s) · Δ %+.1f%%", h2hcShare(b, c.total), h2hcInt(b), h2hcShare(a-b, c.total)),
			}
		}
		top := min(bars[0][hovered].Min.Y, bars[1][hovered].Min.Y)
		h2hcDrawTooltip(gtx, theme, plot, column(hovered), top, c.tipLines, [2]color.NRGBA{colorAccent, colorCompare})
	}

	area := clip.Rect(plot).Push(gtx.Ops)
	event.Op(gtx.Ops, c)
	area.Pop()
	return layout.Dimensions{Size: size}
}

// layoutH2HSplitBar draws a bar split by the shares of races that A wins, ties and B wins
func layoutH2HSplitBar(gtx layout.Context, theme *material.Theme, aRate, tieRate, bRate float64) layout.Dimensions {
	size := image.Pt(gtx.Constraints.Max.X, gtx.Dp(h2hcSplitHeight))
	defer clip.UniformRRect(image.Rectangle{Max: size}, gtx.Dp(h2hcSplitRadius)).Push(gtx.Ops).Pop()
	aEnd := int(aRate*float64(size.X) + 0.5)
	bStart := size.X - int(bRate*float64(size.X)+0.5)
	fillRect(gtx, colorBorderStrong, image.Rect(0, 0, size.X, size.Y))
	fillRect(gtx, colorAccent, image.Rect(0, 0, aEnd, size.Y))
	fillRect(gtx, colorCompare, image.Rect(bStart, 0, size.X, size.Y))
	return layout.Dimensions{Size: size}
}

// h2hBreakdownRow is one line of the score breakdown
type h2hBreakdownRow struct {
	name, a, b, delta string
	deltaValue        float64
	deltaColor        color.NRGBA
	total             bool
}

// newH2HBreakdownRow formats the average points of A and B in a category
func newH2HBreakdownRow(name string, a, b float64, total bool) h2hBreakdownRow {
	delta := a - b
	row := h2hBreakdownRow{
		name:       name,
		a:          h2hcInt(int(math.Round(a))),
		b:          h2hcInt(int(math.Round(b))),
		delta:      h2hcSigned(int(math.Round(delta))),
		deltaValue: delta,
		deltaColor: colorTextMuted,
		total:      total,
	}
	switch {
	case delta > 0.5:
		row.deltaColor = colorAccent
	case delta < -0.5:
		row.deltaColor = colorCompare
	}
	return row
}

// h2hBreakdownView lists the average points of two contestants in each score category with a bar
// of their difference
type h2hBreakdownView struct {
	rows  []h2hBreakdownRow
	total h2hBreakdownRow
	// Largest difference of a category, which a full half bar represents
	maxDelta float64
	list     widget.List
	// Column widths in pixels, measured at fitMetric
	fitMetric        unit.Metric
	nameWidth, value int
}

// newH2HBreakdownView lists the categories in which either contestant earns points
func newH2HBreakdownView(statsA, statsB racesim.H2HScoreStats) h2hBreakdownView {
	v := h2hBreakdownView{
		maxDelta: 1,
		total:    newH2HBreakdownRow(h2hbTotalName, statsA.Mean, statsB.Mean, true),
		list:     widget.List{List: layout.List{Axis: layout.Vertical}},
	}
	for k, name := range h2hbCategoryNames {
		a, b := statsA.Breakdown[k], statsB.Breakdown[k]
		v.maxDelta = max(v.maxDelta, math.Abs(a-b))
		if math.Abs(a) >= 0.05 || math.Abs(b) >= 0.05 {
			v.rows = append(v.rows, newH2HBreakdownRow(name, a, b, false))
		}
	}
	return v
}

// h2hbLabel returns the style of a breakdown cell
func h2hbLabel(theme *material.Theme, s string, c color.NRGBA, bold bool) material.LabelStyle {
	label := textLabel(theme, smallTextSize, s, c)
	if bold {
		label.Font.Weight = font.Bold
	}
	return label
}

// h2hbHeader returns the style of a header cell
func h2hbHeader(theme *material.Theme, s string, c color.NRGBA) material.LabelStyle {
	label := textLabel(theme, captionTextSize, s, c)
	label.Font.Weight = font.SemiBold
	return label
}

// fit sizes the name column to the widest name and the value columns to their widest text
func (v *h2hBreakdownView) fit(gtx layout.Context, theme *material.Theme) {
	gtx.Constraints = layout.Constraints{Max: image.Pt(math.MaxInt32, math.MaxInt32)}
	v.fitMetric = gtx.Metric
	v.nameWidth = measureLabel(gtx, h2hbLabel(theme, v.total.name, colorText, true)).X
	for i := range v.rows {
		v.nameWidth = max(v.nameWidth, measureLabel(gtx, h2hbLabel(theme, v.rows[i].name, colorText, false)).X)
	}
	v.value = max(
		measureLabel(gtx, h2hbLabel(theme, h2hbValueSample, colorText, true)).X,
		measureLabel(gtx, h2hbHeader(theme, h2hbDeltaHeader, colorTextMuted)).X,
	)
}

// columns returns the right edges of the A, B and difference columns and the bounds of the impact
// column of a row width pixels wide
func (v *h2hBreakdownView) columns(gtx layout.Context, width int) (aRight, bRight, dRight, impactMin, impactMax int) {
	edge, gap := gtx.Dp(tableCellPadding), 2*gtx.Dp(breakdownColumnGap)
	aRight = edge + v.nameWidth + gap + v.value
	bRight = aRight + gap + v.value
	dRight = bRight + gap + v.value
	return aRight, bRight, dRight, dRight + gap, width - edge
}

// layout draws a header, the listed categories in a scrolling list and the total row beneath
func (v *h2hBreakdownView) layout(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	if gtx.Metric != v.fitMetric {
		v.fit(gtx, theme)
	}
	gtx.Constraints.Min = image.Point{}
	width := gtx.Constraints.Max.X
	line := gtx.Dp(borderWidth)
	rowHeight := gtx.Dp(breakdownLineHeight) + 2*gtx.Dp(breakdownRowPadding)
	listHeight := min(len(v.rows)*rowHeight, max(gtx.Constraints.Max.Y-2*(rowHeight+line), 0))

	edge := gtx.Dp(tableCellPadding)
	aRight, bRight, dRight, impactMin, impactMax := v.columns(gtx, width)
	centerY := rowHeight / 2
	drawLabel(gtx, h2hbHeader(theme, "Category", colorTextMuted), image.Pt(edge, centerY), 0, 0.5)
	drawLabel(gtx, h2hbHeader(theme, "Uma A", colorAccent), image.Pt(aRight, centerY), 1, 0.5)
	drawLabel(gtx, h2hbHeader(theme, "Uma B", colorCompare), image.Pt(bRight, centerY), 1, 0.5)
	drawLabel(gtx, h2hbHeader(theme, h2hbDeltaHeader, colorTextMuted), image.Pt(dRight, centerY), 1, 0.5)
	drawLabel(gtx, h2hbHeader(theme, "Impact", colorTextMuted), image.Pt((impactMin+impactMax)/2, centerY), 0.5, 0.5)
	fillRect(gtx, colorBorder, image.Rect(0, rowHeight, width, rowHeight+line))

	stack := op.Offset(image.Pt(0, rowHeight+line)).Push(gtx.Ops)
	listGtx := gtx
	listGtx.Constraints.Max.Y = listHeight
	list := material.List(theme, &v.list)
	// The thumb fits in the right padding, so rows keep the full width
	list.AnchorStrategy = material.Overlay
	styleScrollbar(&list.ScrollbarStyle)
	list.Layout(listGtx, len(v.rows), func(gtx layout.Context, i int) layout.Dimensions {
		return v.layoutRow(gtx, theme, &v.rows[i], width, rowHeight)
	})
	stack.Pop()

	top := rowHeight + line + listHeight
	stack = op.Offset(image.Pt(0, top)).Push(gtx.Ops)
	fillRect(gtx, colorBorderStrong, image.Rect(0, 0, width, line))
	offset := op.Offset(image.Pt(0, line)).Push(gtx.Ops)
	v.layoutRow(gtx, theme, &v.total, width, rowHeight)
	offset.Pop()
	stack.Pop()
	return layout.Dimensions{Size: image.Pt(width, top+line+rowHeight)}
}

// layoutRow draws a category with its average points, their difference and the difference bar
func (v *h2hBreakdownView) layoutRow(
	gtx layout.Context,
	theme *material.Theme,
	row *h2hBreakdownRow,
	width, rowHeight int,
) layout.Dimensions {
	edge, line := gtx.Dp(tableCellPadding), gtx.Dp(borderWidth)
	aRight, bRight, dRight, impactMin, impactMax := v.columns(gtx, width)
	centerY := rowHeight / 2
	nameColor, valueColor := colorText, colorText
	if row.total {
		nameColor, valueColor = colorTextBright, colorTextBright
	}
	drawLabel(gtx, h2hbLabel(theme, row.name, nameColor, row.total), image.Pt(edge, centerY), 0, 0.5)
	drawLabel(gtx, h2hbLabel(theme, row.a, valueColor, row.total), image.Pt(aRight, centerY), 1, 0.5)
	drawLabel(gtx, h2hbLabel(theme, row.b, valueColor, row.total), image.Pt(bRight, centerY), 1, 0.5)
	drawLabel(gtx, h2hbLabel(theme, row.delta, row.deltaColor, row.total), image.Pt(dRight, centerY), 1, 0.5)

	half := (impactMax - impactMin - line) / 2
	center := impactMin + half
	length := int(min(math.Abs(row.deltaValue)/v.maxDelta, 1) * float64(half))
	thickness := gtx.Dp(breakdownBarThickness)
	barTop := centerY - thickness/2
	switch {
	case row.deltaValue > 0.5:
		fillRect(gtx, colorAccent, image.Rect(center+line, barTop, center+line+length, barTop+thickness))
	case row.deltaValue < -0.5:
		fillRect(gtx, colorCompare, image.Rect(center-length, barTop, center, barTop+thickness))
	}
	fillRect(gtx, colorBorderStrong, image.Rect(center, 0, center+line, rowHeight))
	if !row.total {
		fillRect(gtx, colorGridLine, image.Rect(0, rowHeight-line, width, rowHeight))
	}
	return layout.Dimensions{Size: image.Pt(width, rowHeight)}
}
