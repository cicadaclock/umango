package racesim

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/cicadaclock/umango/internal/db"
	"github.com/cicadaclock/umango/internal/races"
	"github.com/cicadaclock/umango/internal/veteran"
)

const (
	// Races simulated for each contestant when a head-to-head run names no count
	DefaultH2HTrials = 10000
	// Seeds simulated per lobby, aligned to the GPU V2 Wave32 subgroup width
	H2HSeedsPerLobby = 32
)

// Bits of H2HTrialOutcome.Flags
const (
	H2HFlagFullSpurt   uint32 = 1 << 0
	H2HFlagHPOut       uint32 = 1 << 1
	H2HFlagRushed      uint32 = 1 << 2
	H2HFlagStrongStart uint32 = 1 << 3
	H2HFlagLateStart   uint32 = 1 << 4
)

// Score categories of a team trial race, in the order of the score fields of H2HTrialOutcome
const (
	H2HScorePlace = iota
	H2HScoreMargin
	H2HScoreTargetTime
	H2HScoreLongShot
	H2HScoreUniqueSkill
	H2HScoreRareSkill
	H2HScoreNormalSkill
	H2HScoreStrongStart
	H2HScorePositioning
	H2HScoreRushed
	H2HScoreCategories
)

// ErrH2HStopped reports that a head-to-head run ended because the caller set stop
var ErrH2HStopped = errors.New("the head-to-head run was stopped")

// H2HLobby is one base lobby (course, conditions, gate order and moods) with its list of race seeds
type H2HLobby struct {
	// Index of the prepared race pair that supplies the field
	RoundIndex                       uint32
	CourseSetId, RaceInstanceId      int32
	Season, Weather, GroundCondition int32
	// Mood from 1 (Awful) to 5 (Great) of each runner, indexed by the runner's index in the saved race
	Moods [MaxRunners]uint8
	// Index in the saved race of the runner at each gate
	GateOrder [MaxRunners]uint8
	Seeds     []int32
}

// H2HTrialOutcome is what the runner under test earned in one simulated race. The engine library
// writes this layout, so the fields stay in the order of its H2HTrialOutcome.
type H2HTrialOutcome struct {
	TotalScore int32
	// Points by score category, in the order of the H2HScore constants
	PlaceScore       int32
	MarginScore      int32
	TargetTimeScore  int32
	LongShotScore    int32
	UniqueSkillScore int32
	RareSkillScore   int32
	NormalSkillScore int32
	StrongStartScore int32
	PositioningScore int32
	RushedScore      int32
	// Finish order, counted from 0
	FinishOrder int32
	// H2HFlag bits
	Flags uint32
}

// H2HSkillCount holds the activations of one skill of one contestant over a batch. The engine
// library writes this layout, so the fields stay in the order of its H2HSkillCount.
type H2HSkillCount struct {
	SkillId int32
	_       int32
	// Races in which the skill activated
	Activations uint64
	// Activations over all races
	Events uint64
	// Score points that the skill earned over all races
	TotalPoints int64
}

// H2HBatch is one engine call: a race pair for each round and the lobbies that run on them
type H2HBatch struct {
	// The field with contestant A and with contestant B in the runner under test, for each round
	RacesA, RacesB []PreparedRace
	// Index in the saved race of the runner under test, for each round
	RunnersA, RunnersB []int
	Lobbies            []H2HLobby
	Rules              *ScoreRules
	// Optional non-zero cancellation flag checked by the engine during long batches
	Stop *uint32
}

// H2HBatchResult holds the totals returned by Engine.RunH2HBatch
type H2HBatchResult struct {
	RacesSimulated int
	UsedGPU        bool
	// Elements of the skill slices that the library filled in
	SkillsA, SkillsB int
}

// H2HMoodMode is the mood of the player's runners in a head-to-head run
type H2HMoodMode int

const (
	// A mood from 1 to 5 drawn for each lobby, the same for every runner
	H2HMoodRandom H2HMoodMode = iota
	H2HMoodAwful
	H2HMoodBad
	H2HMoodNormal
	H2HMoodGood
	H2HMoodGreat
)

// Contestant is one runner of a head-to-head comparison, with everything that a saved race entry holds
type Contestant struct {
	// Veteran ID, unique within its owner's account
	TrainedCharaId int
	// Card ID, which identifies the chara and outfit
	CardId  int
	CharaId int
	Name    string

	Speed, Stamina, Power, Guts, Wit int
	// Running style, numbered as in races.RunStyle
	RunningStyle                                int
	Rarity, TalentLevel, FinalGrade, Fans, Wins int
	// Aptitudes from 1 (G) to 8 (S): short, mile, middle and long
	ProperDistance [4]int
	// Front, pace, late and end
	ProperRunningStyle [4]int
	// Turf and dirt
	ProperGround [2]int
	Skills       []veteran.Skill
}

// ContestantFromVeteran returns the contestant that a veteran makes. The veteran file holds no chara
// ID, so the caller supplies it.
func ContestantFromVeteran(v veteran.Veteran, charaId int, name string) Contestant {
	return Contestant{
		TrainedCharaId: v.LocalVeteranId,
		CardId:         v.CardId,
		CharaId:        charaId,
		Name:           name,
		Speed:          v.Speed,
		Stamina:        v.Stamina,
		Power:          v.Power,
		Guts:           v.Guts,
		Wit:            v.Wit,
		RunningStyle:   v.RunningStyle,
		Rarity:         v.Rarity,
		TalentLevel:    v.TalentLevel,
		FinalGrade:     v.Rank,
		Fans:           v.Fans,
		Wins:           v.Wins,
		ProperDistance: [4]int{
			v.ProperDistanceShort, v.ProperDistanceMile, v.ProperDistanceMiddle, v.ProperDistanceLong,
		},
		ProperRunningStyle: [4]int{
			v.ProperRunningStyleNige, v.ProperRunningStyleSenko, v.ProperRunningStyleSashi, v.ProperRunningStyleOikomi,
		},
		ProperGround: [2]int{v.ProperGroundTurf, v.ProperGroundDirt},
		Skills:       v.SkillArray,
	}
}

// ContestantFromRaceHorse returns the contestant that a runner of a saved team trial round makes
func ContestantFromRaceHorse(h races.RaceHorseData, name string) Contestant {
	return Contestant{
		TrainedCharaId: h.TrainedCharaId,
		CardId:         h.CardId,
		CharaId:        h.CharaId,
		Name:           name,
		Speed:          h.Speed,
		Stamina:        h.Stamina,
		Power:          h.Power,
		Guts:           h.Guts,
		Wit:            h.Wit,
		RunningStyle:   int(h.RunningStyle),
		Rarity:         h.Rarity,
		TalentLevel:    h.TalentLevel,
		FinalGrade:     h.FinalGrade,
		Fans:           h.Fans,
		Wins:           h.Wins,
		ProperDistance: [4]int{
			h.ProperDistanceShort, h.ProperDistanceMile, h.ProperDistanceMiddle, h.ProperDistanceLong,
		},
		ProperRunningStyle: [4]int{
			h.ProperRunningStyleNige, h.ProperRunningStyleSenko, h.ProperRunningStyleSashi, h.ProperRunningStyleOikomi,
		},
		ProperGround: [2]int{h.ProperGroundTurf, h.ProperGroundDirt},
		Skills:       h.SkillArray,
	}
}

// H2HConfig selects the contestants and the pool of races of a head-to-head run
type H2HConfig struct {
	Engine                   *Engine
	ContestantA, ContestantB Contestant
	// Team trial category of the rounds and courses
	Category races.DistanceType
	// Races simulated for each contestant, DefaultH2HTrials when 0 or less
	Trials   int
	MoodMode H2HMoodMode
	// Recent team trial rounds of the category, whose fields the contestants run in
	Rounds []TeamRound
	// The courses of the pool
	Courses []db.TeamTrialRace
	// The conditions from which each race draws
	Conditions []db.RaceCondition
	// The rows of team_stadium_raw_score
	ScoreRules []db.ScoreRule
	// Optional lookups of display names and skill rarities
	TrackName   func(trackId int) string
	SkillName   func(skillId int) string
	SkillRarity func(skillId int) int
	Seed        int64
}

// H2HScoreStats summarizes the team trial scores of one contestant over a run. A rate is a share
// from 0 to 1.
type H2HScoreStats struct {
	Mean, StdDev                                       float64
	Min, P5, P10, P25, Median, P75, P90, P95, P99, Max int
	// Expected best score of 5 and of 10 races drawn from the run
	BestOf5Mean, BestOf10Mean float64
	WinRate, Top3Rate         float64
	// Mean place, counted from 1
	AvgPlace float64
	// Races finished at each place, counted from 0
	PlaceCounts                                                          [12]int
	FullSpurtRate, HPOutRate, RushedRate, StrongStartRate, LateStartRate float64
	// Mean points per race in each score category
	Breakdown [H2HScoreCategories]float64
}

// H2HDeltaStats summarizes the score of contestant A minus the score of contestant B over a run
type H2HDeltaStats struct {
	Mean, StdDev, StdErr, CI95Half float64
	// Standard score of the mean and its two-sided p-value
	ZScore, PValue             float64
	Min, P10, Median, P90, Max int
	// The mean differs from 0 at the 5% level
	Significant bool
}

// H2HCourseSummary is the result of one course of the run
type H2HCourseSummary struct {
	CourseSetId, RaceTrackId, Distance, Inout int
	Name                                      string
	Trials                                    int
	MeanA, MeanB, Delta                       float64
	// Rate of races in which A scored above B
	AAheadRate                                 float64
	WinRateA, WinRateB, SpurtRateA, SpurtRateB float64
	HPOutRateA, HPOutRateB                     float64
}

// H2HMoodSummary is the result of the races of one mood of the contestants
type H2HMoodSummary struct {
	Mood, Trials        int
	MeanA, MeanB, Delta float64
	AAheadRate          float64
}

// H2HSkillComparison compares one skill that either contestant owns or activated
type H2HSkillComparison struct {
	SkillId int
	Name    string
	Rarity  int
	// Whether each contestant owns the skill
	OwnedA, OwnedB bool
	// Rate of races in which the skill activated
	ProcRateA, ProcRateB float64
	// Mean score points per race that the skill earned
	AvgPointsA, AvgPointsB, DeltaPoints float64
}

// H2HReport is the result of a head-to-head run
type H2HReport struct {
	TotalTrials, RacesSimulated int
	UsedGPU                     bool
	Elapsed                     time.Duration

	AAheadCount, BAheadCount, TieCount int
	AAheadRate, BAheadRate, TieRate    float64

	StatsA, StatsB H2HScoreStats
	Delta          H2HDeltaStats
	// The score of every race, for histograms; Deltas holds A minus B
	ScoresA, ScoresB, Deltas []int
	// Courses in ascending order of distance
	Courses []H2HCourseSummary
	// Moods from 1 (Awful) to 5 (Great)
	Moods  [5]H2HMoodSummary
	Skills []H2HSkillComparison
}

// H2HRun holds what the engine library returned for a head-to-head batch, which SummarizeH2H reads
type H2HRun struct {
	Lobbies []H2HLobby
	// Index in the saved race of the runner under test, for each round
	TestSlots            []int
	OutcomesA, OutcomesB []H2HTrialOutcome
	// Skills that the library counted for each contestant
	SkillsA, SkillsB []H2HSkillCount
	RacesSimulated   int
	UsedGPU          bool
}

// pairedRace is one round of a head-to-head run as two saved races that differ only in the
// runner under test
type pairedRace struct {
	savedA, savedB []byte
	runnerCount    int
	// Index in the saved race of the runner under test
	testSlot int
	// Indexes in the saved race of the player's runners
	playerSlots []int
}

// h2hRound is a team round that a head-to-head run reads
type h2hRound struct {
	saved   savedTeamRace
	horses  []teamTrialHorse
	entries []map[string]json.RawMessage
}

// h2hEntryOverlay holds the fields of a saved race entry that a contestant sets
type h2hEntryOverlay struct {
	TrainedCharaId           int             `json:"trained_chara_id"`
	SingleModeCharaId        int             `json:"single_mode_chara_id"`
	CardId                   int             `json:"card_id"`
	CharaId                  int             `json:"chara_id"`
	RaceDressId              int             `json:"race_dress_id,omitempty"`
	Rarity                   int             `json:"rarity"`
	TalentLevel              int             `json:"talent_level"`
	FinalGrade               int             `json:"final_grade"`
	Fans                     int             `json:"fan_count"`
	Wins                     int             `json:"single_mode_win_count"`
	Speed                    int             `json:"speed"`
	Stamina                  int             `json:"stamina"`
	Power                    int             `json:"pow"`
	Guts                     int             `json:"guts"`
	Wit                      int             `json:"wiz"`
	RunningStyle             int             `json:"running_style"`
	Skills                   []veteran.Skill `json:"skill_array"`
	ProperDistanceShort      int             `json:"proper_distance_short"`
	ProperDistanceMile       int             `json:"proper_distance_mile"`
	ProperDistanceMiddle     int             `json:"proper_distance_middle"`
	ProperDistanceLong       int             `json:"proper_distance_long"`
	ProperRunningStyleNige   int             `json:"proper_running_style_nige"`
	ProperRunningStyleSenko  int             `json:"proper_running_style_senko"`
	ProperRunningStyleSashi  int             `json:"proper_running_style_sashi"`
	ProperRunningStyleOikomi int             `json:"proper_running_style_oikomi"`
	ProperGroundTurf         int             `json:"proper_ground_turf"`
	ProperGroundDirt         int             `json:"proper_ground_dirt"`
	TeamId                   int             `json:"team_id"`
	TeamMemberId             int             `json:"team_member_id"`
	FrameOrder               int             `json:"frame_order"`
	TrainerName              string          `json:"trainer_name"`
	NpcType                  int             `json:"npc_type"`
	MobId                    int             `json:"mob_id"`
	ItemIdArray              []int           `json:"item_id_array"`
	PopularityMarkRankArray  [3]int          `json:"popularity_mark_rank_array"`
}

// h2hSeat holds the fields of a saved race entry that place a runner in a slot of the player's team
type h2hSeat struct {
	TeamId       int `json:"team_id"`
	TeamMemberId int `json:"team_member_id"`
	FrameOrder   int `json:"frame_order"`
}

// RunH2H simulates both contestants in the runner under test of every lobby, with the same field,
// course, conditions, gate, moods and seeds for each, and summarizes the scores. All lobbies run in
// one engine batch sorted by course distance so that shorter courses retire together. Setting stop
// cancels promptly and returns ErrH2HStopped.
func RunH2H(config *H2HConfig, stop *atomic.Bool) (H2HReport, error) {
	started := time.Now()
	if len(config.Rounds) == 0 || len(config.Courses) == 0 || len(config.Conditions) == 0 {
		return H2HReport{}, errors.New("head-to-head run: the run needs rounds, courses and conditions")
	}
	for i := range config.Rounds {
		if config.Category != races.NoneDistance && config.Rounds[i].Category != int(config.Category) {
			return H2HReport{}, fmt.Errorf("head-to-head run: round %d is not a %v round", i, config.Category)
		}
	}
	trials := config.Trials
	if trials <= 0 {
		trials = DefaultH2HTrials
	}
	pairs, err := buildPairedSavedRaces(config.Rounds, &config.ContestantA, &config.ContestantB)
	if err != nil {
		return H2HReport{}, err
	}

	prepared := make([]PreparedRace, 0, 2*len(pairs))
	defer func() {
		for _, race := range prepared {
			config.Engine.Release(race)
		}
	}()
	batch := H2HBatch{
		RacesA:   make([]PreparedRace, len(pairs)),
		RacesB:   make([]PreparedRace, len(pairs)),
		RunnersA: make([]int, len(pairs)),
		RunnersB: make([]int, len(pairs)),
	}
	run := H2HRun{TestSlots: make([]int, len(pairs))}
	for i := range pairs {
		for _, side := range [...]struct {
			saved []byte
			race  *PreparedRace
		}{{pairs[i].savedA, &batch.RacesA[i]}, {pairs[i].savedB, &batch.RacesB[i]}} {
			*side.race, err = config.Engine.Prepare(side.saved)
			if err != nil {
				return H2HReport{}, fmt.Errorf("head-to-head run: round %d: %w", i, err)
			}
			prepared = append(prepared, *side.race)
		}
		batch.RunnersA[i] = pairs[i].testSlot
		batch.RunnersB[i] = pairs[i].testSlot
		run.TestSlots[i] = pairs[i].testSlot
	}

	rules := newScoreRules(config.ScoreRules)
	cancelFlag, endMirror := mirrorStop(stop)
	defer endMirror()
	batch.Lobbies = buildH2HLobbies(config, pairs, rand.New(rand.NewPCG(uint64(config.Seed), 0)))
	batch.Rules = &rules
	batch.Stop = cancelFlag
	run.Lobbies = batch.Lobbies

	// The library fills in the activation counts of the skills that it is told of
	run.OutcomesA = make([]H2HTrialOutcome, trials)
	run.OutcomesB = make([]H2HTrialOutcome, trials)
	run.SkillsA = h2hSkillCounts(config.ContestantA.Skills)
	run.SkillsB = h2hSkillCounts(config.ContestantB.Skills)
	result, err := config.Engine.RunH2HBatch(&batch, run.OutcomesA, run.OutcomesB, run.SkillsA, run.SkillsB)
	if err != nil {
		return H2HReport{}, err
	}
	if stop.Load() {
		return H2HReport{}, ErrH2HStopped
	}
	run.SkillsA = run.SkillsA[:result.SkillsA]
	run.SkillsB = run.SkillsB[:result.SkillsB]
	run.RacesSimulated = result.RacesSimulated
	run.UsedGPU = result.UsedGPU
	report := SummarizeH2H(config, &run)
	report.Elapsed = time.Since(started)
	return report, nil
}

// h2hSkillCounts returns one empty count for each distinct skill
func h2hSkillCounts(skills []veteran.Skill) []H2HSkillCount {
	counts := make([]H2HSkillCount, 0, len(skills))
	for _, skill := range skills {
		if !slices.ContainsFunc(counts, func(c H2HSkillCount) bool { return int(c.SkillId) == skill.SkillId }) {
			counts = append(counts, H2HSkillCount{SkillId: int32(skill.SkillId)})
		}
	}
	return counts
}

// buildPairedSavedRaces returns, for each team round, two saved races that differ only in the
// runner under test, who is contestant a in one and contestant b in the other. The runner under
// test is the player's runner that a or b is, otherwise the first of the player's runners. A
// teammate of the same chara as either contestant is replaced by the same other runner of the
// player's team in both races, because a race never holds a chara twice. Popularity is recomputed
// for every runner from the grade and stats of the field, so it is a valid ranking in each race.
// The Skill Optimizer seats its candidate and the runner it replaces the same way.
func buildPairedSavedRaces(teamRounds []TeamRound, a, b *Contestant) ([]pairedRace, error) {
	rounds := make([]h2hRound, len(teamRounds))
	for r := range rounds {
		round := &rounds[r]
		if err := json.Unmarshal(teamRounds[r].SavedRace, &round.saved); err != nil {
			return nil, fmt.Errorf("head-to-head run: decode round %d: %w", r, err)
		}
		round.horses = make([]teamTrialHorse, len(round.saved.Runners))
		round.entries = make([]map[string]json.RawMessage, len(round.saved.Runners))
		for i := range round.saved.Runners {
			if err := json.Unmarshal(round.saved.Runners[i].Entry, &round.horses[i]); err != nil {
				return nil, fmt.Errorf("head-to-head run: decode runner %d of round %d: %w", i, r, err)
			}
			if err := json.Unmarshal(round.saved.Runners[i].Entry, &round.entries[i]); err != nil {
				return nil, fmt.Errorf("head-to-head run: decode runner %d of round %d: %w", i, r, err)
			}
		}
	}

	pairs := make([]pairedRace, len(rounds))
	for r := range rounds {
		round := &rounds[r]
		slot := h2hTestSlot(round.horses, a, b)
		horses := slices.Clone(round.horses)
		entries := slices.Clone(round.entries)
		pair := &pairs[r]
		pair.runnerCount = len(horses)
		pair.testSlot = slot

		// Charas that the player's team holds in the race, whose runners no replacement may repeat
		taken := map[int]bool{a.CharaId: true, b.CharaId: true}
		for i := range horses {
			if horses[i].TeamId == playerTeamId {
				taken[horses[i].CharaId] = true
			}
		}
		for i := range horses {
			if horses[i].TeamId != playerTeamId && i != slot {
				continue
			}
			pair.playerSlots = append(pair.playerSlots, i)
			if i == slot || (horses[i].CharaId != a.CharaId && horses[i].CharaId != b.CharaId) {
				continue
			}
			// Another runner of the player's team stands in for the teammate in both races
			for o := range rounds {
				if o == r {
					continue
				}
				k := slices.IndexFunc(rounds[o].horses, func(h teamTrialHorse) bool {
					return h.TeamId == playerTeamId && !taken[h.CharaId]
				})
				if k < 0 {
					continue
				}
				seat, err := json.Marshal(h2hSeat{playerTeamId, horses[i].TeamMemberId, horses[i].FrameOrder})
				if err != nil {
					return nil, fmt.Errorf("head-to-head run: round %d: %w", r, err)
				}
				entry := maps.Clone(rounds[o].entries[k])
				if err := json.Unmarshal(seat, &entry); err != nil {
					return nil, fmt.Errorf("head-to-head run: round %d: %w", r, err)
				}
				moved := rounds[o].horses[k]
				moved.TeamMemberId, moved.FrameOrder = horses[i].TeamMemberId, horses[i].FrameOrder
				horses[i], entries[i] = moved, entry
				taken[moved.CharaId] = true
				break
			}
		}

		for _, side := range [...]struct {
			contestant *Contestant
			saved      *[]byte
		}{{a, &pair.savedA}, {b, &pair.savedB}} {
			sideHorses := slices.Clone(horses)
			sideEntries := slices.Clone(entries)
			entry, err := side.contestant.seat(entries[slot], horses[slot])
			if err != nil {
				return nil, fmt.Errorf("head-to-head run: round %d: %w", r, err)
			}
			sideHorses[slot], sideEntries[slot] = side.contestant.horse(horses[slot]), entry
			*side.saved, err = marshalPairedRace(round.saved, sideHorses, sideEntries)
			if err != nil {
				return nil, fmt.Errorf("head-to-head run: round %d: %w", r, err)
			}
		}
	}
	return pairs, nil
}

// h2hTestSlot returns the index of the player's runner that the first contestant is, else the second
// contestant, else the first of the player's runners, else 0
func h2hTestSlot(horses []teamTrialHorse, a, b *Contestant) int {
	for _, id := range [...]int{a.TrainedCharaId, b.TrainedCharaId} {
		if i := slices.IndexFunc(horses, func(h teamTrialHorse) bool {
			return h.TeamId == playerTeamId && h.TrainedCharaId == id
		}); i >= 0 {
			return i
		}
	}
	return max(slices.IndexFunc(horses, func(h teamTrialHorse) bool { return h.TeamId == playerTeamId }), 0)
}

// seat returns the entry fields of the contestant as the player's runner in the slot of base
func (c *Contestant) seat(base map[string]json.RawMessage, slot teamTrialHorse) (map[string]json.RawMessage, error) {
	overlay, err := json.Marshal(h2hEntryOverlay{
		TrainedCharaId:           c.TrainedCharaId,
		SingleModeCharaId:        c.TrainedCharaId,
		CardId:                   c.CardId,
		CharaId:                  c.CharaId,
		RaceDressId:              c.CardId,
		Rarity:                   c.Rarity,
		TalentLevel:              c.TalentLevel,
		FinalGrade:               c.FinalGrade,
		Fans:                     c.Fans,
		Wins:                     c.Wins,
		Speed:                    c.Speed,
		Stamina:                  c.Stamina,
		Power:                    c.Power,
		Guts:                     c.Guts,
		Wit:                      c.Wit,
		RunningStyle:             c.RunningStyle,
		Skills:                   append([]veteran.Skill{}, c.Skills...),
		ProperDistanceShort:      c.ProperDistance[0],
		ProperDistanceMile:       c.ProperDistance[1],
		ProperDistanceMiddle:     c.ProperDistance[2],
		ProperDistanceLong:       c.ProperDistance[3],
		ProperRunningStyleNige:   c.ProperRunningStyle[0],
		ProperRunningStyleSenko:  c.ProperRunningStyle[1],
		ProperRunningStyleSashi:  c.ProperRunningStyle[2],
		ProperRunningStyleOikomi: c.ProperRunningStyle[3],
		ProperGroundTurf:         c.ProperGround[0],
		ProperGroundDirt:         c.ProperGround[1],
		TeamId:                   playerTeamId,
		TeamMemberId:             slot.TeamMemberId,
		FrameOrder:               slot.FrameOrder,
		TrainerName:              "player",
		ItemIdArray:              []int{},
		PopularityMarkRankArray:  [3]int{1, 1, 1},
	})
	if err != nil {
		return nil, err
	}
	entry := maps.Clone(base)
	if err := json.Unmarshal(overlay, &entry); err != nil {
		return nil, err
	}
	return entry, nil
}

// horse returns what the pairing reads of the contestant as the player's runner in the slot
func (c *Contestant) horse(slot teamTrialHorse) teamTrialHorse {
	return teamTrialHorse{
		TeamId:         playerTeamId,
		TeamMemberId:   slot.TeamMemberId,
		FrameOrder:     slot.FrameOrder,
		CharaId:        c.CharaId,
		TrainedCharaId: c.TrainedCharaId,
		FinalGrade:     c.FinalGrade,
		Speed:          c.Speed,
		Stamina:        c.Stamina,
		Power:          c.Power,
		Guts:           c.Guts,
		Wit:            c.Wit,
	}
}

// marshalPairedRace returns a saved race of the runners, with the popularity of each entry ranked
// from 1 by final grade, then by the sum of the five stats. Equal runners keep their gate order.
func marshalPairedRace(saved savedTeamRace, horses []teamTrialHorse, entries []map[string]json.RawMessage) ([]byte, error) {
	order := make([]int, len(horses))
	for i := range order {
		order[i] = i
	}
	strength := func(h *teamTrialHorse) int { return h.Speed + h.Stamina + h.Power + h.Guts + h.Wit }
	slices.SortStableFunc(order, func(x, y int) int {
		return cmp.Or(cmp.Compare(horses[y].FinalGrade, horses[x].FinalGrade), cmp.Compare(strength(&horses[y]), strength(&horses[x])))
	})
	saved.Runners = slices.Clone(saved.Runners)
	for rank, i := range order {
		entry := maps.Clone(entries[i])
		entry["popularity"] = json.RawMessage(strconv.Itoa(rank + 1))
		raw, err := json.Marshal(entry)
		if err != nil {
			return nil, err
		}
		saved.Runners[i].Entry = raw
	}
	return json.Marshal(saved)
}

// buildH2HLobbies returns ceil(trials / H2HSeedsPerLobby) lobbies holding exactly the requested
// number of seeds, the last lobby taking the remainder. Lobbies spread evenly over the courses in
// ascending order of distance, and the rounds take turns. Conditions follow the race_condition
// rates by stratified sampling, the runner under test takes each gate equally often in every round,
// and the moods of each lobby are shared by both contestants.
func buildH2HLobbies(config *H2HConfig, pairs []pairedRace, generator *rand.Rand) []H2HLobby {
	trials := config.Trials
	if trials <= 0 {
		trials = DefaultH2HTrials
	}
	count := (trials + H2HSeedsPerLobby - 1) / H2HSeedsPerLobby
	// Sort courses by distance ascending so shorter courses retire their GPU workgroups first
	courses := slices.Clone(config.Courses)
	slices.SortStableFunc(courses, func(a, b db.TeamTrialRace) int {
		return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.CourseSetId, b.CourseSetId))
	})
	conditions := drawConditions(config.Conditions, count, generator)
	moodDraws := balancedGates(count, 5, generator)
	gates := make([]int, count)
	for r := range pairs {
		roundLobbies := (count - r + len(pairs) - 1) / len(pairs)
		for k, gate := range balancedGates(roundLobbies, pairs[r].runnerCount, generator) {
			gates[r+k*len(pairs)] = gate
		}
	}

	seeds := make([]int32, trials)
	for i := range seeds {
		seeds[i] = generator.Int32()
	}
	others := make([]uint8, 0, MaxRunners)
	lobbies := make([]H2HLobby, count)
	for i := range lobbies {
		round := i % len(pairs)
		pair := &pairs[round]
		course := &courses[i*len(courses)/count]
		condition := &conditions[i]
		lobby := &lobbies[i]
		*lobby = H2HLobby{
			RoundIndex:      uint32(round),
			CourseSetId:     int32(course.CourseSetId),
			RaceInstanceId:  int32(course.RaceInstanceId),
			Season:          int32(condition.Season),
			Weather:         int32(condition.Weather),
			GroundCondition: int32(condition.GroundCondition),
			Seeds:           seeds[i*H2HSeedsPerLobby : min((i+1)*H2HSeedsPerLobby, trials)],
		}

		others = others[:0]
		for runner := range pair.runnerCount {
			if runner != pair.testSlot {
				others = append(others, uint8(runner))
			}
		}
		generator.Shuffle(len(others), func(x, y int) {
			others[x], others[y] = others[y], others[x]
		})
		next := 0
		for gate := range pair.runnerCount {
			if gate == gates[i] {
				lobby.GateOrder[gate] = uint8(pair.testSlot)
			} else {
				lobby.GateOrder[gate] = others[next]
				next++
			}
		}

		for runner := range pair.runnerCount {
			if config.MoodMode == H2HMoodRandom {
				lobby.Moods[runner] = uint8(moodDraws[i] + 1)
			} else {
				lobby.Moods[runner] = uint8(generator.IntN(5) + 1)
			}
		}
		if config.MoodMode != H2HMoodRandom {
			for _, slot := range pair.playerSlots {
				lobby.Moods[slot] = uint8(config.MoodMode)
			}
		}
	}
	return lobbies
}

// SummarizeH2H turns the outcomes of a head-to-head run into a report. The elapsed time is left
// for the caller to fill in.
func SummarizeH2H(config *H2HConfig, run *H2HRun) H2HReport {
	n := len(run.OutcomesA)
	report := H2HReport{
		TotalTrials:    n,
		RacesSimulated: run.RacesSimulated,
		UsedGPU:        run.UsedGPU,
		ScoresA:        make([]int, n),
		ScoresB:        make([]int, n),
		Deltas:         make([]int, n),
	}
	for i := range n {
		report.ScoresA[i] = int(run.OutcomesA[i].TotalScore)
		report.ScoresB[i] = int(run.OutcomesB[i].TotalScore)
		report.Deltas[i] = report.ScoresA[i] - report.ScoresB[i]
		switch {
		case report.Deltas[i] > 0:
			report.AAheadCount++
		case report.Deltas[i] < 0:
			report.BAheadCount++
		default:
			report.TieCount++
		}
	}
	report.AAheadRate = float64(report.AAheadCount) / float64(n)
	report.BAheadRate = float64(report.BAheadCount) / float64(n)
	report.TieRate = float64(report.TieCount) / float64(n)
	report.StatsA = summarizeH2HScores(run.OutcomesA, report.ScoresA)
	report.StatsB = summarizeH2HScores(run.OutcomesB, report.ScoresB)
	report.Delta = summarizeH2HDeltas(report.Deltas)
	for mood := range report.Moods {
		report.Moods[mood].Mood = mood + 1
	}

	// Sums by course and by mood over the trials of each lobby, which run in lobby order
	trial := 0
	for l := range run.Lobbies {
		lobby := &run.Lobbies[l]
		k := slices.IndexFunc(report.Courses, func(c H2HCourseSummary) bool { return c.CourseSetId == int(lobby.CourseSetId) })
		if k < 0 {
			course := db.TeamTrialRace{CourseSetId: int(lobby.CourseSetId)}
			if j := slices.IndexFunc(config.Courses, func(c db.TeamTrialRace) bool { return c.CourseSetId == course.CourseSetId }); j >= 0 {
				course = config.Courses[j]
			}
			report.Courses = append(report.Courses, H2HCourseSummary{
				CourseSetId: course.CourseSetId,
				RaceTrackId: course.RaceTrackId,
				Distance:    course.Distance,
				Inout:       course.Inout,
				Name:        h2hCourseName(config, &course),
			})
			k = len(report.Courses) - 1
		}
		c := &report.Courses[k]
		var m *H2HMoodSummary
		if mood := int(lobby.Moods[run.TestSlots[lobby.RoundIndex]]); mood >= 1 && mood <= len(report.Moods) {
			m = &report.Moods[mood-1]
		}
		for range lobby.Seeds {
			a, b := &run.OutcomesA[trial], &run.OutcomesB[trial]
			delta := float64(report.Deltas[trial])
			ahead := 0.0
			if delta > 0 {
				ahead = 1
			}
			c.Trials++
			c.MeanA += float64(a.TotalScore)
			c.MeanB += float64(b.TotalScore)
			c.AAheadRate += ahead
			c.WinRateA += h2hBit(a.FinishOrder == 0)
			c.WinRateB += h2hBit(b.FinishOrder == 0)
			c.SpurtRateA += h2hBit(a.Flags&H2HFlagFullSpurt != 0)
			c.SpurtRateB += h2hBit(b.Flags&H2HFlagFullSpurt != 0)
			c.HPOutRateA += h2hBit(a.Flags&H2HFlagHPOut != 0)
			c.HPOutRateB += h2hBit(b.Flags&H2HFlagHPOut != 0)
			if m != nil {
				m.Trials++
				m.MeanA += float64(a.TotalScore)
				m.MeanB += float64(b.TotalScore)
				m.AAheadRate += ahead
			}
			trial++
		}
	}
	slices.SortStableFunc(report.Courses, func(a, b H2HCourseSummary) int {
		return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.CourseSetId, b.CourseSetId))
	})
	for i := range report.Courses {
		c := &report.Courses[i]
		trials := float64(c.Trials)
		c.MeanA /= trials
		c.MeanB /= trials
		c.Delta = c.MeanA - c.MeanB
		c.AAheadRate /= trials
		c.WinRateA /= trials
		c.WinRateB /= trials
		c.SpurtRateA /= trials
		c.SpurtRateB /= trials
		c.HPOutRateA /= trials
		c.HPOutRateB /= trials
	}
	for i := range report.Moods {
		m := &report.Moods[i]
		if m.Trials == 0 {
			continue
		}
		trials := float64(m.Trials)
		m.MeanA /= trials
		m.MeanB /= trials
		m.Delta = m.MeanA - m.MeanB
		m.AAheadRate /= trials
	}

	report.Skills = summarizeH2HSkills(config, run, n)
	return report
}

// h2hBit returns 1 for true and 0 for false
func h2hBit(condition bool) float64 {
	if condition {
		return 1
	}
	return 0
}

// h2hCourseName returns the track and distance of a course, with its layout when the pool holds
// another layout of the same track, ground and distance
func h2hCourseName(config *H2HConfig, course *db.TeamTrialRace) string {
	track := fmt.Sprintf("Track %d", course.RaceTrackId)
	if config.TrackName != nil {
		if name := config.TrackName(course.RaceTrackId); name != "" {
			track = name
		}
	}
	name := fmt.Sprintf("%s %dm", track, course.Distance)
	layouts := 0
	for i := range config.Courses {
		c := &config.Courses[i]
		if c.RaceTrackId == course.RaceTrackId && c.Ground == course.Ground && c.Distance == course.Distance {
			layouts++
		}
	}
	if layouts > 1 {
		switch course.Inout {
		case 2:
			name += " (Inner)"
		case 3:
			name += " (Outer)"
		case 4:
			name += " (Outer to inner)"
		}
	}
	return name
}

// summarizeH2HScores returns the statistics of one contestant's outcomes and total scores
func summarizeH2HScores(outcomes []H2HTrialOutcome, scores []int) H2HScoreStats {
	n := float64(len(scores))
	sorted := slices.Clone(scores)
	slices.Sort(sorted)
	s := H2HScoreStats{
		Min:    sorted[0],
		P5:     percentile(sorted, 5),
		P10:    percentile(sorted, 10),
		P25:    percentile(sorted, 25),
		Median: percentile(sorted, 50),
		P75:    percentile(sorted, 75),
		P90:    percentile(sorted, 90),
		P95:    percentile(sorted, 95),
		P99:    percentile(sorted, 99),
		Max:    sorted[len(sorted)-1],

		BestOf5Mean:  bestOfMean(sorted, 5),
		BestOf10Mean: bestOfMean(sorted, 10),
	}
	s.Mean, s.StdDev = meanStdDev(scores)
	for i := range outcomes {
		o := &outcomes[i]
		s.AvgPlace += float64(o.FinishOrder + 1)
		s.WinRate += h2hBit(o.FinishOrder == 0)
		s.Top3Rate += h2hBit(o.FinishOrder < 3)
		s.PlaceCounts[min(max(int(o.FinishOrder), 0), len(s.PlaceCounts)-1)]++
		s.FullSpurtRate += h2hBit(o.Flags&H2HFlagFullSpurt != 0)
		s.HPOutRate += h2hBit(o.Flags&H2HFlagHPOut != 0)
		s.RushedRate += h2hBit(o.Flags&H2HFlagRushed != 0)
		s.StrongStartRate += h2hBit(o.Flags&H2HFlagStrongStart != 0)
		s.LateStartRate += h2hBit(o.Flags&H2HFlagLateStart != 0)
		for k, points := range [H2HScoreCategories]int32{
			o.PlaceScore, o.MarginScore, o.TargetTimeScore, o.LongShotScore, o.UniqueSkillScore,
			o.RareSkillScore, o.NormalSkillScore, o.StrongStartScore, o.PositioningScore, o.RushedScore,
		} {
			s.Breakdown[k] += float64(points)
		}
	}
	s.AvgPlace /= n
	s.WinRate /= n
	s.Top3Rate /= n
	s.FullSpurtRate /= n
	s.HPOutRate /= n
	s.RushedRate /= n
	s.StrongStartRate /= n
	s.LateStartRate /= n
	for k := range s.Breakdown {
		s.Breakdown[k] /= n
	}
	return s
}

// summarizeH2HDeltas returns the statistics of the score differences A minus B, including a
// two-sided test of whether their mean differs from 0
func summarizeH2HDeltas(deltas []int) H2HDeltaStats {
	sorted := slices.Clone(deltas)
	slices.Sort(sorted)
	d := H2HDeltaStats{
		Min:    sorted[0],
		P10:    percentile(sorted, 10),
		Median: percentile(sorted, 50),
		P90:    percentile(sorted, 90),
		Max:    sorted[len(sorted)-1],
	}
	d.Mean, d.StdDev = meanStdDev(deltas)
	d.StdErr = d.StdDev / math.Sqrt(float64(len(deltas)))
	d.CI95Half = 1.96 * d.StdErr
	d.PValue = 1
	if d.StdErr > 0 {
		d.ZScore = d.Mean / d.StdErr
		d.PValue = math.Erfc(math.Abs(d.ZScore) / math.Sqrt2)
	} else if d.Mean != 0 {
		d.ZScore = math.Copysign(math.Inf(1), d.Mean)
		d.PValue = 0
	}
	d.Significant = d.PValue < 0.05
	return d
}

// summarizeH2HSkills compares every skill that either contestant owns or activated, those with the
// largest difference in points first
func summarizeH2HSkills(config *H2HConfig, run *H2HRun, trials int) []H2HSkillComparison {
	var skills []H2HSkillComparison
	find := func(skillId int) *H2HSkillComparison {
		k := slices.IndexFunc(skills, func(s H2HSkillComparison) bool { return s.SkillId == skillId })
		if k < 0 {
			skills = append(skills, H2HSkillComparison{SkillId: skillId})
			k = len(skills) - 1
		}
		return &skills[k]
	}
	for _, skill := range config.ContestantA.Skills {
		find(skill.SkillId).OwnedA = true
	}
	for _, skill := range config.ContestantB.Skills {
		find(skill.SkillId).OwnedB = true
	}
	n := float64(trials)
	for _, count := range run.SkillsA {
		s := find(int(count.SkillId))
		s.ProcRateA = float64(count.Activations) / n
		s.AvgPointsA = float64(count.TotalPoints) / n
	}
	for _, count := range run.SkillsB {
		s := find(int(count.SkillId))
		s.ProcRateB = float64(count.Activations) / n
		s.AvgPointsB = float64(count.TotalPoints) / n
	}
	for i := range skills {
		s := &skills[i]
		s.DeltaPoints = s.AvgPointsA - s.AvgPointsB
		if config.SkillName != nil {
			s.Name = config.SkillName(s.SkillId)
		}
		if config.SkillRarity != nil {
			s.Rarity = config.SkillRarity(s.SkillId)
		}
	}
	slices.SortStableFunc(skills, func(a, b H2HSkillComparison) int {
		return cmp.Or(cmp.Compare(math.Abs(b.DeltaPoints), math.Abs(a.DeltaPoints)), cmp.Compare(a.SkillId, b.SkillId))
	})
	return skills
}

// meanStdDev returns the mean and the sample standard deviation of values, 0 for fewer than 2
func meanStdDev(values []int) (mean, stdDev float64) {
	for _, v := range values {
		mean += float64(v)
	}
	mean /= float64(len(values))
	if len(values) < 2 {
		return mean, 0
	}
	for _, v := range values {
		stdDev += (float64(v) - mean) * (float64(v) - mean)
	}
	return mean, math.Sqrt(stdDev / float64(len(values)-1))
}

// percentile returns the value at a percentage of the ascending values by the nearest-rank method
func percentile(sorted []int, percent int) int {
	return sorted[min(max((percent*len(sorted)+99)/100-1, 0), len(sorted)-1)]
}

// bestOfMean returns the expected best of k races drawn with replacement from the ascending
// values, which is the sum of each value times the chance that it is the best
func bestOfMean(sorted []int, k float64) float64 {
	n := float64(len(sorted))
	mean, below := 0.0, 0.0
	for i, v := range sorted {
		through := math.Pow(float64(i+1)/n, k)
		mean += float64(v) * (through - below)
		below = through
	}
	return mean
}
