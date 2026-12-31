// Package ui draws the Umango window with the Gio immediate mode toolkit.
package ui

import (
	"embed"
	"fmt"
	"image"
	"image/color"
	"log"
	"os"

	"gioui.org/app"
	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/font/opentype"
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
	"github.com/cicadaclock/umango/internal/logo"
	"github.com/cicadaclock/umango/internal/races"
	"github.com/cicadaclock/umango/internal/racesim"
	"github.com/cicadaclock/umango/internal/veteran"
	fontapi "github.com/go-text/typesetting/font"
	ot "github.com/go-text/typesetting/font/opentype"
	"golang.org/x/sync/errgroup"
)

const (
	fontPath                        = "assets/font/Inter-VariableFont_opsz,wght.ttf"
	windowWidth, windowHeight       = unit.Dp(1280), unit.Dp(720)
	minWindowWidth, minWindowHeight = unit.Dp(960), unit.Dp(600)
	topBarHeight                    = unit.Dp(40)
	logoSize                        = unit.Dp(26)
	// Space between the logo and the wordmark
	logoGap      = unit.Dp(6)
	wordmarkSize = unit.Sp(16)
	wordmarkText = "UMANGO"
	// Cap height of Inter in ems
	interCapHeight = 0.727
	// Space between the wordmark and the first page tab
	wordmarkGap          = unit.Dp(18)
	tabPadding           = unit.Dp(10)
	tabIndicatorHeight   = unit.Dp(2)
	loadingIndicatorSize = unit.Dp(28)
	loadingTextGap       = unit.Dp(14)
	loadingText          = "Loading master.mdb and saved races…"
	loadingErrorPrefix   = "Failed to load master.mdb:\n"
)

// Page tabs of the top bar, indexing screen.tabs
const (
	tabTeamTrials = iota
	tabVeteranList
	tabHeadToHead
	tabSimulator
	tabSkillAnalysis
	tabSkillOptimizer
	tabCount
)

var (
	tabTitles = [tabCount]string{
		tabTeamTrials:     "TT Chart",
		tabVeteranList:    "Veteran List",
		tabHeadToHead:     "Head-to-Head",
		tabSimulator:      "Simulator",
		tabSkillAnalysis:  "Skill Analysis",
		tabSkillOptimizer: "Skill Optimizer",
	}

	// Weight instances of the Inter variable font that the full shaper adds
	interInstances = [...]struct {
		weight font.Weight
		wght   float32
	}{
		{font.SemiBold, 600},
		{font.ExtraBold, 800},
	}
	// Start color of the wordmark gradient, which ends in the accent color
	colorWordmarkStart = rgb(0xffa630)
)

// App opens the Umango window and loads master.mdb and the team trial results in the
// background. It must run on the main goroutine and does not return once the window opens.
func App(assets embed.FS) error {
	fontData, err := assets.ReadFile(fontPath)
	if err != nil {
		return fmt.Errorf("read assets: %w", err)
	}
	shaper, err := newShaper(fontData, false)
	if err != nil {
		return err
	}
	go func() {
		if err := run(fontData, shaper); err != nil {
			log.Fatalf("run window: %v", err)
		}
		os.Exit(0)
	}()
	app.Main()
	return nil
}

// newShaper parses the Inter font into a text shaper. The full shaper adds the bold weights and
// the system fonts, which takes milliseconds, so the first frames use one without them.
func newShaper(fontData []byte, full bool) (*text.Shaper, error) {
	regular, err := opentype.Parse(fontData)
	if err != nil {
		return nil, fmt.Errorf("parse font: %w", err)
	}
	faces := []font.FontFace{{Font: regular.Font(), Face: regular}}
	if !full {
		return text.NewShaper(text.NoSystemFonts(), text.WithCollection(faces)), nil
	}
	for _, instance := range interInstances {
		// Gio identifies faces by their parsed font, so each instance needs its own parse
		face, err := opentype.Parse(fontData)
		if err != nil {
			return nil, fmt.Errorf("parse font: %w", err)
		}
		instanceFont := face.Font()
		instanceFont.Weight = instance.weight
		faces = append(faces, font.FontFace{Font: instanceFont, Face: variedFace{
			face:       face,
			variations: []fontapi.Variation{{Tag: ot.MustNewTag("wght"), Value: instance.wght}},
		}})
	}
	return text.NewShaper(text.WithCollection(faces)), nil
}

// variedFace is a variable font face at fixed variation axis values
type variedFace struct {
	face       opentype.Face
	variations []fontapi.Variation
}

// Face returns a face at the variation axis values, for use by one goroutine
func (f variedFace) Face() *fontapi.Face {
	face := f.face.Face()
	face.SetVariations(f.variations)
	return face
}

// loadResult carries the result of the background load to the window goroutine
type loadResult struct {
	shaper     *text.Shaper
	dataStore  *data.DataStore
	teamTrials *teamTrialsPage
	// Auto-loaded veterans from the default path, nil if absent or unreadable
	vets *veteran.VeteranSlice
	// Directory of the team trial result files
	resultsDir string
	err        error
}

// loadDefaultVeterans reads ~/Documents/Saved races/veterans.json if it exists, returning nil otherwise
func loadDefaultVeterans() *veteran.VeteranSlice {
	path, err := veteran.DefaultFilePath()
	if err != nil {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	vets, err := veteran.Decode(f)
	if err != nil {
		log.Printf("auto-load veterans: %v", err)
		return nil
	}
	return vets
}

// load reads master.mdb, the default veterans file and the team trial results concurrently and
// builds the TT page
func load(fontData []byte) loadResult {
	var (
		result    loadResult
		resultSet races.TeamTrialResultSet
	)
	var g errgroup.Group
	g.Go(func() (err error) { result.shaper, err = newShaper(fontData, true); return })
	g.Go(func() (err error) { result.dataStore, err = data.Init(); return })
	g.Go(func() (err error) { result.resultsDir, resultSet, err = loadTeamTrialResults(); return })
	g.Go(func() error { result.vets = loadDefaultVeterans(); return nil })
	if err := g.Wait(); err != nil {
		return loadResult{err: err}
	}
	result.teamTrials = newTeamTrialsPage(result.dataStore, resultSet)
	return result
}

// screen holds the window state between frames
type screen struct {
	theme         *material.Theme
	window        *app.Window
	explorer      *explorer.Explorer
	loadError     string
	tabs          [tabCount]widget.Clickable
	activeTab     int
	teamTrials    *teamTrialsPage
	veterans      *veteranPage
	headToHead    *headToHeadPage
	simulator      *simulatorPage
	skillAnalysis  *skillAnalysisPage
	skillOptimizer *skillOptimizerPage
	// TT page data reloaded by the results watcher, holding at most one pending reload
	reloads chan teamTrialsData
}

// run processes window events until the window closes
func run(fontData []byte, shaper *text.Shaper) error {
	var window app.Window
	window.Option(
		app.Title("Umango"),
		app.Size(windowWidth, windowHeight),
		app.MinSize(minWindowWidth, minWindowHeight),
	)
	s := screen{
		theme:    newTheme(shaper),
		window:   &window,
		explorer: explorer.NewExplorer(&window),
		reloads:  make(chan teamTrialsData, 1),
	}

	loads := make(chan loadResult, 1)
	go func() {
		loads <- load(fontData)
		window.Invalidate()
	}()

	var ops op.Ops
	for {
		e := window.Event()
		s.explorer.ListenEvents(e)
		switch e := e.(type) {
		case app.DestroyEvent:
			return e.Err
		case app.FrameEvent:
			select {
			case result := <-loads:
				s.applyLoad(result)
			case loaded := <-s.reloads:
				s.teamTrials.applyData(loaded)
				if s.veterans != nil {
					s.veterans.applyTTSummary(loaded.summary)
				}
				if s.headToHead != nil {
					s.headToHead.applyTTSummary(loaded.summary)
				}
				if s.skillOptimizer != nil {
					s.skillOptimizer.applyTTSummary(loaded.summary)
				}
			default:
			}
			gtx := app.NewContext(&ops, e)
			s.layout(gtx)
			e.Frame(gtx.Ops)
		}
	}
}

// applyLoad installs the background load and starts watching for new results, or shows the
// load error
func (s *screen) applyLoad(result loadResult) {
	if result.err != nil {
		log.Printf("load data: %v", result.err)
		s.loadError = loadingErrorPrefix + result.err.Error()
		return
	}
	s.theme.Shaper = result.shaper
	s.teamTrials = result.teamTrials
	engines := &engineHolder{}
	openH2H := func(idA, idB int) {
		s.headToHead.openWithSelection(idA, idB)
		s.activeTab = tabHeadToHead
	}
	s.teamTrials.onOpenH2H = openH2H
	s.veterans = newVeteranPage(result.dataStore, result.vets, result.teamTrials.summary, func(vets *veteran.VeteranSlice) {
		s.headToHead.applyVeterans(vets)
	}, openH2H)
	s.headToHead = newHeadToHeadPage(result.dataStore, engines, result.resultsDir, result.vets, result.teamTrials.summary, func(vets *veteran.VeteranSlice) {
		s.veterans.applyVeterans(vets, newFactorChips(result.dataStore, vets))
	})
	s.simulator = newSimulatorPage(result.dataStore, engines)
	s.skillAnalysis = newSkillAnalysisPage(result.dataStore, engines, result.resultsDir)
	s.skillOptimizer = newSkillOptimizerPage(result.dataStore, engines, result.resultsDir, result.teamTrials.summary)
	go watchTeamTrialResults(result.resultsDir, result.dataStore, s.deliverReload)
	if careerPath, err := racesim.DefaultCareerFilePath(); err == nil {
		go watchCareerSnapshot(careerPath, func(snap racesim.CareerSnapshot) {
			s.skillOptimizer.deliverWatchedCareer(snap, careerPath, s.window.Invalidate)
		})
	}
}

// deliverReload passes a reload to the window goroutine, replacing a pending reload that was
// not applied, and requests a frame
func (s *screen) deliverReload(loaded teamTrialsData) {
	select {
	case <-s.reloads:
	default:
	}
	s.reloads <- loaded
	s.window.Invalidate()
}

// layout draws the load error, the loading message, or the active page under the top bar
func (s *screen) layout(gtx layout.Context) layout.Dimensions {
	paint.Fill(gtx.Ops, colorWindow)
	switch {
	case s.loadError != "":
		return layoutCenteredText(gtx, s.theme, s.loadError, colorError)
	case s.teamTrials == nil:
		return layoutLoading(gtx, s.theme)
	}
	for i := range s.tabs {
		if s.tabs[i].Clicked(gtx) {
			s.activeTab = i
		}
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(s.layoutTopBar),
		layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
			return layout.UniformInset(gutterWidth).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				switch s.activeTab {
				case tabVeteranList:
					return s.veterans.layout(gtx, s.theme, s.explorer, s.window.Invalidate)
				case tabHeadToHead:
					return s.headToHead.layout(gtx, s.theme, s.explorer, s.window.Invalidate)
				case tabSimulator:
					return s.simulator.layout(gtx, s.theme, s.explorer, s.window.Invalidate)
				case tabSkillAnalysis:
					return s.skillAnalysis.layout(gtx, s.theme, s.window.Invalidate)
				case tabSkillOptimizer:
					return s.skillOptimizer.layout(gtx, s.theme, s.explorer, s.window.Invalidate)
				}
				return s.teamTrials.layout(gtx, s.theme)
			})
		}),
	)
}

// layoutTopBar draws the logo, the wordmark and the page tabs from left to right above a divider
func (s *screen) layoutTopBar(gtx layout.Context) layout.Dimensions {
	size := image.Pt(gtx.Constraints.Max.X, gtx.Dp(topBarHeight))
	gtx.Constraints = layout.Constraints{Max: size}
	line := gtx.Dp(borderWidth)
	fillRect(gtx, colorBorder, image.Rect(0, size.Y-line, size.X, size.Y))

	x, logoSide := gtx.Dp(gutterWidth+panelTabPadding), gtx.Dp(logoSize)
	offset := op.Offset(image.Pt(x, (size.Y-logoSide)/2)).Push(gtx.Ops)
	logo.Draw(gtx.Ops, float32(logoSide))
	offset.Pop()
	x += logoSide + gtx.Dp(logoGap)
	offset = op.Offset(image.Pt(x, 0)).Push(gtx.Ops)
	x += layoutWordmark(gtx, s.theme).Size.X + gtx.Dp(wordmarkGap)
	offset.Pop()
	for i := range s.tabs {
		offset := op.Offset(image.Pt(x, 0)).Push(gtx.Ops)
		x += s.layoutPageTab(gtx, i).Size.X
		offset.Pop()
	}
	return layout.Dimensions{Size: size}
}

// layoutWordmark draws the application name in the wordmark gradient, its capitals centered
// vertically
func layoutWordmark(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	height := gtx.Constraints.Max.Y
	gtx.Constraints.Min = image.Point{}
	wordmark := widget.Label{MaxLines: 1}
	face := font.Font{Typeface: theme.Face, Weight: font.ExtraBold}
	// The gradient spans the measured width of the text
	macro := op.Record(gtx.Ops)
	dims := wordmark.Layout(gtx, theme.Shaper, face, wordmarkSize, wordmarkText, op.CallOp{})
	macro.Stop()
	macro = op.Record(gtx.Ops)
	paint.LinearGradientOp{
		Stop1:  f32.Pt(0, 0),
		Color1: colorWordmarkStart,
		Stop2:  f32.Pt(float32(dims.Size.X), 0),
		Color2: colorAccent,
	}.Add(gtx.Ops)
	gradient := macro.Stop()

	capHeight := int(interCapHeight * float32(gtx.Sp(wordmarkSize)))
	ascent := dims.Size.Y - dims.Baseline
	defer op.Offset(image.Pt(0, (height+capHeight)/2-ascent)).Push(gtx.Ops).Pop()
	wordmark.Layout(gtx, theme.Shaper, face, wordmarkSize, wordmarkText, gradient)
	return layout.Dimensions{Size: image.Pt(dims.Size.X, height)}
}

// layoutPageTab draws the title of page i and underlines the active page
func (s *screen) layoutPageTab(gtx layout.Context, i int) layout.Dimensions {
	tab := &s.tabs[i]
	return tab.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		active := i == s.activeTab
		c := colorTextMuted
		if active || tab.Hovered() {
			c = colorText
		}
		label := textLabel(s.theme, textSize, tabTitles[i], c)
		label.Font.Weight = font.SemiBold
		height, padding := gtx.Constraints.Max.Y, gtx.Dp(tabPadding)
		gtx.Constraints.Min = image.Point{}
		macro := op.Record(gtx.Ops)
		dims := label.Layout(gtx)
		call := macro.Stop()

		size := image.Pt(dims.Size.X+2*padding, height)
		offset := op.Offset(image.Pt(padding, (height-dims.Size.Y)/2)).Push(gtx.Ops)
		call.Add(gtx.Ops)
		offset.Pop()
		if active {
			indicator := image.Rect(padding, height-gtx.Dp(tabIndicatorHeight), size.X-padding, height)
			fillRect(gtx, colorAccent, indicator)
		}
		defer clip.Rect{Max: size}.Push(gtx.Ops).Pop()
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Dimensions{Size: size}
	})
}

// layoutLoading draws the loading indicator and the loading message
func layoutLoading(gtx layout.Context, theme *material.Theme) layout.Dimensions {
	return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				size := gtx.Dp(loadingIndicatorSize)
				gtx.Constraints = layout.Exact(image.Pt(size, size))
				return material.Loader(theme).Layout(gtx)
			}),
			layout.Rigid(layout.Spacer{Height: loadingTextGap}.Layout),
			layout.Rigid(textLabel(theme, smallTextSize, loadingText, colorTextMuted).Layout),
		)
	})
}

// layoutCenteredText draws s centered in the constraints
func layoutCenteredText(
	gtx layout.Context,
	theme *material.Theme,
	s string,
	c color.NRGBA,
) layout.Dimensions {
	return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		label := material.Label(theme, textSize, s)
		label.Color = c
		label.Alignment = text.Middle
		return label.Layout(gtx)
	})
}
