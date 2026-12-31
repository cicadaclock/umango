package racesim

import (
	"errors"
	"slices"
)

// LoadoutSkill is one skill of a loadout. The engine library reads this layout, so the fields stay
// in the order of its LoadoutSkill.
type LoadoutSkill struct {
	SkillId, Level int32
}

// Loadout is one build of the runner under test in a loadout batch
type Loadout struct {
	// Complete final skill list of the runner. Nil keeps the skills of the prepared race, and an
	// empty slice that is not nil runs the runner with no skills.
	Skills []LoadoutSkill
	// Running style from 1 to 4, numbered as in races.RunStyle, or 0 to keep the prepared race's
	RunningStyle int32
	// Row of LoadoutBatch.Races whose fields the loadout runs in
	Variant uint32
}

// LoadoutBatch is one engine call: the fields of each variant by round, the loadouts of the runner
// under test and the lobbies that every loadout runs with the same seeds
type LoadoutBatch struct {
	// Prepared races of each variant by round, Races[variant*len(Runners)+round]
	Races []PreparedRace
	// Index in the saved race of the runner under test, for each round
	Runners  []int
	Loadouts []Loadout
	Lobbies  []H2HLobby
	Rules    *ScoreRules
	// Optional non-zero cancellation flag checked by the engine during long batches
	Stop *uint32
}

// LoadoutBatchResult holds the totals returned by Engine.RunLoadoutBatch
type LoadoutBatchResult struct {
	RacesSimulated int
	UsedGPU        bool
}

// RunH2HBatch simulates every seed of every lobby twice, once with the runner of race A and once
// with the runner of race B in the same gate, conditions and field. Both outcome slices hold one
// element per seed, lobby by lobby in seed order. skillsA and skillsB hold the skills of each
// runner on entry, and the library fills in the activation counts of the skills it finds. It runs
// as a loadout batch of two loadouts, each keeping the skills of its own race.
func (e *Engine) RunH2HBatch(batch *H2HBatch, outcomesA, outcomesB []H2HTrialOutcome, skillsA, skillsB []H2HSkillCount) (H2HBatchResult, error) {
	if len(outcomesA) != len(outcomesB) || len(batch.RacesA) != len(batch.RacesB) || !slices.Equal(batch.RunnersA, batch.RunnersB) {
		return H2HBatchResult{}, errors.New("run head-to-head batch: the two sides differ in trials, rounds or runners under test")
	}
	trials, stride := len(outcomesA), max(len(skillsA), len(skillsB))
	outcomes := make([]H2HTrialOutcome, 2*trials)
	skills := make([]H2HSkillCount, 2*stride)
	copy(skills, skillsA)
	copy(skills[stride:], skillsB)
	result, err := e.RunLoadoutBatch(&LoadoutBatch{
		Races:    slices.Concat(batch.RacesA, batch.RacesB),
		Runners:  batch.RunnersA,
		Loadouts: []Loadout{{Variant: 0}, {Variant: 1}},
		Lobbies:  batch.Lobbies,
		Rules:    batch.Rules,
		Stop:     batch.Stop,
	}, outcomes, skills, stride)
	if err != nil {
		return H2HBatchResult{}, err
	}
	copy(outcomesA, outcomes[:trials])
	copy(outcomesB, outcomes[trials:])
	copy(skillsA, skills[:stride])
	copy(skillsB, skills[stride:])
	return H2HBatchResult{
		RacesSimulated: result.RacesSimulated,
		UsedGPU:        result.UsedGPU,
		SkillsA:        len(skillsA),
		SkillsB:        len(skillsB),
	}, nil
}
