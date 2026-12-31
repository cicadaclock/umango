package racesim

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/cicadaclock/umango/internal/data"
	"github.com/cicadaclock/umango/internal/db"
	"github.com/cicadaclock/umango/internal/races"
	"github.com/cicadaclock/umango/internal/veteran"
)

func TestH2HBuildLobbies(t *testing.T) {
	config := &H2HConfig{
		Courses: []db.TeamTrialRace{
			{CourseSetId: 5, RaceInstanceId: 50, Distance: 2000},
			{CourseSetId: 1, RaceInstanceId: 10, Distance: 1200},
			{CourseSetId: 4, RaceInstanceId: 40, Distance: 1800},
			{CourseSetId: 2, RaceInstanceId: 20, Distance: 1400},
			{CourseSetId: 3, RaceInstanceId: 30, Distance: 1600},
		},
		Conditions: []db.RaceCondition{
			{Season: 1, Weather: 1, GroundCondition: 1, Rate: 50},
			{Season: 2, Weather: 1, GroundCondition: 1, Rate: 50},
		},
	}
	pairs := []pairedRace{{runnerCount: 12, testSlot: 3, playerSlots: []int{3, 4, 5}}}
	lobbies := buildH2HLobbies(config, pairs, rand.New(rand.NewPCG(7, 0)))

	if len(lobbies) != 313 {
		t.Fatalf("got %d lobbies, want 313", len(lobbies))
	}
	seeds := 0
	seasons := map[int32]int{}
	gates := make([]int, 12)
	moods := map[uint8]int{}
	courses := map[int32]int{}
	for i, lobby := range lobbies {
		seeds += len(lobby.Seeds)
		want := H2HSeedsPerLobby
		if i == len(lobbies)-1 {
			want = 16
		}
		if len(lobby.Seeds) != want {
			t.Fatalf("lobby %d has %d seeds, want %d", i, len(lobby.Seeds), want)
		}
		if i > 0 && lobby.CourseSetId != lobbies[i-1].CourseSetId && distanceOf(config.Courses, lobby.CourseSetId) < distanceOf(config.Courses, lobbies[i-1].CourseSetId) {
			t.Fatalf("lobby %d runs a shorter course than the lobby before it", i)
		}
		seasons[lobby.Season]++
		courses[lobby.CourseSetId]++
		moods[lobby.Moods[0]]++
		for runner := range 12 {
			if lobby.Moods[runner] != lobby.Moods[0] {
				t.Fatalf("lobby %d: runner %d has mood %d, want the lobby mood %d", i, runner, lobby.Moods[runner], lobby.Moods[0])
			}
		}
		seen := make([]bool, 12)
		for gate := range 12 {
			runner := lobby.GateOrder[gate]
			if seen[runner] {
				t.Fatalf("lobby %d: runner %d holds two gates", i, runner)
			}
			seen[runner] = true
			if runner == 3 {
				gates[gate]++
			}
		}
	}
	if seeds != DefaultH2HTrials {
		t.Fatalf("got %d seeds, want %d", seeds, DefaultH2HTrials)
	}
	if seasons[1] < 156 || seasons[1] > 157 || seasons[2] < 156 || seasons[2] > 157 {
		t.Fatalf("unexpected season counts: %v", seasons)
	}
	for gate, count := range gates {
		if count < 26 || count > 27 {
			t.Fatalf("gate %d holds the runner under test %d times, want 26 or 27", gate, count)
		}
	}
	for mood := uint8(1); mood <= 5; mood++ {
		if moods[mood] < 62 || moods[mood] > 63 {
			t.Fatalf("mood %d appears %d times, want 62 or 63: %v", mood, moods[mood], moods)
		}
	}
	for id, count := range courses {
		if count < 62 || count > 63 {
			t.Fatalf("course %d has %d lobbies, want 62 or 63", id, count)
		}
	}

	config.MoodMode = H2HMoodGreat
	config.Trials = 640
	lobbies = buildH2HLobbies(config, pairs, rand.New(rand.NewPCG(7, 0)))
	if len(lobbies) != 20 {
		t.Fatalf("got %d lobbies for 640 trials, want 20", len(lobbies))
	}
	opponents := map[uint8]bool{}
	for i, lobby := range lobbies {
		for _, slot := range pairs[0].playerSlots {
			if lobby.Moods[slot] != uint8(H2HMoodGreat) {
				t.Fatalf("lobby %d: player runner %d has mood %d, want %d", i, slot, lobby.Moods[slot], H2HMoodGreat)
			}
		}
		for runner := 6; runner < 12; runner++ {
			if lobby.Moods[runner] < 1 || lobby.Moods[runner] > 5 {
				t.Fatalf("lobby %d: opponent %d has mood %d", i, runner, lobby.Moods[runner])
			}
			opponents[lobby.Moods[runner]] = true
		}
	}
	if len(opponents) != 5 {
		t.Fatalf("opponent moods cover %d of 5 moods", len(opponents))
	}
}

func distanceOf(courses []db.TeamTrialRace, courseSetId int32) int {
	return courses[slices.IndexFunc(courses, func(c db.TeamTrialRace) bool { return c.CourseSetId == int(courseSetId) })].Distance
}

func TestH2HSummarize(t *testing.T) {
	config := &H2HConfig{
		ContestantA: Contestant{Skills: []veteran.Skill{{SkillId: 1, Level: 1}, {SkillId: 2, Level: 1}}},
		ContestantB: Contestant{Skills: []veteran.Skill{{SkillId: 2, Level: 1}, {SkillId: 3, Level: 1}}},
		Courses: []db.TeamTrialRace{
			{CourseSetId: 1, RaceTrackId: 10, Distance: 1600, Ground: 1, Inout: 3},
			{CourseSetId: 2, RaceTrackId: 10, Distance: 1600, Ground: 1, Inout: 2},
			{CourseSetId: 3, RaceTrackId: 11, Distance: 1200, Ground: 1, Inout: 1},
		},
		TrackName:   func(trackId int) string { return map[int]string{10: "Kyoto", 11: "Tokyo"}[trackId] },
		SkillName:   func(skillId int) string { return fmt.Sprintf("skill %d", skillId) },
		SkillRarity: func(skillId int) int { return skillId },
	}
	var lobbyOne, lobbyTwo H2HLobby
	lobbyOne = H2HLobby{CourseSetId: 1, Seeds: make([]int32, 2)}
	lobbyOne.Moods[0] = 3
	lobbyTwo = H2HLobby{CourseSetId: 3, Seeds: make([]int32, 2)}
	lobbyTwo.Moods[0] = 5
	run := &H2HRun{
		Lobbies:   []H2HLobby{lobbyOne, lobbyTwo},
		TestSlots: []int{0},
		OutcomesA: []H2HTrialOutcome{
			{TotalScore: 100, PlaceScore: 10, FinishOrder: 0, Flags: H2HFlagFullSpurt},
			{TotalScore: 200, PlaceScore: 20, FinishOrder: 3},
			{TotalScore: 300, PlaceScore: 30, FinishOrder: 1, Flags: H2HFlagFullSpurt | H2HFlagHPOut},
			{TotalScore: 400, PlaceScore: 40, FinishOrder: 0, Flags: H2HFlagFullSpurt},
		},
		OutcomesB: []H2HTrialOutcome{
			{TotalScore: 100, FinishOrder: 1},
			{TotalScore: 100, FinishOrder: 5, Flags: H2HFlagHPOut},
			{TotalScore: 500, FinishOrder: 0, Flags: H2HFlagFullSpurt},
			{TotalScore: 200, FinishOrder: 2},
		},
		SkillsA:        []H2HSkillCount{{SkillId: 1, Activations: 2, Events: 3, TotalPoints: 400}, {SkillId: 2, Activations: 4, TotalPoints: 400}},
		SkillsB:        []H2HSkillCount{{SkillId: 2, Activations: 1, TotalPoints: 100}, {SkillId: 3, Activations: 3, TotalPoints: 1200}},
		RacesSimulated: 8,
		UsedGPU:        true,
	}
	report := SummarizeH2H(config, run)

	if report.TotalTrials != 4 || report.RacesSimulated != 8 || !report.UsedGPU {
		t.Fatalf("unexpected totals: %+v", report)
	}
	if report.AAheadCount != 2 || report.BAheadCount != 1 || report.TieCount != 1 {
		t.Fatalf("unexpected ahead counts: %d %d %d", report.AAheadCount, report.BAheadCount, report.TieCount)
	}
	if report.AAheadRate != 0.5 || report.BAheadRate != 0.25 || report.TieRate != 0.25 {
		t.Fatalf("unexpected ahead rates: %v %v %v", report.AAheadRate, report.BAheadRate, report.TieRate)
	}
	if !slices.Equal(report.Deltas, []int{0, 100, -200, 200}) {
		t.Fatalf("unexpected deltas: %v", report.Deltas)
	}

	a := &report.StatsA
	if a.Mean != 250 || a.Min != 100 || a.Max != 400 || a.Median != 200 || a.P75 != 300 {
		t.Fatalf("unexpected score stats: %+v", a)
	}
	wantStdDev := math.Sqrt((150*150 + 50*50 + 50*50 + 150*150) / 3.0)
	if math.Abs(a.StdDev-wantStdDev) > 1e-12 {
		t.Fatalf("StdDev = %v, want %v", a.StdDev, wantStdDev)
	}
	if a.WinRate != 0.5 || a.Top3Rate != 0.75 || a.AvgPlace != 2 || a.FullSpurtRate != 0.75 || a.HPOutRate != 0.25 {
		t.Fatalf("unexpected rates: %+v", a)
	}
	if a.PlaceCounts[0] != 2 || a.PlaceCounts[1] != 1 || a.PlaceCounts[3] != 1 {
		t.Fatalf("unexpected place counts: %v", a.PlaceCounts)
	}
	if a.Breakdown[H2HScorePlace] != 25 || a.Breakdown[H2HScoreRushed] != 0 {
		t.Fatalf("unexpected breakdown: %v", a.Breakdown)
	}
	// The best of 5 of {100, 200, 300, 400} weighs value i by ((i+1)/4)^5 - (i/4)^5
	if want := (100.0*1 + 200*31 + 300*211 + 400*781) / 1024; math.Abs(a.BestOf5Mean-want) > 1e-9 {
		t.Fatalf("BestOf5Mean = %v, want %v", a.BestOf5Mean, want)
	}
	tenth := func(x float64) float64 { return math.Pow(x, 10) }
	if want := 100*tenth(0.25) + 200*(tenth(0.5)-tenth(0.25)) + 300*(tenth(0.75)-tenth(0.5)) + 400*(1-tenth(0.75)); math.Abs(a.BestOf10Mean-want) > 1e-9 {
		t.Fatalf("BestOf10Mean = %v, want %v", a.BestOf10Mean, want)
	}

	d := &report.Delta
	wantErr := wantStdDevDelta() / 2
	if d.Mean != 25 || d.Min != -200 || d.Max != 200 || d.P10 != -200 || d.Median != 0 || d.P90 != 200 {
		t.Fatalf("unexpected delta stats: %+v", d)
	}
	if math.Abs(d.StdErr-wantErr) > 1e-12 || math.Abs(d.CI95Half-1.96*wantErr) > 1e-12 {
		t.Fatalf("StdErr = %v, CI95Half = %v, want %v", d.StdErr, d.CI95Half, wantErr)
	}
	wantZ := 25 / wantErr
	if math.Abs(d.ZScore-wantZ) > 1e-12 || math.Abs(d.PValue-math.Erfc(wantZ/math.Sqrt2)) > 1e-12 || d.Significant {
		t.Fatalf("ZScore = %v, PValue = %v, Significant = %v", d.ZScore, d.PValue, d.Significant)
	}

	if len(report.Courses) != 2 {
		t.Fatalf("got %d course summaries, want 2", len(report.Courses))
	}
	tokyo, kyoto := report.Courses[0], report.Courses[1]
	if tokyo.Name != "Tokyo 1200m" || kyoto.Name != "Kyoto 1600m (Outer)" {
		t.Fatalf("unexpected course names: %q, %q", tokyo.Name, kyoto.Name)
	}
	if tokyo.Trials != 2 || tokyo.MeanA != 350 || tokyo.MeanB != 350 || tokyo.Delta != 0 || tokyo.AAheadRate != 0.5 ||
		tokyo.WinRateA != 0.5 || tokyo.WinRateB != 0.5 || tokyo.SpurtRateA != 1 || tokyo.SpurtRateB != 0.5 || tokyo.HPOutRateA != 0.5 {
		t.Fatalf("unexpected Tokyo summary: %+v", tokyo)
	}
	if kyoto.Trials != 2 || kyoto.MeanA != 150 || kyoto.MeanB != 100 || kyoto.Delta != 50 || kyoto.AAheadRate != 0.5 ||
		kyoto.WinRateA != 0.5 || kyoto.WinRateB != 0 || kyoto.HPOutRateB != 0.5 {
		t.Fatalf("unexpected Kyoto summary: %+v", kyoto)
	}

	if report.Moods[2].Trials != 2 || report.Moods[2].MeanA != 150 || report.Moods[2].Delta != 50 ||
		report.Moods[4].Trials != 2 || report.Moods[4].MeanA != 350 || report.Moods[4].Mood != 5 ||
		report.Moods[0].Trials != 0 {
		t.Fatalf("unexpected mood summaries: %+v", report.Moods)
	}

	if len(report.Skills) != 3 {
		t.Fatalf("got %d skills, want the union of 3: %+v", len(report.Skills), report.Skills)
	}
	// Largest difference in points first: skill 3 (-300), skill 1 (+100), skill 2 (+75)
	wantOrder := []int{3, 1, 2}
	for i, id := range wantOrder {
		if report.Skills[i].SkillId != id {
			t.Fatalf("skill %d is %d, want %d: %+v", i, report.Skills[i].SkillId, id, report.Skills)
		}
	}
	one, two, three := report.Skills[1], report.Skills[2], report.Skills[0]
	if !one.OwnedA || one.OwnedB || one.ProcRateA != 0.5 || one.AvgPointsA != 100 || one.DeltaPoints != 100 || one.Name != "skill 1" || one.Rarity != 1 {
		t.Fatalf("unexpected skill 1: %+v", one)
	}
	if !two.OwnedA || !two.OwnedB || two.ProcRateA != 1 || two.ProcRateB != 0.25 || two.DeltaPoints != 75 {
		t.Fatalf("unexpected skill 2: %+v", two)
	}
	if three.OwnedA || !three.OwnedB || three.AvgPointsB != 300 || three.DeltaPoints != -300 {
		t.Fatalf("unexpected skill 3: %+v", three)
	}

	// A run without any difference is never significant
	run.OutcomesB = run.OutcomesA
	if same := SummarizeH2H(config, run).Delta; same.PValue != 1 || same.Significant || same.ZScore != 0 {
		t.Fatalf("unexpected delta of equal runs: %+v", same)
	}
}

func wantStdDevDelta() float64 {
	return math.Sqrt((25*25 + 75*75 + 225*225 + 175*175) / 3.0)
}

// testTeamRound returns a saved team round of 12 runners, whose first three are the player's
func testTeamRound(t *testing.T, playerCharas, playerTrained []int, opponentBase int) TeamRound {
	t.Helper()
	saved := savedTeamRace{RaceType: teamStadiumRaceType}
	for i := range 12 {
		entry := map[string]any{
			"viewer_id":                  777,
			"frame_order":                i + 1,
			"team_id":                    2,
			"team_member_id":             i + 1,
			"chara_id":                   opponentBase + i,
			"trained_chara_id":           opponentBase + i,
			"final_grade":                10 + i%4,
			"speed":                      500 + i,
			"stamina":                    500,
			"pow":                        500,
			"guts":                       500,
			"wiz":                        500,
			"popularity":                 1,
			"popularity_mark_rank_array": []int{3, 3, 3},
			"npc_type":                   20,
			"mob_id":                     99,
			"trainer_name":               "npc",
			"skill_array":                []veteran.Skill{{SkillId: 900000, Level: 1}},
		}
		if i < 3 {
			entry["team_id"] = playerTeamId
			entry["team_member_id"] = i + 1
			entry["chara_id"] = playerCharas[i]
			entry["trained_chara_id"] = playerTrained[i]
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		saved.Runners = append(saved.Runners, savedTeamHorse{HorseIndex: i, Entry: raw})
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	return TeamRound{Category: 2, RunnerCount: 12, SavedRace: raw}
}

func TestH2HBuildPairedSavedRaces(t *testing.T) {
	config := &H2HConfig{
		Rounds: []TeamRound{
			testTeamRound(t, []int{101, 102, 103}, []int{1, 2, 3}, 200),
			testTeamRound(t, []int{104, 105, 106}, []int{4, 5, 6}, 300),
		},
		ContestantA: Contestant{
			TrainedCharaId: 1, CardId: 10101, CharaId: 101, Speed: 1200, Stamina: 1000, Power: 1000, Guts: 1000, Wit: 1000,
			RunningStyle: 2, FinalGrade: 20, ProperGround: [2]int{8, 1}, Skills: []veteran.Skill{{SkillId: 100011, Level: 3}},
		},
		ContestantB: Contestant{
			TrainedCharaId: 2, CardId: 10201, CharaId: 102, Speed: 800, Stamina: 800, Power: 800, Guts: 800, Wit: 800,
			RunningStyle: 3, FinalGrade: 8, Skills: []veteran.Skill{{SkillId: 100021, Level: 1}},
		},
	}
	pairs, err := buildPairedSavedRaces(config.Rounds, &config.ContestantA, &config.ContestantB)
	if err != nil {
		t.Fatal(err)
	}
	if len(pairs) != 2 {
		t.Fatalf("got %d pairs, want 2", len(pairs))
	}

	type entry struct {
		TeamId         int             `json:"team_id"`
		TeamMemberId   int             `json:"team_member_id"`
		FrameOrder     int             `json:"frame_order"`
		CharaId        int             `json:"chara_id"`
		TrainedCharaId int             `json:"trained_chara_id"`
		Speed          int             `json:"speed"`
		Popularity     int             `json:"popularity"`
		NpcType        int             `json:"npc_type"`
		MobId          int             `json:"mob_id"`
		ViewerId       int             `json:"viewer_id"`
		RunningStyle   int             `json:"running_style"`
		TrainerName    string          `json:"trainer_name"`
		Skills         []veteran.Skill `json:"skill_array"`
		ItemIds        []int           `json:"item_id_array"`
		MarkRanks      []int           `json:"popularity_mark_rank_array"`
	}
	decode := func(saved []byte) []entry {
		var race savedTeamRace
		if err := json.Unmarshal(saved, &race); err != nil {
			t.Fatal(err)
		}
		entries := make([]entry, len(race.Runners))
		for i := range race.Runners {
			if err := json.Unmarshal(race.Runners[i].Entry, &entries[i]); err != nil {
				t.Fatal(err)
			}
		}
		return entries
	}
	checkRace := func(name string, entries []entry) {
		popularity := make([]int, len(entries))
		charas := map[int]bool{}
		for i, e := range entries {
			popularity[i] = e.Popularity
			if charas[e.CharaId] {
				t.Fatalf("%s: chara %d appears twice", name, e.CharaId)
			}
			charas[e.CharaId] = true
			if e.ViewerId != 777 {
				t.Fatalf("%s: runner %d lost its other fields", name, i)
			}
		}
		slices.Sort(popularity)
		for i, p := range popularity {
			if p != i+1 {
				t.Fatalf("%s: popularity is not a ranking of 1..12: %v", name, popularity)
			}
		}
	}

	a0, b0 := decode(pairs[0].savedA), decode(pairs[0].savedB)
	checkRace("round 0 A", a0)
	checkRace("round 0 B", b0)
	if pairs[0].testSlot != 0 || pairs[0].runnerCount != 12 || !slices.Equal(pairs[0].playerSlots, []int{0, 1, 2}) {
		t.Fatalf("unexpected pair: %+v", pairs[0])
	}
	// The tested runner takes the slot of contestant A, who keeps the slot's team fields
	if got := a0[0]; got.CharaId != 101 || got.TrainedCharaId != 1 || got.Speed != 1200 || got.TeamId != 1 || got.TeamMemberId != 1 ||
		got.FrameOrder != 1 || got.TrainerName != "player" || got.NpcType != 0 || got.MobId != 0 || got.RunningStyle != 2 ||
		len(got.ItemIds) != 0 || !slices.Equal(got.MarkRanks, []int{1, 1, 1}) || !slices.Equal(got.Skills, config.ContestantA.Skills) {
		t.Fatalf("unexpected contestant A entry: %+v", got)
	}
	if got := b0[0]; got.CharaId != 102 || got.TrainedCharaId != 2 || got.Speed != 800 || got.TeamId != 1 || got.TeamMemberId != 1 ||
		got.FrameOrder != 1 || !slices.Equal(got.Skills, config.ContestantB.Skills) {
		t.Fatalf("unexpected contestant B entry: %+v", got)
	}
	// The strongest runner is the favorite and the weakest is last
	if a0[0].Popularity != 1 {
		t.Fatalf("contestant A is popularity %d, want 1", a0[0].Popularity)
	}
	if b0[0].Popularity == 1 {
		t.Fatal("contestant B is the favorite despite its low grade")
	}
	// Teammate 102 shares a chara with contestant B, so another teammate stands in for it in both races
	if a0[1].CharaId != 104 || b0[1].CharaId != 104 || a0[1].TeamMemberId != 2 || a0[1].FrameOrder != 2 || a0[1].TeamId != 1 {
		t.Fatalf("unexpected stand-in: %+v / %+v", a0[1], b0[1])
	}
	for i := 1; i < 12; i++ {
		if a0[i].CharaId != b0[i].CharaId || a0[i].TrainedCharaId != b0[i].TrainedCharaId {
			t.Fatalf("slot %d differs between the races: %+v / %+v", i, a0[i], b0[i])
		}
	}

	// Neither contestant is on the team of round 1, so the first player's runner is the tested runner
	a1, b1 := decode(pairs[1].savedA), decode(pairs[1].savedB)
	checkRace("round 1 A", a1)
	checkRace("round 1 B", b1)
	if pairs[1].testSlot != 0 || a1[0].CharaId != 101 || b1[0].CharaId != 102 || a1[1].CharaId != 105 || b1[2].CharaId != 106 {
		t.Fatalf("unexpected round 1: %+v / %+v", a1[:3], b1[:3])
	}
}

func TestGpuCpuH2HBatchParity(t *testing.T) {
	if os.Getenv("UMANGO_PARITY_CHILD") == "1" {
		runH2HParityChild(t)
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
		t.Skipf("race engine library does not support head-to-head runs: %v", err)
	}
	ttDir, err := races.TeamTrialResultsDirectory()
	if err != nil {
		t.Skip("no team trial results directory")
	}
	if _, err := ReadRecentTeamRounds(ttDir, 1); err != nil {
		t.Skipf("no saved team trial rounds: %v", err)
	}
	runChild := func(device string) string {
		cmd := exec.Command("go", "test", "-count=1", "-v", "-run", "^TestGpuCpuH2HBatchParity$", ".")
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

func runH2HParityChild(t *testing.T) {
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
	byCategory, err := ReadRecentTeamRounds(ttDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	round := &byCategory[slices.Min(slices.Collect(maps.Keys(byCategory)))][0]
	var horses [2]races.RaceHorseData
	for i := range horses {
		var saved savedTeamRace
		if err := json.Unmarshal(round.SavedRace, &saved); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(saved.Runners[round.Team[i].Index].Entry, &horses[i]); err != nil {
			t.Fatal(err)
		}
	}
	var courses []db.TeamTrialRace
	for _, c := range ds.TeamTrialPool() {
		if races.TeamTrialCategory(c.Distance, c.Ground) == races.DistanceType(round.Category) {
			courses = append(courses, c)
			if len(courses) == 2 {
				break
			}
		}
	}
	config := &H2HConfig{
		Engine:      engine,
		ContestantA: ContestantFromRaceHorse(horses[0], "A"),
		ContestantB: ContestantFromRaceHorse(horses[1], "B"),
		Category:    races.DistanceType(round.Category),
		Trials:      96,
		Rounds:      []TeamRound{*round},
		Courses:     courses,
		Conditions:  ds.RaceConditions(),
		ScoreRules:  ds.ScoreRules(),
		Seed:        1234,
	}
	var stop atomic.Bool
	report, err := RunH2H(config, &stop)
	if err != nil {
		t.Fatal(err)
	}
	hash := fnv.New64a()
	fmt.Fprint(hash, report.ScoresA, report.ScoresB, report.StatsA.PlaceCounts, report.StatsB.PlaceCounts)
	for _, skill := range report.Skills {
		fmt.Fprint(hash, skill.SkillId, skill.ProcRateA, skill.ProcRateB, skill.AvgPointsA, skill.AvgPointsB)
	}
	t.Logf("PARITY_RESULT:trials=%d hash=%x meanA=%v meanB=%v", report.TotalTrials, hash.Sum64(), report.StatsA.Mean, report.StatsB.Mean)
}

func TestOpenMasterPath(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files := Files{Directory: filepath.Join(root, "racesim")}
	if len(files.Missing()) > 0 {
		t.Skipf("engine files missing: %v", files.Missing())
	}
	// Missing master.mdb path falls back to master_sim.db cleanly
	fallback := files
	fallback.MasterPath = filepath.Join(t.TempDir(), "missing-master.mdb")
	if _, err := Open(fallback); err != nil {
		t.Fatalf("open with missing MasterPath failed: %v", err)
	}
	masterPath, err := db.DBPath()
	if err != nil {
		t.Skipf("no game master.mdb path: %v", err)
	}
	if _, err := os.Stat(masterPath); err != nil {
		t.Skipf("game master.mdb absent: %v", err)
	}
	live := files
	live.MasterPath = masterPath
	engine, err := Open(live)
	if err != nil {
		t.Fatalf("open with live master.mdb failed: %v", err)
	}
	// Verify a skill present in master.mdb (and evolved skills) is recognized by the engine
	ds, err := data.Init()
	if err != nil {
		t.Skipf("data.Init: %v", err)
	}
	ttDir, err := races.TeamTrialResultsDirectory()
	if err != nil {
		t.Skip(err)
	}
	byCategory, err := ReadRecentTeamRounds(ttDir, 1)
	if err != nil || len(byCategory[int(races.Dirt)]) == 0 {
		t.Skip("no saved Dirt TT rounds")
	}
	round := byCategory[int(races.Dirt)][0]
	var courses []db.TeamTrialRace
	for _, c := range ds.TeamTrialPool() {
		if races.TeamTrialCategory(c.Distance, c.Ground) == races.Dirt {
			courses = append(courses, c)
		}
	}
	var saved savedTeamRace
	if err := json.Unmarshal(round.SavedRace, &saved); err != nil {
		t.Fatal(err)
	}
	var horse races.RaceHorseData
	if err := json.Unmarshal(saved.Runners[round.Team[0].Index].Entry, &horse); err != nil {
		t.Fatal(err)
	}
	// Evolved & gold skills from recent game updates, plus 106902111 (only in live master.mdb)
	checkSkills := []int{101001111, 101001211, 202531, 202551, 106902111}
	contestant := ContestantFromRaceHorse(horse, "LiveMasterTest")
	contestant.RunningStyle = int(races.Pace)
	contestant.Skills = make([]veteran.Skill, len(checkSkills))
	for i, sid := range checkSkills {
		contestant.Skills[i] = veteran.Skill{SkillId: sid, Level: 1}
	}
	config := &H2HConfig{
		Engine:      engine,
		ContestantA: contestant,
		ContestantB: contestant,
		Category:    races.Dirt,
		Trials:      64,
		Rounds:      []TeamRound{round},
		Courses:     courses[:2],
		Conditions:  ds.RaceConditions(),
		ScoreRules:  ds.ScoreRules(),
		SkillName:   ds.SkillName,
		SkillRarity: ds.SkillRarity,
		Seed:        42,
	}
	var stop atomic.Bool
	report, err := RunH2H(config, &stop)
	if err != nil {
		t.Fatalf("RunH2H: %v", err)
	}
	byID := make(map[int]H2HSkillComparison, len(report.Skills))
	for _, s := range report.Skills {
		byID[s.SkillId] = s
	}
	for _, sid := range checkSkills {
		s, ok := byID[sid]
		if !ok {
			t.Errorf("skill %d missing from report", sid)
			continue
		}
		if s.ProcRateA <= 0 || s.AvgPointsA <= 0 {
			t.Errorf("skill %d (%s) did not activate from live master.mdb: proc=%.1f%% pts=%.1f", sid, s.Name, s.ProcRateA*100, s.AvgPointsA)
		} else {
			t.Logf("skill %d (%s): proc=%.1f%% pts=%.1f", sid, s.Name, s.ProcRateA*100, s.AvgPointsA)
		}
	}
}
