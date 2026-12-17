package racesim

import (
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cicadaclock/umango/internal/data"
	"github.com/cicadaclock/umango/internal/db"
	"github.com/cicadaclock/umango/internal/races"
)

func TestNewScoreRulesEvolved(t *testing.T) {
	rows := []db.ScoreRule{
		{ConditionType: scoreSkill, Value1: scoreSkillNormal, Value2: 0, Score: 500},
		{ConditionType: scoreSkill, Value1: scoreSkillRare, Value2: 0, Score: 1200},
		{ConditionType: scoreSkill, Value1: scoreSkillFirstUnique, Value2: 1, Score: 1500},
		{ConditionType: scoreSkill, Value1: scoreSkillFirstUnique + 2, Value2: 10, Score: 3000},
		{ConditionType: scoreSkill, Value1: scoreSkillEvolved, Value2: 0, Score: 1200},
	}
	rules := newScoreRules(rows)
	if rules.NormalSkill != 500 || rules.RareSkill != 1200 || rules.EvolvedSkill != 1200 {
		t.Fatalf("unexpected skill scores: normal=%d rare=%d evolved=%d", rules.NormalSkill, rules.RareSkill, rules.EvolvedSkill)
	}
	if rules.UniqueSkill[0][0] != 1500 || rules.UniqueSkill[2][9] != 3000 {
		t.Fatalf("unexpected unique skill scores: %v", rules.UniqueSkill)
	}
}

func TestPossibleSkillProbeCoversAllGates(t *testing.T) {
	courses := []db.TeamTrialRace{{CourseSetId: 10101, RaceInstanceId: 3003, Distance: 1200, Ground: 1}}
	conds := []db.RaceCondition{
		{Season: 1, Weather: 1, GroundCondition: 1, Rate: 50},
		{Season: 2, Weather: 2, GroundCondition: 2, Rate: 50},
	}
	const runners = 12
	const runnerIdx = 4
	probes := possibleSkillProbeLobbies(courses, conds, runners, runnerIdx)
	if len(probes) != runners {
		t.Fatalf("got %d probes, want %d", len(probes), runners)
	}
	seenGates := make([]bool, runners)
	for _, p := range probes {
		for g := range runners {
			if int(p.GateOrder[g]) == runnerIdx {
				seenGates[g] = true
			}
		}
	}
	for g, ok := range seenGates {
		if !ok {
			t.Fatalf("runner never probed at gate %d", g)
		}
	}
}

func TestBuildSurveyRoundsStratifiedWave32(t *testing.T) {
	courses := []db.TeamTrialRace{
		{CourseSetId: 1, RaceInstanceId: 1, Distance: 1200, Ground: 1},
		{CourseSetId: 2, RaceInstanceId: 2, Distance: 1400, Ground: 1},
		{CourseSetId: 3, RaceInstanceId: 3, Distance: 1400, Ground: 1},
		{CourseSetId: 4, RaceInstanceId: 4, Distance: 1600, Ground: 1},
	}
	conds := []db.RaceCondition{
		{Season: 1, Weather: 1, GroundCondition: 1, Rate: 50},
		{Season: 2, Weather: 1, GroundCondition: 1, Rate: 50},
	}
	cfg := &SkillSurveyConfig{
		Round:      &TeamRound{Seed: 42, RunnerCount: 12},
		Runner:     &TeamRunner{Index: 3},
		Courses:    courses,
		Conditions: conds,
	}
	rounds := buildSurveyRounds(courses, cfg, rand.New(rand.NewPCG(42, 0)))
	if len(rounds) != SkillSurveyLobbiesPerCourse {
		t.Fatalf("got %d rounds, want %d", len(rounds), SkillSurveyLobbiesPerCourse)
	}
	seasonCounts := map[int32]int{}
	gateCounts := make([]int, 12)
	for r, round := range rounds {
		if len(round) != len(courses) {
			t.Fatalf("round %d: got %d lobbies, want %d", r, len(round), len(courses))
		}
		for _, lobby := range round {
			if len(lobby.Seeds) != SkillSurveySeedsPerLobby {
				t.Fatalf("got %d seeds, want %d", len(lobby.Seeds), SkillSurveySeedsPerLobby)
			}
			seasonCounts[lobby.Season]++
			found := false
			for g := range 12 {
				if lobby.GateOrder[g] == 3 {
					gateCounts[g]++
					found = true
				}
			}
			if !found {
				t.Fatal("runner missing from lobby gate order")
			}
		}
	}
	// 12 total lobbies with 50/50 season weights -> exact 6/6 split
	if seasonCounts[1] != 6 || seasonCounts[2] != 6 {
		t.Fatalf("unexpected stratified season counts: %v", seasonCounts)
	}
	// 12 total lobbies across 12 gates -> exact 1 per gate
	for g, cnt := range gateCounts {
		if cnt != 1 {
			t.Fatalf("gate %d count = %d, want 1", g, cnt)
		}
	}
}

func TestGpuCpuSkillBatchParity(t *testing.T) {
	if os.Getenv("UMANGO_PARITY_CHILD") == "1" {
		runParityChild(t)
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
	ttDir, err := races.TeamTrialResultsDirectory()
	if err != nil {
		t.Skip("no team trial results directory")
	}
	if _, err := ReadLatestTeamRounds(ttDir); err != nil {
		t.Skipf("no saved team trial rounds: %v", err)
	}
	runChild := func(device string) string {
		cmd := exec.Command("go", "test", "-v", "-run", "^TestGpuCpuSkillBatchParity$", ".")
		cmd.Env = append(os.Environ(), "UMANGO_PARITY_CHILD=1", "RACESIM_DEVICE="+device)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("device=%s failed: %v\n%s", device, err, string(out))
		}
		return string(out)
	}
	gpuOut := runChild("gpu")
	cpuOut := runChild("cpu")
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

func extractParityLine(out string) string {
	const prefix = "PARITY_RESULT:"
	for i := 0; i+len(prefix) <= len(out); i++ {
		if out[i:i+len(prefix)] == prefix {
			end := i
			for end < len(out) && out[end] != '\n' {
				end++
			}
			return out[i:end]
		}
	}
	return ""
}

func runParityChild(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := Open(Files{Directory: filepath.Join(root, "racesim")})
	if err != nil {
		t.Fatal(err)
	}
	ds, err := data.Init()
	if err != nil {
		t.Fatal(err)
	}
	ttDir, err := races.TeamTrialResultsDirectory()
	if err != nil {
		t.Fatal(err)
	}
	rounds, err := ReadLatestTeamRounds(ttDir)
	if err != nil {
		t.Fatal(err)
	}
	var round *TeamRound
	for i := range rounds {
		if rounds[i].Category == 1 {
			round = &rounds[i]
			break
		}
	}
	if round == nil {
		t.Fatal("no Short round")
	}
	var courses []db.TeamTrialRace
	for _, c := range ds.TeamTrialPool() {
		if int(races.TeamTrialCategory(c.Distance, c.Ground)) == 1 {
			courses = append(courses, c)
			if len(courses) == 2 {
				break
			}
		}
	}
	race, err := engine.Prepare(round.SavedRace)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Release(race)

	testSkills := []int32{200014, 200152, 200154, 200282, 200331, 201591, 201611, 201631}
	testReplaced := []int32{0, 0, 0, 0, 200332, 0, 0, 0}
	rules := newScoreRules(ds.ScoreRules())
	var order [MaxRunners]uint8
	for g := range round.RunnerCount {
		order[g] = uint8(g)
	}
	seeds := make([]int32, 16)
	for i := range seeds {
		seeds[i] = int32(1000 + i*7919)
	}
	lobbies := []SkillLobby{
		{
			CourseSetId:     int32(courses[0].CourseSetId),
			RaceInstanceId:  int32(courses[0].RaceInstanceId),
			Season:          1,
			Weather:         1,
			GroundCondition: 1,
			GateOrder:       order,
			Seeds:           seeds,
		},
		{
			CourseSetId:     int32(courses[1].CourseSetId),
			RaceInstanceId:  int32(courses[1].RaceInstanceId),
			Season:          1,
			Weather:         1,
			GroundCondition: 1,
			GateOrder:       order,
			Seeds:           seeds,
		},
	}
	batch := SkillBatch{
		Runner:           round.Team[0].Index,
		SkillIds:         testSkills,
		ReplacedSkillIds: testReplaced,
		Lobbies:          lobbies,
		Rules:            &rules,
	}
	tallies := make([]SkillTally, len(testSkills))
	res, err := engine.RunSkillBatch(race, &batch, tallies)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PARITY_RESULT:base=%d/%d tallies=%v", res.BaselineScore, res.BaselineWins, tallies)
}
