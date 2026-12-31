// Package racesim runs the race engine library and reads saved races for it.
package racesim

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unsafe"
)

const (
	// Interface version of the engine library that this package calls
	interfaceVersion = 13
	// Longest failure text that this package reads from the library
	errorTextCapacity = 1024
)

// Engine is the race engine library with its game data loaded. Different prepared races may run
// concurrently, but one prepared race is not safe for concurrent use. A failure reported during
// concurrent runs may carry the text of the other run's failure.
type Engine struct {
	// Game data that the library holds
	data uintptr

	prepare, release, run, releaseSkillSpans, possibleSkills, skillTrialsUseGpu, runSkillBatch, runLoadoutBatch, lastError *syscall.LazyProc
}

// skillLobbyRequest is a SkillLobby in the layout of the library's SkillLobby
type skillLobbyRequest struct {
	courseSetId, raceInstanceId, season, weather, groundCondition int32
	gateOrder                                                     [MaxRunners]uint8
	seeds                                                         *int32
	seedCount                                                     uintptr
}

// skillBatchRequest is a SkillBatch in the layout of the library's SkillBatch
type skillBatchRequest struct {
	runner                     uintptr
	skillIds, replacedSkillIds *int32
	skillCount                 uintptr
	lobbies                    *skillLobbyRequest
	lobbyCount                 uintptr
	scoreRules                 *ScoreRules
	stop                       *uint32
}

// skillBatchOutput is what the library stores for one skill batch, in the layout of its SkillBatchOutput
type skillBatchOutput struct {
	baselineScore  int64
	baselineWins   int64
	racesSimulated uint64
	tallies        *SkillTally
}

// request builds the library layout for a SkillBatch along with the backing lobby request slice
func (b *SkillBatch) request() (skillBatchRequest, []skillLobbyRequest) {
	lobbies := make([]skillLobbyRequest, len(b.Lobbies))
	for i := range b.Lobbies {
		l := &b.Lobbies[i]
		lobbies[i] = skillLobbyRequest{
			courseSetId:     l.CourseSetId,
			raceInstanceId:  l.RaceInstanceId,
			season:          l.Season,
			weather:         l.Weather,
			groundCondition: l.GroundCondition,
			gateOrder:       l.GateOrder,
			seeds:           unsafe.SliceData(l.Seeds),
			seedCount:       uintptr(len(l.Seeds)),
		}
	}
	req := skillBatchRequest{
		runner:           uintptr(b.Runner),
		skillIds:         unsafe.SliceData(b.SkillIds),
		replacedSkillIds: unsafe.SliceData(b.ReplacedSkillIds),
		skillCount:       uintptr(len(b.SkillIds)),
		lobbies:          unsafe.SliceData(lobbies),
		lobbyCount:       uintptr(len(lobbies)),
		scoreRules:       b.Rules,
		stop:             b.Stop,
	}
	return req, lobbies
}

// h2hLobbyRequest is an H2HLobby in the layout of the library's H2HLobby
type h2hLobbyRequest struct {
	roundIndex                                                    uint32
	courseSetId, raceInstanceId, season, weather, groundCondition int32
	moods, gateOrder                                              [MaxRunners]uint8
	_                                                             [4]byte
	seeds                                                         *int32
	seedCount                                                     uintptr
}

// loadoutRequest is a Loadout in the layout of the library's Loadout
type loadoutRequest struct {
	skills       *LoadoutSkill
	skillCount   uintptr
	runningStyle int32
	variant      uint32
}

// loadoutBatchRequest is a LoadoutBatch in the layout of the library's LoadoutBatch
type loadoutBatchRequest struct {
	races        *uintptr
	runners      *uintptr
	roundCount   uintptr
	variantCount uintptr
	loadouts     *loadoutRequest
	loadoutCount uintptr
	lobbies      *h2hLobbyRequest
	lobbyCount   uintptr
	scoreRules   *ScoreRules
	stop         *uint32
}

// loadoutBatchOutput is what the library stores for one loadout batch, in the layout of its
// LoadoutBatchOutput
type loadoutBatchOutput struct {
	outcomes       *H2HTrialOutcome
	trialCount     uintptr
	skills         *H2HSkillCount
	skillStride    uintptr
	racesSimulated uint64
	usedGPU        uint32
	_              uint32
}

// request builds the library layout for a LoadoutBatch along with the backing loadout and lobby
// request slices
func (b *LoadoutBatch) request() (loadoutBatchRequest, []loadoutRequest, []h2hLobbyRequest) {
	loadouts := make([]loadoutRequest, len(b.Loadouts))
	for i := range b.Loadouts {
		l := &b.Loadouts[i]
		loadouts[i] = loadoutRequest{
			skills:       unsafe.SliceData(l.Skills),
			skillCount:   uintptr(len(l.Skills)),
			runningStyle: l.RunningStyle,
			variant:      l.Variant,
		}
	}
	lobbies := make([]h2hLobbyRequest, len(b.Lobbies))
	for i := range b.Lobbies {
		l := &b.Lobbies[i]
		lobbies[i] = h2hLobbyRequest{
			roundIndex:      l.RoundIndex,
			courseSetId:     l.CourseSetId,
			raceInstanceId:  l.RaceInstanceId,
			season:          l.Season,
			weather:         l.Weather,
			groundCondition: l.GroundCondition,
			moods:           l.Moods,
			gateOrder:       l.GateOrder,
			seeds:           unsafe.SliceData(l.Seeds),
			seedCount:       uintptr(len(l.Seeds)),
		}
	}
	req := loadoutBatchRequest{
		races:        (*uintptr)(unsafe.Pointer(unsafe.SliceData(b.Races))),
		runners:      (*uintptr)(unsafe.Pointer(unsafe.SliceData(b.Runners))),
		roundCount:   uintptr(len(b.Runners)),
		variantCount: uintptr(len(b.Races) / len(b.Runners)),
		loadouts:     unsafe.SliceData(loadouts),
		loadoutCount: uintptr(len(loadouts)),
		lobbies:      unsafe.SliceData(lobbies),
		lobbyCount:   uintptr(len(lobbies)),
		scoreRules:   b.Rules,
		stop:         b.Stop,
	}
	return req, loadouts, lobbies
}

// trialOutput is what the library stores for one run, in the layout of its TrialOutput
type trialOutput struct {
	outcomes       *RunnerOutcome
	outcomeCount   uintptr
	skillSpans     *SkillSpan
	skillSpanCount uintptr
}

// PreparedRace identifies a field and course that the library holds for repeated runs
type PreparedRace uintptr

// Open loads the engine library and its game data. Both last for the life of the process.
func Open(files Files) (*Engine, error) {
	library := syscall.NewLazyDLL(files.LibraryPath())
	if err := library.Load(); err != nil {
		return nil, fmt.Errorf("load race engine library: %w", err)
	}
	version := library.NewProc("racesim_interface_version")
	open := library.NewProc("racesim_open")
	e := &Engine{
		prepare:           library.NewProc("racesim_prepare_saved_race"),
		release:           library.NewProc("racesim_release"),
		run:               library.NewProc("racesim_run"),
		releaseSkillSpans: library.NewProc("racesim_release_skill_spans"),
		possibleSkills:    library.NewProc("racesim_possible_skills"),
		skillTrialsUseGpu: library.NewProc("racesim_skill_trials_use_gpu"),
		runSkillBatch:     library.NewProc("racesim_run_skill_batch"),
		runLoadoutBatch:   library.NewProc("racesim_run_loadout_batch"),
		lastError:         library.NewProc("racesim_last_error"),
	}
	procs := [...]*syscall.LazyProc{
		version, open, e.prepare, e.release, e.run, e.releaseSkillSpans, e.possibleSkills, e.skillTrialsUseGpu,
		e.runSkillBatch, e.runLoadoutBatch, e.lastError,
	}
	for _, proc := range procs {
		if err := proc.Find(); err != nil {
			return nil, fmt.Errorf("race engine library has no function %s: %w", proc.Name, err)
		}
	}
	if found, _, _ := version.Call(); uint32(found) != interfaceVersion {
		return nil, fmt.Errorf("race engine library has interface version %d, expected %d", uint32(found), interfaceVersion)
	}
	directory := files.DataPath()
	masterPath := files.MasterPath
	e.data, _, _ = open.Call(
		uintptr(unsafe.Pointer(unsafe.StringData(directory))),
		uintptr(len(directory)),
		uintptr(unsafe.Pointer(unsafe.StringData(masterPath))),
		uintptr(len(masterPath)),
	)
	runtime.KeepAlive(directory)
	runtime.KeepAlive(masterPath)
	if e.data == 0 {
		return nil, fmt.Errorf("load race engine data: %w", e.lastFailure())
	}
	return e, nil
}

// lastFailure returns the failure that the library holds
func (e *Engine) lastFailure() error {
	var text [errorTextCapacity]byte
	length, _, _ := e.lastError.Call(uintptr(unsafe.Pointer(&text[0])), errorTextCapacity)
	return errors.New(strings.TrimSpace(string(text[:length])))
}

// Prepare has the library hold the field, course and conditions of a saved race file for repeated
// runs. Release frees the race.
func (e *Engine) Prepare(savedRace []byte) (PreparedRace, error) {
	if len(savedRace) == 0 {
		return 0, errors.New("prepare race: the race file is empty")
	}
	race, _, _ := e.prepare.Call(uintptr(unsafe.Pointer(&savedRace[0])), uintptr(len(savedRace)))
	if race == 0 {
		return 0, fmt.Errorf("prepare race: %w", e.lastFailure())
	}
	return PreparedRace(race), nil
}

// Release frees a prepared race
func (e *Engine) Release(race PreparedRace) {
	e.release.Call(uintptr(race))
}

// Run simulates one race per seed on all processor threads, stores the outcome of each runner and
// returns every skill span in seed order. The outcomes of seed k occupy the elements from
// k * runners in gate order, so outcomes holds len(seeds) * runners elements. The library
// overwrites the elements on each run.
func (e *Engine) Run(race PreparedRace, seeds []int32, outcomes []RunnerOutcome) ([]SkillSpan, error) {
	if len(seeds) == 0 || len(outcomes) == 0 {
		return nil, errors.New("run race: the run has no seeds or the race has no runners")
	}
	output := trialOutput{outcomes: &outcomes[0], outcomeCount: uintptr(len(outcomes))}
	status, _, _ := e.run.Call(
		e.data,
		uintptr(race),
		uintptr(unsafe.Pointer(&seeds[0])),
		uintptr(len(seeds)),
		uintptr(unsafe.Pointer(&output)),
	)
	if int32(status) != 0 {
		return nil, fmt.Errorf("run race: %w", e.lastFailure())
	}
	defer e.releaseSkillSpans.Call(uintptr(unsafe.Pointer(output.skillSpans)), output.skillSpanCount)
	return slices.Clone(unsafe.Slice(output.skillSpans, output.skillSpanCount)), nil
}

// PossibleSkills sets each element of possible, which holds one element per skill of the batch, to
// 1 when that skill can activate for the runner under any lobby of the batch, otherwise 0. Skills
// count as unable to activate only when a fixed fact of the race rules them out, such as the
// course, the ground, the condition or the running style.
func (e *Engine) PossibleSkills(race PreparedRace, batch *SkillBatch, possible []uint8) error {
	req, lobbies := batch.request()
	status, _, _ := e.possibleSkills.Call(
		e.data,
		uintptr(race),
		uintptr(unsafe.Pointer(&req)),
		uintptr(unsafe.Pointer(unsafe.SliceData(possible))),
	)
	runtime.KeepAlive(batch)
	runtime.KeepAlive(lobbies)
	if int32(status) != 0 {
		return fmt.Errorf("find possible skills: %w", e.lastFailure())
	}
	return nil
}

// RunsSkillTrialsOnGpu returns whether RunSkillBatch runs its races on the GPU. The first call
// builds the GPU kernels.
func (e *Engine) RunsSkillTrialsOnGpu() bool {
	usesGpu, _, _ := e.skillTrialsUseGpu.Call(e.data)
	return usesGpu != 0
}

// RunSkillBatch simulates the baseline races and every statically active candidate skill for each
// lobby of the batch, storing the accumulated per-skill tallies in tallies and returning the
// baseline score sum, baseline win count and total races simulated.
func (e *Engine) RunSkillBatch(race PreparedRace, batch *SkillBatch, tallies []SkillTally) (SkillBatchResult, error) {
	req, lobbies := batch.request()
	out := skillBatchOutput{tallies: unsafe.SliceData(tallies)}
	status, _, _ := e.runSkillBatch.Call(
		e.data,
		uintptr(race),
		uintptr(unsafe.Pointer(&req)),
		uintptr(unsafe.Pointer(&out)),
	)
	runtime.KeepAlive(batch)
	runtime.KeepAlive(lobbies)
	runtime.KeepAlive(tallies)
	if int32(status) != 0 {
		return SkillBatchResult{}, fmt.Errorf("run skill batch: %w", e.lastFailure())
	}
	return SkillBatchResult{
		BaselineScore:  out.baselineScore,
		BaselineWins:   out.baselineWins,
		RacesSimulated: int(out.racesSimulated),
	}, nil
}

// RunLoadoutBatch simulates every seed of every lobby once for each loadout of the batch, each in
// the field of the loadout's variant with the same gate, conditions, moods and seeds. outcomes holds
// one run of trials per loadout, each lobby by lobby in seed order. skills holds skillStride counts
// per loadout with the skill IDs filled in, ID 0 marking unused slots, and the library fills in the
// activation counts of the skills it finds. A skillStride of 0 skips the skill counts.
func (e *Engine) RunLoadoutBatch(batch *LoadoutBatch, outcomes []H2HTrialOutcome, skills []H2HSkillCount, skillStride int) (LoadoutBatchResult, error) {
	loadouts, rounds := len(batch.Loadouts), len(batch.Runners)
	if loadouts == 0 || rounds == 0 || len(batch.Races)%rounds != 0 || len(outcomes)%loadouts != 0 || skillStride < 0 || len(skills) < skillStride*loadouts {
		return LoadoutBatchResult{}, fmt.Errorf("run loadout batch: %d races, %d rounds, %d loadouts, %d outcomes and %d skill counts of stride %d do not fit together",
			len(batch.Races), rounds, loadouts, len(outcomes), len(skills), skillStride)
	}
	req, loadoutReqs, lobbies := batch.request()
	out := loadoutBatchOutput{
		outcomes:    unsafe.SliceData(outcomes),
		trialCount:  uintptr(len(outcomes) / loadouts),
		skills:      unsafe.SliceData(skills),
		skillStride: uintptr(skillStride),
	}
	status, _, _ := e.runLoadoutBatch.Call(
		e.data,
		uintptr(unsafe.Pointer(&req)),
		uintptr(unsafe.Pointer(&out)),
	)
	runtime.KeepAlive(batch)
	runtime.KeepAlive(loadoutReqs)
	runtime.KeepAlive(lobbies)
	runtime.KeepAlive(outcomes)
	runtime.KeepAlive(skills)
	if int32(status) != 0 {
		return LoadoutBatchResult{}, fmt.Errorf("run loadout batch: %w", e.lastFailure())
	}
	return LoadoutBatchResult{RacesSimulated: int(out.racesSimulated), UsedGPU: out.usedGPU != 0}, nil
}
