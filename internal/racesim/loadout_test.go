package racesim

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cicadaclock/umango/internal/data"
	"github.com/cicadaclock/umango/internal/db"
	"github.com/cicadaclock/umango/internal/races"
	"github.com/cicadaclock/umango/internal/veteran"
)

// loadoutFixture is a head-to-head setup on a recent saved team round: contestant A's field as
// variant 0, contestant B's as variant 1, and the lobbies that both share
type loadoutFixture struct {
	engine *Engine
	config *H2HConfig
	h2h    H2HBatch
	rules  *ScoreRules
}

func newLoadoutFixture(t *testing.T, trials int) *loadoutFixture {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files := Files{Directory: filepath.Join(root, "racesim")}
	if len(files.Missing()) > 0 {
		t.Skip("racesim engine files missing")
	}
	engine, err := Open(files)
	if err != nil {
		t.Skipf("race engine library does not support loadout batches: %v", err)
	}
	ttDir, err := races.TeamTrialResultsDirectory()
	if err != nil {
		t.Skip("no team trial results directory")
	}
	byCategory, err := ReadRecentTeamRounds(ttDir, 1)
	if err != nil {
		t.Skipf("no saved team trial rounds: %v", err)
	}
	ds, err := data.Init()
	if err != nil {
		t.Fatal(err)
	}
	round := &byCategory[slices.Min(slices.Collect(maps.Keys(byCategory)))][0]
	var horses [2]races.RaceHorseData
	var saved savedTeamRace
	if err := json.Unmarshal(round.SavedRace, &saved); err != nil {
		t.Fatal(err)
	}
	for i := range horses {
		if err := json.Unmarshal(saved.Runners[round.Team[i].Index].Entry, &horses[i]); err != nil {
			t.Fatal(err)
		}
	}
	var courses []db.TeamTrialRace
	for _, c := range ds.TeamTrialPool() {
		if races.TeamTrialCategory(c.Distance, c.Ground) == races.DistanceType(round.Category) {
			courses = append(courses, c)
			if len(courses) == 3 {
				break
			}
		}
	}
	config := &H2HConfig{
		Engine:      engine,
		ContestantA: ContestantFromRaceHorse(horses[0], "A"),
		ContestantB: ContestantFromRaceHorse(horses[1], "B"),
		Category:    races.DistanceType(round.Category),
		Trials:      trials,
		Rounds:      []TeamRound{*round},
		Courses:     courses,
		Conditions:  ds.RaceConditions(),
		ScoreRules:  ds.ScoreRules(),
		Seed:        4321,
	}
	pairs, err := buildPairedSavedRaces(config.Rounds, &config.ContestantA, &config.ContestantB)
	if err != nil {
		t.Fatal(err)
	}
	f := &loadoutFixture{engine: engine, config: config}
	for _, pair := range pairs {
		for _, side := range [...]struct {
			saved []byte
			races *[]PreparedRace
		}{{pair.savedA, &f.h2h.RacesA}, {pair.savedB, &f.h2h.RacesB}} {
			race, err := engine.Prepare(side.saved)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { engine.Release(race) })
			*side.races = append(*side.races, race)
		}
		f.h2h.RunnersA = append(f.h2h.RunnersA, pair.testSlot)
		f.h2h.RunnersB = append(f.h2h.RunnersB, pair.testSlot)
	}
	rules := newScoreRules(config.ScoreRules)
	f.rules = &rules
	f.h2h.Rules = f.rules
	f.h2h.Lobbies = buildH2HLobbies(config, pairs, rand.New(rand.NewPCG(uint64(config.Seed), 0)))
	return f
}

// batch returns a loadout batch of the fixture's two variants and lobbies
func (f *loadoutFixture) batch(loadouts []Loadout) *LoadoutBatch {
	return &LoadoutBatch{
		Races:    slices.Concat(f.h2h.RacesA, f.h2h.RacesB),
		Runners:  f.h2h.RunnersA,
		Loadouts: loadouts,
		Lobbies:  f.h2h.Lobbies,
		Rules:    f.rules,
	}
}

// runH2H returns the outcomes and skill counts of both contestants from RunH2HBatch
func (f *loadoutFixture) runH2H(t *testing.T) (outA, outB []H2HTrialOutcome, skillsA, skillsB []H2HSkillCount) {
	t.Helper()
	outA, outB = make([]H2HTrialOutcome, f.config.Trials), make([]H2HTrialOutcome, f.config.Trials)
	skillsA, skillsB = h2hSkillCounts(f.config.ContestantA.Skills), h2hSkillCounts(f.config.ContestantB.Skills)
	if _, err := f.engine.RunH2HBatch(&f.h2h, outA, outB, skillsA, skillsB); err != nil {
		t.Fatal(err)
	}
	return outA, outB, skillsA, skillsB
}

func loadoutSkills(skills []veteran.Skill) []LoadoutSkill {
	out := make([]LoadoutSkill, len(skills))
	for i, s := range skills {
		out[i] = LoadoutSkill{SkillId: int32(s.SkillId), Level: int32(s.Level)}
	}
	return out
}

// loadoutCounts lays out the skill counts of each loadout at a stride that fits the longest list
func loadoutCounts(lists [][]H2HSkillCount) ([]H2HSkillCount, int) {
	stride := 0
	for _, list := range lists {
		stride = max(stride, len(list))
	}
	counts := make([]H2HSkillCount, stride*len(lists))
	for m, list := range lists {
		copy(counts[m*stride:], list)
	}
	return counts, stride
}

func skillCountsOf(skills []LoadoutSkill) []H2HSkillCount {
	vs := make([]veteran.Skill, len(skills))
	for i, s := range skills {
		vs[i] = veteran.Skill{SkillId: int(s.SkillId), Level: int(s.Level)}
	}
	return h2hSkillCounts(vs)
}

func TestLoadoutBatchMatchesH2H(t *testing.T) {
	f := newLoadoutFixture(t, 192)
	outA, outB, skillsA, skillsB := f.runH2H(t)

	a, b := &f.config.ContestantA, &f.config.ContestantB
	loadouts := []Loadout{
		{Skills: loadoutSkills(a.Skills), RunningStyle: int32(a.RunningStyle), Variant: 0},
		{Skills: loadoutSkills(b.Skills), RunningStyle: int32(b.RunningStyle), Variant: 1},
	}
	trials := f.config.Trials
	outcomes := make([]H2HTrialOutcome, 2*trials)
	counts, stride := loadoutCounts([][]H2HSkillCount{h2hSkillCounts(a.Skills), h2hSkillCounts(b.Skills)})
	result, err := f.engine.RunLoadoutBatch(f.batch(loadouts), outcomes, counts, stride)
	if err != nil {
		t.Fatal(err)
	}
	if result.RacesSimulated != 2*trials {
		t.Fatalf("simulated %d races, want %d", result.RacesSimulated, 2*trials)
	}
	if !slices.Equal(outcomes[:trials], outA) || !slices.Equal(outcomes[trials:], outB) {
		t.Fatal("loadout outcomes differ from the head-to-head outcomes")
	}
	if !slices.Equal(counts[:len(skillsA)], skillsA) || !slices.Equal(counts[stride:stride+len(skillsB)], skillsB) {
		t.Fatalf("loadout skill counts differ from the head-to-head counts:\n%+v\n%+v / %+v", counts, skillsA, skillsB)
	}
	if !slices.ContainsFunc(skillsA, func(c H2HSkillCount) bool { return c.Activations > 0 }) {
		t.Fatal("no skill of contestant A activated")
	}
	t.Logf("%d trials per loadout bit-identical to head-to-head, GPU %v", trials, result.UsedGPU)
}

// testLoadouts returns eight loadouts that vary the skill set, running style and variant. The
// first two keep each side's own skills, and the third spells out contestant A's skills.
func testLoadouts(a, b *Contestant) []Loadout {
	skillsA, skillsB := loadoutSkills(a.Skills), loadoutSkills(b.Skills)
	reversedB := slices.Clone(skillsB)
	slices.Reverse(reversedB)
	return []Loadout{
		{Variant: 0},
		{Variant: 1},
		{Skills: skillsA, RunningStyle: int32(a.RunningStyle), Variant: 0},
		{Skills: skillsA[:len(skillsA)/2], Variant: 0},
		{Skills: []LoadoutSkill{}, Variant: 0},
		{Skills: skillsB, RunningStyle: 1, Variant: 0},
		{Skills: skillsA, RunningStyle: 4, Variant: 1},
		{Skills: reversedB, RunningStyle: 3, Variant: 1},
	}
}

// testLoadoutCounts returns the skill counts of each loadout, prefilled with its skill IDs
func testLoadoutCounts(a, b *Contestant, loadouts []Loadout) ([]H2HSkillCount, int) {
	lists := make([][]H2HSkillCount, len(loadouts))
	for m, l := range loadouts {
		switch {
		case l.Skills != nil:
			lists[m] = skillCountsOf(l.Skills)
		case l.Variant == 0:
			lists[m] = h2hSkillCounts(a.Skills)
		default:
			lists[m] = h2hSkillCounts(b.Skills)
		}
	}
	return loadoutCounts(lists)
}

func TestLoadoutBatchMultipleLoadoutsAndZeroSkillStride(t *testing.T) {
	f := newLoadoutFixture(t, 160)
	outA, outB, _, _ := f.runH2H(t)
	a, b := &f.config.ContestantA, &f.config.ContestantB
	loadouts := testLoadouts(a, b)
	trials, m := f.config.Trials, len(loadouts)
	batch := f.batch(loadouts)

	plain := make([]H2HTrialOutcome, m*trials)
	result, err := f.engine.RunLoadoutBatch(batch, plain, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if result.RacesSimulated != m*trials {
		t.Fatalf("simulated %d races, want %d", result.RacesSimulated, m*trials)
	}
	counted := make([]H2HTrialOutcome, m*trials)
	counts, stride := testLoadoutCounts(a, b, loadouts)
	if _, err := f.engine.RunLoadoutBatch(batch, counted, counts, stride); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plain, counted) {
		t.Fatal("outcomes differ between a skill stride of 0 and of", stride)
	}
	trialsOf := func(out []H2HTrialOutcome, k int) []H2HTrialOutcome { return out[k*trials : (k+1)*trials] }
	if !slices.Equal(trialsOf(plain, 0), outA) || !slices.Equal(trialsOf(plain, 1), outB) {
		t.Fatal("the loadouts that keep each side's skills differ from the head-to-head run")
	}
	if !slices.Equal(trialsOf(plain, 2), outA) {
		t.Fatal("spelling out contestant A's skills and style changed the outcomes")
	}
	for k := 3; k < m; k++ {
		if slices.Equal(trialsOf(plain, k), outA) {
			t.Fatalf("loadout %d has the same outcomes as contestant A", k)
		}
	}
	for k := range m {
		skillScore, points := int64(0), int64(0)
		for _, o := range trialsOf(plain, k) {
			skillScore += int64(o.UniqueSkillScore + o.RareSkillScore + o.NormalSkillScore)
		}
		activated := false
		for _, c := range counts[k*stride : (k+1)*stride] {
			if c.SkillId == 0 && (c.Activations != 0 || c.Events != 0 || c.TotalPoints != 0) {
				t.Fatalf("loadout %d: an unused skill slot holds counts: %+v", k, c)
			}
			if c.Activations > uint64(trials) {
				t.Fatalf("loadout %d: skill %d activated in %d of %d trials", k, c.SkillId, c.Activations, trials)
			}
			activated = activated || c.Activations > 0
			points += c.TotalPoints
		}
		if points != skillScore {
			t.Fatalf("loadout %d: skill counts hold %d points, outcomes %d", k, points, skillScore)
		}
		if loadouts[k].Skills != nil && len(loadouts[k].Skills) == 0 {
			if skillScore != 0 {
				t.Fatalf("loadout %d without skills scored %d skill points", k, skillScore)
			}
		} else if !activated {
			t.Fatalf("loadout %d: no skill activated in %d trials", k, trials)
		}
	}
	t.Logf("%d loadouts x %d trials, skill stride %d, GPU %v", m, trials, stride, result.UsedGPU)
}

func TestGpuCpuLoadoutBatchParity(t *testing.T) {
	if os.Getenv("UMANGO_PARITY_CHILD") == "1" {
		runLoadoutParityChild(t)
		return
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files := Files{Directory: filepath.Join(root, "racesim")}
	if len(files.Missing()) > 0 {
		t.Skip("racesim engine files missing")
	}
	if _, err := Open(files); err != nil {
		t.Skipf("race engine library does not support loadout batches: %v", err)
	}
	ttDir, err := races.TeamTrialResultsDirectory()
	if err != nil {
		t.Skip("no team trial results directory")
	}
	if _, err := ReadRecentTeamRounds(ttDir, 1); err != nil {
		t.Skipf("no saved team trial rounds: %v", err)
	}
	runChild := func(device string) string {
		cmd := exec.Command("go", "test", "-count=1", "-v", "-run", "^TestGpuCpuLoadoutBatchParity$", ".")
		cmd.Env = append(os.Environ(), "UMANGO_PARITY_CHILD=1", "RACESIM_DEVICE="+device)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("device=%s failed: %v\n%s", device, err, string(out))
		}
		return string(out)
	}
	gpuOut := runChild("gpu")
	cpuOut := runChild("cpu")
	if !strings.Contains(gpuOut, "USED_GPU:true") {
		t.Skipf("the GPU child ran on the CPU:\n%s", gpuOut)
	}
	if !strings.Contains(cpuOut, "USED_GPU:false") {
		t.Fatalf("the CPU child did not run on the CPU:\n%s", cpuOut)
	}
	gpuLine := extractParityLine(gpuOut)
	cpuLine := extractParityLine(cpuOut)
	if gpuLine == "" || cpuLine == "" {
		t.Fatalf("missing parity lines:\nGPU:\n%s\nCPU:\n%s", gpuOut, cpuOut)
	}
	if gpuLine != cpuLine {
		t.Fatalf("GPU vs CPU mismatch!\nGPU: %s\nCPU: %s", gpuLine, cpuLine)
	}
	t.Logf("BIT-EXACT MATCH: %s", gpuLine)
}

func runLoadoutParityChild(t *testing.T) {
	f := newLoadoutFixture(t, 320)
	a, b := &f.config.ContestantA, &f.config.ContestantB
	loadouts := testLoadouts(a, b)
	outcomes := make([]H2HTrialOutcome, len(loadouts)*f.config.Trials)
	counts, stride := testLoadoutCounts(a, b, loadouts)
	result, err := f.engine.RunLoadoutBatch(f.batch(loadouts), outcomes, counts, stride)
	if err != nil {
		t.Fatal(err)
	}
	hash := fnv.New64a()
	fmt.Fprint(hash, outcomes, counts)
	total := int64(0)
	for _, o := range outcomes {
		total += int64(o.TotalScore)
	}
	t.Logf("USED_GPU:%v", result.UsedGPU)
	t.Logf("PARITY_RESULT:loadouts=%d lobbies=%d races=%d hash=%x total=%d", len(loadouts), len(f.h2h.Lobbies), result.RacesSimulated, hash.Sum64(), total)
}
