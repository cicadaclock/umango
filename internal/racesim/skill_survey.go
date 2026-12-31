package racesim

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"time"

	"github.com/cicadaclock/umango/internal/db"
)

const (
	// Seeds simulated per base lobby, aligned to the GPU V2 Wave32 subgroup width
	SkillSurveySeedsPerLobby = 32
	// Stratified (condition, gate order) lobbies simulated per course in a complete skill survey
	SkillSurveyLobbiesPerCourse = 3
	// Races per course of a complete skill survey
	SkillSurveyRaces = SkillSurveyLobbiesPerCourse * SkillSurveySeedsPerLobby
	// Lone Wolf, which skill surveys leave out
	excludedSkillId = 201641
)

// MaxRunners is the most runners in one race
const MaxRunners = 18

// team_stadium_raw_score condition types that a simulated race can earn
const (
	scoreMargin = iota + 1
	scoreLongShot
	scorePlace
	scoreTargetTime
	scoreRushed
	scoreRushedPerSecond
	scoreStrongStart
	scoreSkill
	scorePositioning
)

// skill_data rarities as a score condition
const (
	scoreSkillNormal      = 1
	scoreSkillRare        = 2
	scoreSkillFirstUnique = 3
	scoreSkillEvolved     = 6
)

// ScoreRules holds the base scores of a team trial race. The engine library reads this layout, so
// the fields stay in the order of its ScoreRules.
type ScoreRules struct {
	// By finish order, counted from 0
	Place [12]int32
	// By winning margin, from Nose to Distance
	Margin [21]int32
	// By the number of tenths of a second under the standard course time
	TargetTime [21]int32
	// By rarity from the first unique rarity (3..5), then by skill level from 1
	UniqueSkill  [3][10]int32
	EvolvedSkill int32
	RareSkill    int32
	NormalSkill  int32
	LongShot     int32
	// A long shot finishes within this place, counted from 1
	LongShotPlace int32
	// A long shot is this favorite or lower
	LongShotPopularity int32
	Rushed             int32
	RushedPerSecond    int32
	StrongStart        int32
	// Ahead of all runners of the same running style going into the mid-race and the late race
	Positioning [2]int32
}

// newScoreRules arranges the rows of team_stadium_raw_score. Rows of other condition types never
// occur in saved team trial results, and a simulated race does not earn them.
func newScoreRules(rows []db.ScoreRule) ScoreRules {
	var rules ScoreRules
	for i := range rows {
		value, other, score := rows[i].Value1, rows[i].Value2, int32(rows[i].Score)
		switch rows[i].ConditionType {
		case scoreMargin:
			rules.Margin[value] = score
		case scoreLongShot:
			rules.LongShot, rules.LongShotPlace, rules.LongShotPopularity = score, int32(value), int32(other)
		case scorePlace:
			rules.Place[value-1] = score
		case scoreTargetTime:
			rules.TargetTime[value] = score
		case scoreRushed:
			rules.Rushed = score
		case scoreRushedPerSecond:
			rules.RushedPerSecond = score
		case scoreStrongStart:
			rules.StrongStart = score
		case scoreSkill:
			switch value {
			case scoreSkillNormal:
				rules.NormalSkill = score
			case scoreSkillRare:
				rules.RareSkill = score
			case scoreSkillEvolved:
				rules.EvolvedSkill = score
			default:
				if idx := value - scoreSkillFirstUnique; idx >= 0 && idx < len(rules.UniqueSkill) && other > 0 && other <= len(rules.UniqueSkill[idx]) {
					rules.UniqueSkill[idx][other-1] = score
				}
			}
		case scorePositioning:
			rules.Positioning[value-1] = score
		}
	}
	return rules
}

// SkillLobby is one base lobby (course, conditions and gate order) with its list of race seeds
type SkillLobby struct {
	CourseSetId, RaceInstanceId      int32
	Season, Weather, GroundCondition int32
	// Index in the saved race of the runner at each gate
	GateOrder [MaxRunners]uint8
	Seeds     []int32
}

// SkillBatch is one engine call's lobbies and candidate skills
type SkillBatch struct {
	// Index in the saved race of the runner under test
	Runner int
	// Candidate skills, in ascending order
	SkillIds []int32
	// For each skill, the lower tier that the runner owns and the skill would replace, otherwise 0
	ReplacedSkillIds []int32
	Lobbies          []SkillLobby
	Rules            *ScoreRules
	// Optional non-zero cancellation flag checked by the engine during long batches
	Stop *uint32
}

// SkillTally holds accumulated counts for one candidate skill across a batch. The engine library
// writes this layout, so the fields stay in the order of its SkillTally.
type SkillTally struct {
	Activations int64
	WinDelta    int64
	ScoreDelta  int64
}

// SkillBatchResult holds the baseline totals and race count returned by Engine.RunSkillBatch
type SkillBatchResult struct {
	BaselineScore  int64
	BaselineWins   int64
	RacesSimulated int
}

// SkillSurveyConfig selects the runner and the pool of races of a skill survey
type SkillSurveyConfig struct {
	Engine *Engine
	// The team trial round whose field runs on every course
	Round *TeamRound
	// The runner under test
	Runner *TeamRunner
	// The courses of the pool
	Courses []db.TeamTrialRace
	// The conditions from which each race draws
	Conditions []db.RaceCondition
	// The skills that a runner can learn
	Skills []db.GeneralSkill
	// The rows of team_stadium_raw_score
	ScoreRules []db.ScoreRule
	// Returns the skill point cost of learned skills, before any hint discount
	SkillPoints func(skillIds []int) int
}

// SkillSummary is the result of one skill over a pool of courses. A rate is a share from 0 to 1.
type SkillSummary struct {
	SkillId int
	// The lower tier that the runner owns and the skill would replace, otherwise 0
	ReplacedSkillId int
	// Skill points that the runner would spend beyond the lower tier, before any hint discount
	SkillPoints int
	// Races per course behind the proc rate, win delta and score delta
	RacesPerCourse int
	// Rate of races in which the skill activated, over all courses of the pool
	ProcRate float64
	// Mean change of the win rate
	WinDelta float64
	// Mean change of the team trial score before bonuses, over all races of the pool. A race in which
	// the skill did not activate counts as no change.
	ScoreDelta float64
}

// SkillSurveyBaseline is what the runner under test did with no added skill, over all courses
type SkillSurveyBaseline struct {
	// Mean team trial score before bonuses
	Score float64
	// Rate of races won
	WinRate float64
}

// SkillSurveyReport is the state of a skill survey in progress
type SkillSurveyReport struct {
	// Skills that a runner could learn and those that can activate on some course of the pool
	CandidateSkills, PossibleSkills int
	// Races simulated so far, baseline and skill races included
	RacesSimulated int
	// Races per course behind the current summaries (0 before the batch finishes)
	RacesPerCourse int
	// The complete result, present on the final report
	Summaries []SkillSummary
	Baseline  SkillSurveyBaseline
}

// RunSkillSurvey tests every skill that the runner can learn and that can activate on any course
// of the category's pool. All stratified (condition, gate order) lobbies of 32 seeds each are
// submitted in one GPU V2 batch sorted by course distance so chunks stay full, CPU template
// building pipelines behind GPU stepping, and shorter courses retire together. Reports once when
// possible skills are found and once when the survey finishes; setting stop cancels promptly.
func RunSkillSurvey(config *SkillSurveyConfig, stop *atomic.Bool, report func(SkillSurveyReport)) error {
	race, err := config.Engine.Prepare(config.Round.SavedRace)
	if err != nil {
		return err
	}
	defer config.Engine.Release(race)

	courses := slices.Clone(config.Courses)
	// Sort courses by distance ascending so shorter courses retire their GPU workgroups first
	slices.SortStableFunc(courses, func(a, b db.TeamTrialRace) int {
		return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.CourseSetId, b.CourseSetId))
	})

	allSkillIds, allReplacedIds := candidateSkills(config.Skills, config.Runner.SkillIds)
	rules := newScoreRules(config.ScoreRules)

	probeLobbies := possibleSkillProbeLobbies(courses, config.Conditions, config.Round.RunnerCount, config.Runner.Index)
	flags := make([]uint8, len(allSkillIds))
	probeBatch := SkillBatch{
		Runner:           config.Runner.Index,
		SkillIds:         allSkillIds,
		ReplacedSkillIds: allReplacedIds,
		Lobbies:          probeLobbies,
		Rules:            &rules,
	}
	if err := config.Engine.PossibleSkills(race, &probeBatch, flags); err != nil {
		return err
	}
	if stop.Load() {
		return nil
	}

	var skillIds, replacedIds []int32
	var skillPoints []int
	for k, flag := range flags {
		if flag == 0 {
			continue
		}
		skillIds = append(skillIds, allSkillIds[k])
		replacedIds = append(replacedIds, allReplacedIds[k])
		skillPoints = append(skillPoints, skillPointsBeyondTier(config.SkillPoints, allSkillIds[k], allReplacedIds[k]))
	}

	state := SkillSurveyReport{
		CandidateSkills: len(allSkillIds),
		PossibleSkills:  len(skillIds),
	}
	report(state)

	rounds := buildSurveyRounds(courses, config, rand.New(rand.NewPCG(uint64(config.Round.Seed), 0)))
	lobbies := make([]SkillLobby, 0, len(courses)*SkillSurveyLobbiesPerCourse)
	for r := range rounds {
		lobbies = append(lobbies, rounds[r]...)
	}

	cancelFlag, endMirror := mirrorStop(stop)
	defer endMirror()

	tallies := make([]SkillTally, len(skillIds))
	batch := SkillBatch{
		Runner:           config.Runner.Index,
		SkillIds:         skillIds,
		ReplacedSkillIds: replacedIds,
		Lobbies:          lobbies,
		Rules:            &rules,
		Stop:             cancelFlag,
	}
	res, err := config.Engine.RunSkillBatch(race, &batch, tallies)
	if err != nil {
		return err
	}
	if stop.Load() {
		return nil
	}

	totalRaces := float64(SkillSurveyRaces * len(courses))
	state.RacesPerCourse = SkillSurveyRaces
	state.RacesSimulated = res.RacesSimulated
	state.Baseline = SkillSurveyBaseline{
		Score:   float64(res.BaselineScore) / totalRaces,
		WinRate: float64(res.BaselineWins) / totalRaces,
	}
	summaries := make([]SkillSummary, len(skillIds))
	for k := range skillIds {
		summaries[k] = SkillSummary{
			SkillId:         int(skillIds[k]),
			ReplacedSkillId: int(replacedIds[k]),
			SkillPoints:     skillPoints[k],
			RacesPerCourse:  SkillSurveyRaces,
			ProcRate:        float64(tallies[k].Activations) / totalRaces,
			WinDelta:        float64(tallies[k].WinDelta) / totalRaces,
			ScoreDelta:      float64(tallies[k].ScoreDelta) / totalRaces,
		}
	}
	state.Summaries = summaries
	report(state)
	return nil
}

// candidateSkills returns the skills that a runner could still learn. A skill counts when the
// runner owns no tier of it at the same level or above. Each skill comes with the lower tier that
// it would replace, otherwise 0. A double circle skill does not count, because it earns the same
// activation score as its single circle form at a higher cost.
func candidateSkills(skills []db.GeneralSkill, owned []int) (skillIds, replacedIds []int32) {
	ownedTiers := make(map[int]db.GeneralSkill, len(owned))
	for i := range skills {
		held, ok := ownedTiers[skills[i].GroupId]
		if slices.Contains(owned, skills[i].Id) && (!ok || held.Tier < skills[i].Tier) {
			ownedTiers[skills[i].GroupId] = skills[i]
		}
	}
	skillIds = make([]int32, 0, len(skills))
	replacedIds = make([]int32, 0, len(skills))
	for i := range skills {
		held, ok := ownedTiers[skills[i].GroupId]
		if skills[i].Id == excludedSkillId || skills[i].DoubleCircle || (ok && held.Tier >= skills[i].Tier) {
			continue
		}
		skillIds = append(skillIds, int32(skills[i].Id))
		replacedIds = append(replacedIds, int32(held.Id))
	}
	return skillIds, replacedIds
}

// possibleSkillProbeLobbies builds one probe lobby per course × condition (and covers every gate
// for the runner under test) so static feasibility filtering never drops gate-specific skills.
func possibleSkillProbeLobbies(courses []db.TeamTrialRace, conditions []db.RaceCondition, runnerCount, runnerIndex int) []SkillLobby {
	probesPerCourse := max(len(conditions), runnerCount)
	lobbies := make([]SkillLobby, 0, len(courses)*probesPerCourse)
	for c := range courses {
		for i := range probesPerCourse {
			cond := conditions[i%len(conditions)]
			var order [MaxRunners]uint8
			targetGate := i % runnerCount
			pos := 0
			for g := range runnerCount {
				if g == targetGate {
					order[g] = uint8(runnerIndex)
					continue
				}
				if pos == runnerIndex {
					pos++
				}
				order[g] = uint8(pos)
				pos++
			}
			lobbies = append(lobbies, SkillLobby{
				CourseSetId:     int32(courses[c].CourseSetId),
				RaceInstanceId:  int32(courses[c].RaceInstanceId),
				Season:          int32(cond.Season),
				Weather:         int32(cond.Weather),
				GroundCondition: int32(cond.GroundCondition),
				GateOrder:       order,
			})
		}
	}
	return lobbies
}

// buildSurveyRounds creates SkillSurveyLobbiesPerCourse rounds of one base lobby per course, with
// stratified condition sampling (matching race_condition weights), balanced gate positions for the
// runner under test, shuffled opponents, and SkillSurveySeedsPerLobby distinct seeds per lobby.
func buildSurveyRounds(courses []db.TeamTrialRace, config *SkillSurveyConfig, generator *rand.Rand) [][]SkillLobby {
	courseCount := len(courses)
	totalLobbies := courseCount * SkillSurveyLobbiesPerCourse
	runnerCount := config.Round.RunnerCount
	runnerIndex := config.Runner.Index

	drawnConds := drawConditions(config.Conditions, totalLobbies, generator)
	targetGates := balancedGates(totalLobbies, runnerCount, generator)

	others := make([]uint8, 0, runnerCount-1)
	for i := range runnerCount {
		if i != runnerIndex {
			others = append(others, uint8(i))
		}
	}

	rounds := make([][]SkillLobby, SkillSurveyLobbiesPerCourse)
	idx := 0
	for r := range SkillSurveyLobbiesPerCourse {
		round := make([]SkillLobby, courseCount)
		for c := range courseCount {
			cond := drawnConds[idx]
			gate := targetGates[idx]
			idx++
			generator.Shuffle(len(others), func(a, b int) {
				others[a], others[b] = others[b], others[a]
			})
			var order [MaxRunners]uint8
			o := 0
			for g := range runnerCount {
				if g == gate {
					order[g] = uint8(runnerIndex)
				} else {
					order[g] = others[o]
					o++
				}
			}
			seeds := make([]int32, SkillSurveySeedsPerLobby)
			for s := range seeds {
				seeds[s] = generator.Int32()
			}
			round[c] = SkillLobby{
				CourseSetId:     int32(courses[c].CourseSetId),
				RaceInstanceId:  int32(courses[c].RaceInstanceId),
				Season:          int32(cond.Season),
				Weather:         int32(cond.Weather),
				GroundCondition: int32(cond.GroundCondition),
				GateOrder:       order,
				Seeds:           seeds,
			}
		}
		rounds[r] = round
	}
	return rounds
}

// drawConditions returns count conditions in random order whose shares follow the rates of the
// race_condition rows, by stratified sampling so that each share holds to within one draw
func drawConditions(conditions []db.RaceCondition, count int, generator *rand.Rand) []db.RaceCondition {
	// Sort conditions deterministically so strata align cleanly with seasons and weather
	conditions = slices.Clone(conditions)
	slices.SortFunc(conditions, func(a, b db.RaceCondition) int {
		return cmp.Or(cmp.Compare(a.Season, b.Season), cmp.Compare(a.Weather, b.Weather), cmp.Compare(a.GroundCondition, b.GroundCondition))
	})
	totalRate := int64(0)
	for i := range conditions {
		totalRate += int64(conditions[i].Rate)
	}

	// Systematic stratified sampling over [0, totalRate)
	drawn := make([]db.RaceCondition, count)
	for i := range count {
		lo := int64(i) * totalRate / int64(count)
		hi := int64(i+1) * totalRate / int64(count)
		draw := lo
		if hi > lo {
			draw += generator.Int64N(hi - lo)
		}
		k := 0
		for k+1 < len(conditions) && draw >= int64(conditions[k].Rate) {
			draw -= int64(conditions[k].Rate)
			k++
		}
		drawn[i] = conditions[k]
	}
	generator.Shuffle(count, func(a, b int) {
		drawn[a], drawn[b] = drawn[b], drawn[a]
	})
	return drawn
}

// balancedGates returns count gates in random order, each of the runnerCount gates drawn equally
// often to within one
func balancedGates(count, runnerCount int, generator *rand.Rand) []int {
	gates := make([]int, count)
	for i := range count {
		gates[i] = i % runnerCount
	}
	generator.Shuffle(count, func(a, b int) {
		gates[a], gates[b] = gates[b], gates[a]
	})
	return gates
}

// mirrorStop copies stop into a flag that the engine library reads, so that setting stop cancels a
// long batch promptly. Call the returned function when the batch ends.
func mirrorStop(stop *atomic.Bool) (*uint32, func()) {
	flag := new(uint32)
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			if stop.Load() {
				atomic.StoreUint32(flag, 1)
				return
			}
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	return flag, func() { close(done) }
}

// skillPointsBeyondTier returns what a skill costs beyond the lower tier that it would replace
func skillPointsBeyondTier(skillPoints func([]int) int, skillId, replacedId int32) int {
	points := skillPoints([]int{int(skillId)})
	if replacedId != 0 {
		points -= skillPoints([]int{int(replacedId)})
	}
	return points
}
