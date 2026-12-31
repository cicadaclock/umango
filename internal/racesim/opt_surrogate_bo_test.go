package racesim

import (
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
)

func dotSlice(a, b []float64) float64 {
	s := 0.0
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

func TestSurrogateBOCholeskyAndBayesianRidge(t *testing.T) {
	// 1. Exact Cholesky decomposition, linear solves, and diag(A^{-1}) on a known 3x3 SPD matrix
	a := []float64{
		4, 2, -2,
		2, 10, 4,
		-2, 4, 14,
	}
	l, err := choleskyDecompose(a, 3)
	if err != nil {
		t.Fatalf("choleskyDecompose failed: %v", err)
	}
	for i := range 3 {
		for j := range 3 {
			prod := 0.0
			for k := range 3 {
				prod += l[i*3+k] * l[j*3+k]
			}
			if math.Abs(prod-a[i*3+j]) > 1e-12 {
				t.Fatalf("L*L^T[%d,%d] = %.12f, want %.12f", i, j, prod, a[i*3+j])
			}
		}
	}
	b := []float64{2, 24, 32}
	u := solveLower(l, b, 3)
	x := solveUpperT(l, u, 3)
	for i := range 3 {
		ax := 0.0
		for j := range 3 {
			ax += a[i*3+j] * x[j]
		}
		if math.Abs(ax-b[i]) > 1e-11 {
			t.Fatalf("A*x[%d] = %.12f, want %.12f", i, ax, b[i])
		}
	}
	diagInv := diagInvFromCholesky(l, 3)
	for j := range 3 {
		e := make([]float64, 3)
		e[j] = 1
		col := solveUpperT(l, solveLower(l, e, 3), 3)
		if math.Abs(diagInv[j]-col[j]) > 1e-12 {
			t.Fatalf("diagInv[%d] = %.12f, want %.12f", j, diagInv[j], col[j])
		}
	}

	// 2a. Exact parameter recovery on a full-rank synthetic noisy quadratic design
	// (intercept + 6 binary main effects + positive synergy pair + negative antagonism pair)
	rng := rand.New(rand.NewPCG(42, 1337))
	const (
		nSamples  = 600
		trueSigma = 12.0
	)
	const fullRankDim = 9 // 0: intercept, 1..6: main, 7: x0*x3 (+320), 8: x0*x1 (-240)
	trueBeta := []float64{25, 180, 140, 60, 260, 110, 210, 320, -240}
	Xfr := make([][]float64, nSamples)
	yfr := make([]float64, nSamples)
	for i := range nSamples {
		row := make([]float64, fullRankDim)
		row[0] = 1
		for j := 1; j <= 6; j++ {
			if rng.Float64() < 0.5 {
				row[j] = 1
			}
		}
		row[7] = row[1] * row[4]
		row[8] = row[1] * row[2]
		Xfr[i] = row
		yfr[i] = dotSlice(trueBeta, row) + trueSigma*rng.NormFloat64()
	}
	lamFR := []float64{1e-4, 0.05, 0.05, 0.05, 0.05, 0.05, 0.05, 0.05, 0.05}
	modelFR, err := fitBayesianRidge(Xfr, yfr, nil, lamFR)
	if err != nil {
		t.Fatalf("fitBayesianRidge (full rank) failed: %v", err)
	}
	if math.Abs(modelFR.Sigma-trueSigma) > 2.0 {
		t.Fatalf("full-rank estimated sigma = %.2f, want ~%.2f", modelFR.Sigma, trueSigma)
	}
	for j := range fullRankDim {
		if math.Abs(modelFR.Weights[j]-trueBeta[j]) > 10.0 {
			t.Fatalf("full-rank weight[%d] = %.2f, want ~%.2f", j, modelFR.Weights[j], trueBeta[j])
		}
	}

	// 2b. Full surrogateFeatureMap recovery: predictive accuracy + interaction difference-in-differences
	// (invariant to collinearity between aggregate count/cliff features and individual pairs).
	p := &OptimizerProblem{
		SPBudget: 1000,
		Groups: []SkillGroup{
			{GroupId: 1, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 101, Role: RoleRecovery, Rarity: 2, Cost: 150}}},
			{GroupId: 2, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 102, Role: RoleRecovery, Rarity: 2, Cost: 150}}},
			{GroupId: 3, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 103, Role: RoleRecovery, Rarity: 1, Cost: 100}}},
			{GroupId: 4, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 201, Role: RoleSpeed, Rarity: 2, Cost: 150}}},
			{GroupId: 5, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 202, Role: RoleSpeed, Rarity: 1, Cost: 100}}},
			{GroupId: 6, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 301, Role: RoleAccel, Rarity: 2, Cost: 150}}},
		},
	}
	fm := buildSurrogateFeatureMap(p, nil, 0.70, 0.10)
	trueW := make([]float64, fm.NumFeats)
	trueW[0] = 25.0                 // intercept
	trueW[fm.MainIdx[0][1]] = 180.0 // Rec 1
	trueW[fm.MainIdx[1][1]] = 140.0 // Rec 2
	trueW[fm.MainIdx[2][1]] = 60.0  // Rec 3
	trueW[fm.MainIdx[3][1]] = 260.0 // Speed 1
	trueW[fm.MainIdx[4][1]] = 110.0 // Speed 2
	trueW[fm.MainIdx[5][1]] = 210.0 // Accel 1
	trueW[fm.CliffBase+0] = 300.0   // min(rec, 1) cliff jump
	trueW[fm.CliffBase+2] = -250.0  // max(0, rec-2) over-healing penalty

	// Locate a positive synergy pair (Rec 1 x Speed 1) and an antagonistic pair (Rec 1 x Rec 2)
	posPairFeat, negPairFeat := -1, -1
	for k, pair := range fm.Pairs {
		gA, gB := fm.MainOpts[pair.MainA].GroupIdx, fm.MainOpts[pair.MainB].GroupIdx
		if (gA == 0 && gB == 3) || (gA == 3 && gB == 0) {
			posPairFeat = fm.PairBase + k
			trueW[posPairFeat] = 320.0
		}
		if (gA == 0 && gB == 1) || (gA == 1 && gB == 0) {
			negPairFeat = fm.PairBase + k
			trueW[negPairFeat] = -240.0
		}
	}
	if posPairFeat < 0 || negPairFeat < 0 {
		t.Fatalf("expected Rec x Speed and Rec x Rec pairs in feature map, got %d / %d", posPairFeat, negPairFeat)
	}

	X := make([][]float64, nSamples)
	y := make([]float64, nSamples)
	for i := range nSamples {
		sel := make(SkillSelection, len(p.Groups))
		for g := range sel {
			if rng.Float64() < 0.5 {
				sel[g] = 1
			}
		}
		row := make([]float64, fm.NumFeats)
		fm.Encode(sel, row)
		X[i] = row
		y[i] = dotSlice(trueW, row) + trueSigma*rng.NormFloat64()
	}

	model, err := fitBayesianRidge(X, y, nil, fm.PriorLambdas())
	if err != nil {
		t.Fatalf("fitBayesianRidge failed: %v", err)
	}
	if model.Sigma < trueSigma-3.0 || model.Sigma > trueSigma+6.0 {
		t.Fatalf("estimated sigma = %.2f, want in [%.1f, %.1f]", model.Sigma, trueSigma-3.0, trueSigma+6.0)
	}

	// Verify learned interaction difference-in-differences: f(A+B) - f(A) - f(B) + f(0)
	interaction := func(w []float64, gA, gB int) float64 {
		s0 := make(SkillSelection, len(p.Groups))
		sA := slices.Clone(s0)
		sA[gA] = 1
		sB := slices.Clone(s0)
		sB[gB] = 1
		sAB := slices.Clone(sA)
		sAB[gB] = 1
		return fm.Score(w, sAB) - fm.Score(w, sA) - fm.Score(w, sB) + fm.Score(w, s0)
	}
	wantPosInt := interaction(trueW, 0, 3)
	gotPosInt := interaction(model.Weights, 0, 3)
	if math.Abs(gotPosInt-wantPosInt) > 35.0 {
		t.Fatalf("Rec1 x Speed1 interaction = %.2f, want ~%.2f", gotPosInt, wantPosInt)
	}
	wantNegInt := interaction(trueW, 0, 1)
	gotNegInt := interaction(model.Weights, 0, 1)
	if math.Abs(gotNegInt-wantNegInt) > 35.0 {
		t.Fatalf("Rec1 x Rec2 interaction = %.2f, want ~%.2f", gotNegInt, wantNegInt)
	}

	// Check predictive accuracy on held-out loadouts
	maxPredErr := 0.0
	for range 50 {
		sel := make(SkillSelection, len(p.Groups))
		for g := range sel {
			if rng.Float64() < 0.5 {
				sel[g] = 1
			}
		}
		phi := make([]float64, fm.NumFeats)
		fm.Encode(sel, phi)
		mean, std := model.Predict(phi)
		truth := dotSlice(trueW, phi)
		if std <= 0 {
			t.Fatalf("expected positive predictive std, got %.6f", std)
		}
		maxPredErr = max(maxPredErr, math.Abs(mean-truth))
	}
	if maxPredErr > 25.0 {
		t.Fatalf("max held-out prediction error = %.2f, want <= 25.0", maxPredErr)
	}

	// 3. Verify Thompson sampling moments match posterior mean and covariance sigma^2 * A^{-1}
	const nDraws = 4000
	meanAcc := make([]float64, model.Dim)
	varAcc := make([]float64, model.Dim)
	for range nDraws {
		w := model.SampleWeights(rng, 1.0)
		for j := range model.Dim {
			d := w[j] - model.Weights[j]
			meanAcc[j] += d
			varAcc[j] += d * d
		}
	}
	postDiag := diagInvFromCholesky(model.L, model.Dim)
	for j := range model.Dim {
		empMeanErr := math.Abs(meanAcc[j] / nDraws)
		wantVar := model.Sigma * model.Sigma * postDiag[j]
		empVar := varAcc[j] / nDraws
		wantStd := math.Sqrt(wantVar)
		if empMeanErr > 0.15*wantStd+1e-6 {
			t.Fatalf("Thompson sample mean drift at dim %d: %.4f (wantStd %.4f)", j, empMeanErr, wantStd)
		}
		if wantVar > 1e-6 && math.Abs(empVar-wantVar)/wantVar > 0.15 {
			t.Fatalf("Thompson sample variance at dim %d: got %.4f, want %.4f", j, empVar, wantVar)
		}
	}
}

func TestSurrogateBOFeatureMapAndIncrementalScore(t *testing.T) {
	// Large synthetic problem with 55 groups (>100 purchasable options) to verify <= 220 cap
	groups := make([]SkillGroup, 0, 55)
	roles := []SkillRole{RoleRecovery, RoleSpeed, RoleAccel, RolePassive, RoleOther}
	for g := range 55 {
		role := roles[g%len(roles)]
		grp := SkillGroup{
			GroupId:      1000 + g,
			PinnedOption: -1,
			Options: []SkillOption{
				{},
				{Tier: 1, SkillId: 10000 + g*10 + 1, Role: role, Rarity: 1, Cost: 80 + (g%5)*10},
				{Tier: 2, SkillId: 10000 + g*10 + 2, Role: role, Rarity: 2, Cost: 170 + (g%5)*10},
			},
		}
		if g == 2 {
			grp.PinnedOption = 1
		}
		if g == 3 {
			grp.Excluded = true
		}
		groups = append(groups, grp)
	}
	p := &OptimizerProblem{SPBudget: 900, Groups: groups}

	fmCliff := buildSurrogateFeatureMap(p, nil, 0.65, 0.12)
	fmAmple := buildSurrogateFeatureMap(p, nil, 0.99, 0.0)
	if fmCliff.NumFeats > maxSurrogateFeatures || fmAmple.NumFeats > maxSurrogateFeatures {
		t.Fatalf("feature count exceeded cap %d: cliff=%d ample=%d", maxSurrogateFeatures, fmCliff.NumFeats, fmAmple.NumFeats)
	}
	if fmCliff.HPCliffSeverity <= 0 || fmAmple.HPCliffSeverity != 0 {
		t.Fatalf("unexpected HP cliff severity: cliff=%.3f ample=%.3f", fmCliff.HPCliffSeverity, fmAmple.HPCliffSeverity)
	}
	if fmCliff.MainIdx[2][1] != -1 || fmCliff.MainIdx[3][1] != -1 {
		t.Fatal("pinned or excluded group should not receive free main-effect indices")
	}

	// Verify recovery pairs get larger share and lighter regularization when HP cliff is active
	countRecPairs := func(fm *surrogateFeatureMap) int {
		n := 0
		for _, pair := range fm.Pairs {
			if pair.IsRecovery {
				n++
			}
		}
		return n
	}
	if countRecPairs(fmCliff) <= countRecPairs(fmAmple) {
		t.Fatalf("expected more recovery pairs under HP cliff (%d vs %d)", countRecPairs(fmCliff), countRecPairs(fmAmple))
	}
	lamCliff := fmCliff.PriorLambdas()
	lamAmple := fmAmple.PriorLambdas()
	if lamCliff[fmCliff.CliffBase] >= lamAmple[fmAmple.CliffBase] {
		t.Fatalf("expected lighter cliff lambda under HP cliff (%.3f vs %.3f)", lamCliff[fmCliff.CliffBase], lamAmple[fmAmple.CliffBase])
	}

	// Verify incremental moveDelta matches exact dot(w, Encode(sel)) across 200 random moves
	rng := rand.New(rand.NewPCG(77, 88))
	w := make([]float64, fmCliff.NumFeats)
	for j := range w {
		w[j] = rng.NormFloat64() * 50.0
	}
	st := newQMKPState(fmCliff, w, p.BaselineSelection())
	phi := make([]float64, fmCliff.NumFeats)
	for step := range 200 {
		g := fmCliff.FreeGroup[rng.IntN(len(fmCliff.FreeGroup))]
		newO := rng.IntN(len(p.Groups[g].Options))
		ds, dc := st.moveDelta(g, newO)
		st.apply(g, newO, ds, dc)

		fmCliff.Encode(st.sel, phi)
		exact := dotSlice(w, phi)
		if math.Abs(st.score-exact) > 1e-8 {
			t.Fatalf("step %d: incremental score %.10f != exact %.10f", step, st.score, exact)
		}
		if st.cost != p.Cost(st.sel) {
			t.Fatalf("step %d: incremental cost %d != exact %d", step, st.cost, p.Cost(st.sel))
		}
	}
}

func TestSurrogateBOQuadraticMCKPFindsSynergy(t *testing.T) {
	// 1. Classic 2-skill synergy trap:
	// Budget = 300. {A, B} (cost 150 each, main +20 each, synergy +450 -> total 490)
	// beats {C, D} (cost 150 each, main +120 each, synergy 0 -> total 240),
	// whereas a linear knapsack picks {C, D}!
	p := &OptimizerProblem{
		SPBudget: 300,
		Groups: []SkillGroup{
			{GroupId: 1, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 11, Role: RoleRecovery, Rarity: 2, Cost: 150}}},
			{GroupId: 2, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 12, Role: RoleRecovery, Rarity: 2, Cost: 150}}},
			{GroupId: 3, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 13, Role: RoleSpeed, Rarity: 2, Cost: 150}}},
			{GroupId: 4, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 14, Role: RoleSpeed, Rarity: 2, Cost: 150}}},
		},
	}
	fm := buildSurrogateFeatureMap(p, nil, 0.70, 0.10)
	w := make([]float64, fm.NumFeats)
	w[fm.MainIdx[0][1]] = 20
	w[fm.MainIdx[1][1]] = 20
	w[fm.MainIdx[2][1]] = 120
	w[fm.MainIdx[3][1]] = 120
	pairSet := false
	for k, pair := range fm.Pairs {
		gA, gB := fm.MainOpts[pair.MainA].GroupIdx, fm.MainOpts[pair.MainB].GroupIdx
		if (gA == 0 && gB == 1) || (gA == 1 && gB == 0) {
			w[fm.PairBase+k] = 450
			pairSet = true
		}
	}
	if !pairSet {
		t.Fatal("expected Rec x Rec pair (0,1) in feature map")
	}

	rng := rand.New(rand.NewPCG(123, 456))
	got := solveQuadraticMCKP(fm, w, rng)
	want := SkillSelection{1, 1, 0, 0}
	if !slices.Equal(got, want) {
		t.Fatalf("solveQuadraticMCKP = %v (score %.1f), want synergy pair %v (score %.1f)",
			got, fm.Score(w, got), want, fm.Score(w, want))
	}

	// 2. Nonlinear recovery-cliff test: min(rec, 2) bonus (+500 per rec up to 2)
	// with antagonistic 3rd recovery penalty (-400 for max(0, rec-2)).
	pCliff := &OptimizerProblem{
		SPBudget: 450,
		Groups: []SkillGroup{
			{GroupId: 1, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 21, Role: RoleRecovery, Rarity: 2, Cost: 150}}},
			{GroupId: 2, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 22, Role: RoleRecovery, Rarity: 2, Cost: 150}}},
			{GroupId: 3, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 23, Role: RoleRecovery, Rarity: 2, Cost: 150}}},
			{GroupId: 4, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 24, Role: RoleSpeed, Rarity: 2, Cost: 150}}},
			{GroupId: 5, PinnedOption: -1, Options: []SkillOption{{}, {Tier: 1, SkillId: 25, Role: RoleSpeed, Rarity: 2, Cost: 150}}},
		},
	}
	fmC := buildSurrogateFeatureMap(pCliff, nil, 0.60, 0.15)
	wC := make([]float64, fmC.NumFeats)
	wC[fmC.MainIdx[0][1]] = 10
	wC[fmC.MainIdx[1][1]] = 10
	wC[fmC.MainIdx[2][1]] = 10
	wC[fmC.MainIdx[3][1]] = 120
	wC[fmC.MainIdx[4][1]] = 110
	wC[fmC.CliffBase+1] = 300  // +300 * min(rec, 2) -> 2 recoveries earn +600
	wC[fmC.CliffBase+2] = -400 // 3rd recovery loses -400

	gotC := solveQuadraticMCKP(fmC, wC, rng)
	recCount := gotC[0] + gotC[1] + gotC[2]
	if recCount != 2 || gotC[3] != 1 || gotC[4] != 0 {
		t.Fatalf("cliff optimum = %v (rec=%d, score=%.1f), want 2 recoveries + best speed (g3=1)",
			gotC, recCount, fmC.Score(wC, gotC))
	}
}

func TestSurrogateBOFeasibilityPinningAndExclusion(t *testing.T) {
	// Problem with pinned option (cost 120), excluded group, multi-tier groups, and tight budget 300
	p := &OptimizerProblem{
		SPBudget: 300,
		Groups: []SkillGroup{
			{GroupId: 1, PinnedOption: -1, Options: []SkillOption{
				{},
				{Tier: 1, SkillId: 101, Role: RoleRecovery, Rarity: 1, Cost: 80},
				{Tier: 2, SkillId: 102, Role: RoleRecovery, Rarity: 2, Cost: 170},
			}},
			{GroupId: 2, PinnedOption: -1, Options: []SkillOption{
				{},
				{Tier: 1, SkillId: 201, Role: RoleSpeed, Rarity: 1, Cost: 90},
				{Tier: 2, SkillId: 202, Role: RoleSpeed, Rarity: 2, Cost: 180},
			}},
			{GroupId: 3, PinnedOption: 1, Options: []SkillOption{
				{},
				{Tier: 1, SkillId: 301, Role: RoleAccel, Rarity: 2, Cost: 120},
			}},
			{GroupId: 4, Excluded: true, PinnedOption: -1, Options: []SkillOption{
				{},
				{Tier: 1, SkillId: 401, Role: RoleSpeed, Rarity: 2, Cost: 50},
			}},
			{GroupId: 5, PinnedOption: -1, Options: []SkillOption{
				{},
				{Tier: 1, SkillId: 501, Role: RoleAccel, Rarity: 1, Cost: 90},
			}},
		},
	}
	rng := rand.New(rand.NewPCG(999, 111))

	// Check space-filling batch feasibility, uniqueness, and pinning/exclusion
	initBatch := generateSpaceFillingBatch(p, nil, 32, rng)
	if len(initBatch) == 0 {
		t.Fatal("empty init batch")
	}
	if !slices.Equal(initBatch[0], p.BaselineSelection()) {
		t.Fatalf("batch[0] = %v, want baseline %v", initBatch[0], p.BaselineSelection())
	}
	seen := make(map[string]bool, len(initBatch))
	for i, sel := range initBatch {
		if !p.Feasible(sel) {
			t.Fatalf("initBatch[%d] = %v is infeasible (cost %d > %d)", i, sel, p.Cost(sel), p.SPBudget)
		}
		if sel[2] != 1 || sel[3] != 0 {
			t.Fatalf("initBatch[%d] = %v violated pin/exclusion", i, sel)
		}
		key := p.CanonicalKey(sel)
		if seen[key] {
			t.Fatalf("duplicate selection in initBatch: %v", sel)
		}
		seen[key] = true
	}

	// Synthetic active learning convergence loop using a true quadratic oracle with synergy
	fm := buildSurrogateFeatureMap(p, nil, 0.80, 0.05)
	trueW := make([]float64, fm.NumFeats)
	trueW[fm.MainIdx[0][1]] = 30
	trueW[fm.MainIdx[0][2]] = 60
	trueW[fm.MainIdx[1][1]] = 110
	trueW[fm.MainIdx[1][2]] = 150
	trueW[fm.MainIdx[4][1]] = 40
	// Strong synergy between g0:t1 (cost 80) and g4:t1 (cost 90): total free cost 170 (+120 pin = 290 <= 300)
	for k, pair := range fm.Pairs {
		a, b := fm.MainOpts[pair.MainA], fm.MainOpts[pair.MainB]
		if (a.GroupIdx == 0 && a.OptIdx == 1 && b.GroupIdx == 4 && b.OptIdx == 1) ||
			(b.GroupIdx == 0 && b.OptIdx == 1 && a.GroupIdx == 4 && a.OptIdx == 1) {
			trueW[fm.PairBase+k] = 350
		}
	}
	base := p.BaselineSelection()
	baseScore := fm.Score(trueW, base)
	oracle := func(sel SkillSelection) float64 {
		return (fm.Score(trueW, sel) - baseScore) + 5.0*rng.NormFloat64()
	}

	archive := newSurrogateArchive(p)
	var obs []surrogateObs
	for _, sel := range initBatch {
		d := oracle(sel)
		if slices.Equal(sel, base) {
			d = 0
		}
		obs = append(obs, surrogateObs{Sel: sel, Delta: d, Trials: 192})
		if !slices.Equal(sel, base) {
			archive.Record(sel, d, 192)
		}
	}

	for range 3 {
		model := fitSurrogateOnObservations(fm, obs, 192)
		batch := proposeActiveBatch(fm, model, archive, 16, rng)
		batchSeen := make(map[string]bool, len(batch))
		for i, sel := range batch {
			if !p.Feasible(sel) {
				t.Fatalf("active batch[%d] = %v is infeasible", i, sel)
			}
			if sel[2] != 1 || sel[3] != 0 {
				t.Fatalf("active batch[%d] = %v violated pin/exclusion", i, sel)
			}
			key := p.CanonicalKey(sel)
			if batchSeen[key] {
				t.Fatalf("duplicate selection in active batch: %v", sel)
			}
			batchSeen[key] = true
			d := oracle(sel)
			if i == 0 {
				d = 0
			}
			obs = append(obs, surrogateObs{Sel: sel, Delta: d, Trials: 256})
			if i > 0 {
				archive.Record(sel, d, 256)
			}
		}
	}

	top := archive.Top(1)
	wantBest := SkillSelection{1, 0, 1, 0, 1}
	if len(top) == 0 || !slices.Equal(top[0].Sel, wantBest) {
		t.Fatalf("active learning top = %v, want synergy optimum %v", top, wantBest)
	}
}

func TestSurrogateBOLiveOptimize(t *testing.T) {
	if os.Getenv("UMANGO_LIVE_OPT_TEST") != "1" {
		t.Skip("set UMANGO_LIVE_OPT_TEST=1 to run live GPU optimization test")
	}
	f := newOptimizerFixture(t)
	cfg := *f.cfg
	cfg.Preset = PresetQuick
	var stages []string
	res, err := RunOptimizer(&cfg, StrategySurrogateBO{}, f.stop, func(p OptimizeProgress) {
		stages = append(stages, p.Stage)
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.StrategyName != "Interaction Surrogate BO" {
		t.Fatalf("strategy name = %q", res.StrategyName)
	}
	if !f.problem.Feasible(res.Best.Selection) {
		t.Fatalf("best selection infeasible: %v (SP %d/%d)", res.Best.Selection, res.Best.SPUsed, f.problem.SPBudget)
	}
	if res.Best.MeanScore < res.Baseline.MeanScore {
		t.Fatalf("best %.1f < baseline %.1f", res.Best.MeanScore, res.Baseline.MeanScore)
	}
	t.Logf("stages=%v best=%.1f (SP %d) vs base %+.1f ± %.1f, %d races in %v, GPU %v",
		stages, res.Best.MeanScore, res.Best.SPUsed, res.DeltaVsBase.Mean, res.DeltaVsBase.CI95Half,
		res.RacesSimulated, res.Elapsed, res.UsedGPU)
}
