//! C interface of the race engine, which the Umango application loads at run time.

use std::any::Any;
use std::num::NonZero;
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::path::Path;
use std::sync::Mutex;
use std::thread;

#[cfg(feature = "gpu")]
mod gpu_trials;

use uma_race_sim::api::{Frame, HorseInput, HorseResult, RaceInput, SkillInput, event_kind, span_kind};
use uma_race_sim::arena::{self, ArenaAllocator, ThreadArena};
use uma_race_sim::data::{DataEra, GameData, Master, corpus};
use uma_race_sim::sim::defs::Phase;
use uma_race_sim::sim::physics::{hp, stats};
use uma_race_sim::sim::race::{self, DT, Race};
use uma_race_sim::sim::skill::{self, SkillManager};
use uma_race_sim::sim::tick;

/// Serves each simulated race from an arena of its worker thread, and everything else from the system heap.
#[global_allocator]
static ALLOCATOR: ArenaAllocator = ArenaAllocator;

/// Version of this interface, checked by the application when it loads the library.
const INTERFACE_VERSION: u32 = 13;

/// HP that runs out within this many meters of the goal does not count as running out short of the goal.
const HP_OUT_GOAL_MARGIN: f32 = 0.1;

/// Most runners in one race.
const MAX_RUNNERS: usize = 18;

/// Lengths per second of the time between two finishers.
pub(crate) const LENGTHS_PER_SECOND: f32 = 6.0;

/// Upper limit in lengths of each winning margin that scores, from Nose upward. A wider margin is a Distance.
pub(crate) const MARGIN_LENGTH_LIMITS: [f32; 20] =
    [0.08, 0.16, 0.32, 0.5, 0.75, 1.0, 1.25, 1.5, 1.75, 2.0, 2.5, 3.0, 3.5, 4.0, 5.0, 6.0, 7.0, 8.0, 9.0, 10.0];

/// Start delay in seconds below which a start counts as a strong start.
pub(crate) const STRONG_START_DELAY: f32 = 0.02;

/// Bit flags in `H2HTrialOutcome.flags`.
pub(crate) const H2H_FLAG_FULL_SPURT: u32 = 1 << 0;
pub(crate) const H2H_FLAG_HP_OUT: u32 = 1 << 1;
pub(crate) const H2H_FLAG_RUSHED: u32 = 1 << 2;
pub(crate) const H2H_FLAG_STRONG_START: u32 = 1 << 3;
pub(crate) const H2H_FLAG_LATE_START: u32 = 1 << 4;

/// Distance in meters into the final leg within which a last spurt counts as a full spurt.
/// Matches `internal/races/race_decoder.go` (`spurtStartTolerance = 10`).
pub(crate) const FULL_SPURT_TOLERANCE: f32 = 10.0;

/// Target time brackets, each 0.1 second wide, of which the last holds every faster time.
pub(crate) const LAST_TARGET_TIME_BRACKET: i32 = 20;

/// Rarity of a normal skill, rare skill, unique skills (3..=5), and evolved skills (6).
const RARITY_NORMAL: i32 = 1;
const RARITY_RARE: i32 = 2;
const RARITY_FIRST_UNIQUE: i32 = 3;
const RARITY_LAST_UNIQUE: i32 = 5;
const RARITY_EVOLVED: i32 = 6;

/// Steps between two stops of a shared race. Closer stops skip more of each skill race and cost more to keep.
const STOP_INTERVAL_STEPS: u32 = 64;

/// Set in an activation flag when the skill activated.
const FIRED_SKILL: u8 = 1;

/// Set in an activation flag when the lower tier that the skill would replace activated.
const FIRED_REPLACED_TIER: u8 = 2;

/// Text of the last failure, read through `racesim_last_error`.
static LAST_ERROR: Mutex<String> = Mutex::new(String::new());

/// What one runner did in one simulated race. The application holds the same layout.
#[repr(C)]
#[derive(Clone, Copy, Default)]
pub struct RunnerOutcome {
    /// Finish order, counted from 0.
    finish_order: i32,
    /// Finish time in seconds of race simulation time, not the time that the game displays.
    finish_time: f32,
    /// Meters short of the goal when the previous finisher finished, 0 for the winner.
    finish_gap: f32,
    /// Start delay in seconds.
    start_delay: f32,
    /// 1 when the start delay cost the first frame of acceleration, otherwise 0.
    late_start: i32,
    /// Meters from the start of the late race to the start of the last spurt, negative without a last spurt.
    spurt_delay: f32,
    /// Target speed of the last spurt in meters per second.
    spurt_speed: f32,
    /// HP at the start of the race.
    start_hp: f32,
    /// HP at the finish.
    final_hp: f32,
    /// Meters short of the goal when HP first ran out, 0 when HP lasted to the goal.
    hp_out_distance: f32,
    /// HP that the runner needed after HP ran out.
    hp_shortfall: f32,
    /// Seconds spent dueling.
    duel_time: f32,
    /// Seconds in downhill mode before the late race.
    downhill_time_early: f32,
    /// Seconds in downhill mode in the late race.
    downhill_time_late: f32,
    /// Seconds in the Pace Up, Pace Up EX, Speed Up and Overtake modes.
    pace_up_time: f32,
    /// Seconds in Pace Down mode.
    pace_down_time: f32,
    /// Meters lost to lane changes and outside lanes on corners.
    world_transform_loss: f32,
}

/// A stretch of one race in which one runner had one skill active. The application holds the same layout.
#[repr(C)]
#[derive(Clone, Copy)]
pub struct SkillSpan {
    /// Index of the race in the seed list.
    race: i32,
    /// Gate index of the runner.
    runner: i32,
    skill_id: i32,
    /// 1 when the skill has no time limit and lasts the whole race, otherwise 0.
    passive: i32,
    /// Meters from the start at which the skill activated.
    start_distance: f32,
    /// Meters from the start at which the effect ended, at most the course distance.
    end_distance: f32,
}

/// What `racesim_run` stores. The application supplies `outcomes`. The library allocates `skill_spans`, which
/// `racesim_release_skill_spans` frees.
#[repr(C)]
pub struct TrialOutput {
    outcomes: *mut RunnerOutcome,
    outcome_count: usize,
    skill_spans: *mut SkillSpan,
    skill_span_count: usize,
}

/// One base lobby (course, conditions, gate order) and its race seeds. The application holds the same layout.
#[repr(C)]
#[derive(Clone, Copy)]
pub struct SkillLobby {
    course_set_id: i32,
    race_instance_id: i32,
    /// 1 Spring, 2 Summer, 3 Fall, 4 Winter, 5 Cherry Blossom.
    season: i32,
    /// 1 Sunny, 2 Cloudy, 3 Rainy, 4 Snow.
    weather: i32,
    /// 1 Good, 2 Soft, 3 Hard, 4 Bad.
    ground_condition: i32,
    /// Index in the saved race of the runner at each gate.
    gate_order: [u8; MAX_RUNNERS],
    seeds: *const i32,
    seed_count: usize,
}

/// The base scores of a team trial race, from team_stadium_raw_score. The application holds the same layout.
#[repr(C)]
pub struct ScoreRules {
    /// By finish order, counted from 0.
    pub(crate) place: [i32; 12],
    /// By the index in `MARGIN_LENGTH_LIMITS` of the winning margin, then Distance.
    pub(crate) margin: [i32; 21],
    /// By the number of tenths of a second under the standard course time.
    pub(crate) target_time: [i32; 21],
    /// By rarity from the first unique rarity (3..=5), then by skill level from 1.
    pub(crate) unique_skill: [[i32; 10]; 3],
    pub(crate) evolved_skill: i32,
    pub(crate) rare_skill: i32,
    pub(crate) normal_skill: i32,
    pub(crate) long_shot: i32,
    /// A long shot finishes within this place, counted from 1.
    pub(crate) long_shot_place: i32,
    /// A long shot is this favorite or lower.
    pub(crate) long_shot_popularity: i32,
    pub(crate) rushed: i32,
    pub(crate) rushed_per_second: i32,
    pub(crate) strong_start: i32,
    /// Ahead of all runners of the same running style going into the mid-race and going into the late race.
    pub(crate) positioning: [i32; 2],
}

/// One batch of lobbies and candidate skills of a skill survey. The application holds the same layout.
#[repr(C)]
pub struct SkillBatch {
    /// Index in the saved race of the runner under test.
    runner: usize,
    /// Candidate skills, in ascending order.
    skill_ids: *const i32,
    /// For each skill, the lower tier that the runner owns and the skill would replace, otherwise 0.
    replaced_skill_ids: *const i32,
    skill_count: usize,
    /// Base lobbies to run (ordered by course distance ascending).
    lobbies: *const SkillLobby,
    lobby_count: usize,
    score_rules: *const ScoreRules,
    /// Optional non-zero cancellation flag checked between chunks/steps and CPU lobbies.
    stop: *const std::sync::atomic::AtomicU32,
}

/// Accumulated results of one candidate skill across a batch of lobbies. The application holds the same layout.
#[repr(C)]
#[derive(Clone, Copy, Default)]
pub struct SkillTally {
    /// Races in which the skill activated (at least one effect span).
    pub(crate) activations: i64,
    /// Sum of win changes against the baseline (1 won, -1 lost a win, 0 unchanged).
    pub(crate) win_delta: i64,
    /// Sum of team trial score changes before bonuses against the baseline.
    pub(crate) score_delta: i64,
}

/// Accumulated baseline and per-skill results of `racesim_run_skill_batch`. The application holds the same layout.
#[repr(C)]
pub struct SkillBatchOutput {
    baseline_score: i64,
    baseline_wins: i64,
    races_simulated: u64,
    /// Writable array of `skill_count` tallies.
    tallies: *mut SkillTally,
}

/// One H2H lobby: a round's course and conditions with the gate order, moods and race seeds that every loadout
/// shares. The application holds the same layout.
#[repr(C)]
#[derive(Clone, Copy)]
pub struct H2HLobby {
    pub round_index: u32,
    pub course_set_id: i32,
    pub race_instance_id: i32,
    pub season: i32,
    pub weather: i32,
    pub ground_condition: i32,
    /// Mood override per runner in base race index order: 0 keeps recorded mood, 1..=5 overrides motivation.
    pub moods: [u8; MAX_RUNNERS],
    /// Index in the base race of the runner at each gate.
    pub gate_order: [u8; MAX_RUNNERS],
    pub _pad: [u8; 4],
    pub seeds: *const i32,
    pub seed_count: usize,
}

/// One skill of a loadout. The application holds the same layout.
#[repr(C)]
#[derive(Clone, Copy)]
pub struct LoadoutSkill {
    pub skill_id: i32,
    pub level: i32,
}

/// One build of the runner under test: its skills, running style and field variant. The application holds the same
/// layout.
#[repr(C)]
#[derive(Clone, Copy)]
pub struct Loadout {
    /// Complete final skill list of the runner under test. Null keeps the prepared race's own skills.
    pub skills: *const LoadoutSkill,
    pub skill_count: usize,
    /// Running style override (1..=4), or 0 to keep the prepared race's style.
    pub running_style: i32,
    /// Field variant index (row of `races`, e.g. for popularity/grade variants or teammate side).
    pub variant: u32,
}

/// The saved races of each field variant by round, the tested runner of each round, the loadouts to try and the lobbies
/// that every loadout runs. The application holds the same layout.
#[repr(C)]
pub struct LoadoutBatch {
    /// Prepared races laid out as `races[variant * round_count + round]`.
    pub races: *const *const RaceInput,
    /// Index in the saved race of the runner under test for each round (`runners[round]`).
    pub runners: *const usize,
    pub round_count: usize,
    pub variant_count: usize,
    pub loadouts: *const Loadout,
    pub loadout_count: usize,
    pub lobbies: *const H2HLobby,
    pub lobby_count: usize,
    pub score_rules: *const ScoreRules,
    pub stop: *const std::sync::atomic::AtomicU32,
}

/// The team trial score of the tested runner in one H2H trial, by part, with what happened in the race. The
/// application holds the same layout.
#[repr(C)]
#[derive(Clone, Copy, Default)]
pub struct H2HTrialOutcome {
    pub total_score: i32,
    pub place_score: i32,
    pub margin_score: i32,
    pub target_time_score: i32,
    pub long_shot_score: i32,
    pub unique_skill_score: i32,
    pub rare_skill_score: i32,
    pub normal_skill_score: i32,
    pub strong_start_score: i32,
    pub positioning_score: i32,
    pub rushed_score: i32,
    pub finish_order: i32,
    pub flags: u32,
}

/// What one skill of a tested runner did across the trials of one loadout. The application holds the same layout.
#[repr(C)]
#[derive(Clone, Copy, Default)]
pub struct H2HSkillCount {
    pub skill_id: i32,
    pub _pad: i32,
    /// Trials in which the skill took effect.
    pub activations: u64,
    /// Skill events, each of which scores.
    pub events: u64,
    pub total_points: i64,
}

/// What `racesim_run_loadout_batch` stores. The application supplies every array and the skill ids of `skills`. The
/// application holds the same layout.
#[repr(C)]
pub struct LoadoutBatchOutput {
    /// Outcomes laid out loadout-major: `outcomes[m * trial_count + t]`.
    pub outcomes: *mut H2HTrialOutcome,
    pub trial_count: usize,
    /// Optional per-skill activation counts laid out loadout-major: `skills[m * skill_stride ..]`.
    /// Skill IDs are prefilled by caller; skill_id == 0 marks unused trailing slots.
    /// If `skills` is null or `skill_stride == 0`, per-skill counting is skipped cleanly.
    pub skills: *mut H2HSkillCount,
    pub skill_stride: usize,
    pub races_simulated: u64,
    pub used_gpu: u32,
    pub _pad: u32,
}

/// What a finished H2H race recorded of the tested runner that its outcome reads, from a CPU race or GPU planes.
pub(crate) struct H2HRecord {
    pub(crate) finish_order: i32,
    /// Seconds between the winner and the runner in second place.
    pub(crate) second_gap: f32,
    pub(crate) finish_time_scaled: f32,
    pub(crate) rushed_seconds: f32,
    pub(crate) start_delay: f32,
    pub(crate) positioning_bits: u32,
    pub(crate) final_hp: f32,
    pub(crate) last_spurt_start: f32,
}

/// Where loadout trials go: the outcomes and skill counts of each loadout in turn.
pub(crate) struct H2HSinks<'a> {
    /// Index of the first trial of each lobby, the same for every loadout.
    first_trials: Vec<usize>,
    outcomes: Vec<&'a mut [H2HTrialOutcome]>,
    /// Empty for every loadout when the application does not count skills.
    counts: Vec<&'a mut [H2HSkillCount]>,
}

impl H2HSinks<'_> {
    /// Zeroes every outcome and count, keeping the skill ids.
    fn clear(&mut self) {
        for outcomes in &mut self.outcomes {
            outcomes.fill(H2HTrialOutcome::default());
        }
        for count in self.counts.iter_mut().flat_map(|counts| counts.iter_mut()) {
            *count = H2HSkillCount { skill_id: count.skill_id, ..Default::default() };
        }
    }

    /// Scores seed `seed` of prepared lobby `lobby_idx` (every lobby of the first loadout, then the next) and stores the
    /// outcome. `skills` holds each skill of the tested runner with its skill events and whether it took effect, which
    /// adds to the skill counts of the loadout.
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn store(
        &mut self,
        lobby_idx: usize,
        seed: usize,
        lobby: &PreparedLobby,
        record: &H2HRecord,
        skills: impl Iterator<Item = (i32, u32, bool)>,
        rules: &ScoreRules,
        data: &GameData,
    ) {
        let (loadout, round_lobby) = (lobby_idx / self.first_trials.len(), lobby_idx % self.first_trials.len());
        let entry = &lobby.input.horses[lobby.gate];
        let finish_order = record.finish_order;
        let mut o = H2HTrialOutcome { finish_order, ..Default::default() };
        o.place_score = rules.place.get(finish_order as usize).copied().unwrap_or(0);
        if finish_order == 0 {
            let lengths = record.second_gap * LENGTHS_PER_SECOND;
            let margin = MARGIN_LENGTH_LIMITS.iter().position(|&limit| lengths < limit).unwrap_or(MARGIN_LENGTH_LIMITS.len());
            o.margin_score = rules.margin[margin];
        }
        if finish_order < rules.long_shot_place && entry.popularity >= rules.long_shot_popularity {
            o.long_shot_score = rules.long_shot;
        }
        // The game compares with the standard course time rounded up to a tenth of a second
        let standard_tenths = (lobby.border_time as f64 * 10.0).ceil();
        let tenths_under = (standard_tenths - record.finish_time_scaled as f64 * 10.0).floor() as i32;
        if tenths_under > 0 {
            o.target_time_score = rules.target_time[tenths_under.min(LAST_TARGET_TIME_BRACKET) as usize];
        }
        if record.rushed_seconds > 0.0 {
            // The first second of a rush does not count
            o.rushed_score = rules.rushed + rules.rushed_per_second * (record.rushed_seconds as i32 - 1).max(0);
            o.flags |= H2H_FLAG_RUSHED;
        }
        if record.start_delay < STRONG_START_DELAY {
            o.strong_start_score = rules.strong_start;
            o.flags |= H2H_FLAG_STRONG_START;
        }
        if record.start_delay > DT {
            o.flags |= H2H_FLAG_LATE_START;
        }
        if record.positioning_bits & 1 != 0 {
            o.positioning_score += rules.positioning[0];
        }
        if record.positioning_bits & 2 != 0 {
            o.positioning_score += rules.positioning[1];
        }
        let counts = &mut *self.counts[loadout];
        for (skill_id, events, activated) in skills {
            let level = entry.skills.iter().find(|skill| skill.skill_id == skill_id).map_or(1, |skill| skill.level);
            let points = skill_event_value(skill_id, level, rules, data) * events as i32;
            match data.skills.get(&skill_id).map_or(0, |skill| skill.rarity) {
                RARITY_NORMAL => o.normal_skill_score += points,
                RARITY_RARE | RARITY_EVOLVED => o.rare_skill_score += points,
                RARITY_FIRST_UNIQUE..=RARITY_LAST_UNIQUE => o.unique_skill_score += points,
                _ => {}
            }
            if let Some(count) = counts.iter_mut().find(|count| count.skill_id == skill_id) {
                count.activations += activated as u64;
                count.events += events as u64;
                count.total_points += points as i64;
            }
        }
        // A last spurt from the start of the final leg, or just past it, is a full spurt, reckoned as the race decoder does
        let past = record.last_spurt_start - lobby.distance as f32 * 2.0 / 3.0;
        if past >= 0.0 && past < FULL_SPURT_TOLERANCE {
            o.flags |= H2H_FLAG_FULL_SPURT;
        }
        if record.final_hp <= 0.0 {
            o.flags |= H2H_FLAG_HP_OUT;
        }
        o.total_score = o.place_score
            + o.margin_score
            + o.target_time_score
            + o.long_shot_score
            + o.unique_skill_score
            + o.rare_skill_score
            + o.normal_skill_score
            + o.strong_start_score
            + o.positioning_score
            + o.rushed_score;
        self.outcomes[loadout][self.first_trials[round_lobby] + seed] = o;
    }
}

/// What the runner under test did in one race with no added skill.
#[derive(Clone, Copy, Default)]
pub(crate) struct BaselineOutcome {
    /// Team trial score before bonuses.
    pub(crate) score: i32,
    /// Finish order, counted from 0.
    pub(crate) finish_order: i32,
}

/// What one added skill changed in one race, against the baseline of that race.
#[derive(Clone, Copy, Default)]
struct SkillOutcome {
    /// 1 when the skill won the race, -1 when it lost a won race, otherwise 0.
    win_delta: i32,
    /// Change of the team trial score before bonuses.
    score_delta: i32,
}

/// A prepared base lobby with its static course facts and the subset of candidate skills that can activate on it.
pub(crate) struct PreparedLobby {
    pub(crate) input: RaceInput,
    pub(crate) gate: usize,
    pub(crate) distance: i32,
    pub(crate) border_time: f32,
    pub(crate) seeds: Vec<i32>,
    /// Indices into `skill_ids` / `replaced_skill_ids` that can activate on this specific lobby.
    pub(crate) active_skills: Vec<usize>,
}

/// Returns the text of a panic.
fn panic_text(panic: Box<dyn Any + Send>) -> String {
    match (panic.downcast_ref::<String>(), panic.downcast_ref::<&str>()) {
        (Some(text), _) => text.clone(),
        (None, Some(text)) => text.to_string(),
        (None, None) => "the race engine stopped unexpectedly".to_string(),
    }
}

/// Runs a fallible body, keeping a failure or panic from crossing into the caller. The body's value is returned, or
/// `fallback` after storing the failure text.
fn guarded<T>(fallback: T, body: impl FnOnce() -> Result<T, String>) -> T {
    let failure = match catch_unwind(AssertUnwindSafe(body)) {
        Ok(Ok(value)) => return value,
        Ok(Err(text)) => text,
        Err(panic) => panic_text(panic),
    };
    if let Ok(mut last) = LAST_ERROR.lock() {
        *last = failure;
    }
    fallback
}

/// Returns the version of this interface.
#[unsafe(no_mangle)]
pub extern "C" fn racesim_interface_version() -> u32 {
    INTERFACE_VERSION
}

/// Copies the text of the last failure into `buffer` and returns the number of bytes copied.
///
/// # Safety
/// `buffer` must be writable for `capacity` bytes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn racesim_last_error(buffer: *mut u8, capacity: usize) -> usize {
    let Ok(last) = LAST_ERROR.lock() else { return 0 };
    let length = last.len().min(capacity);
    unsafe { std::ptr::copy_nonoverlapping(last.as_ptr(), buffer, length) };
    length
}

/// Loads the current game data from a folder, given as UTF-8, and replaces its master tables from `master_path` when
/// non-empty and readable (for example, the game's live `master.mdb`). Returns null on failure. The data lasts for the
/// life of the process.
///
/// # Safety
/// `directory` must be readable for `length` bytes, and `master_path` for `master_length` bytes when `master_length`
/// is non-zero.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn racesim_open(
    directory: *const u8,
    length: usize,
    master_path: *const u8,
    master_length: usize,
) -> *mut GameData {
    guarded(std::ptr::null_mut(), || {
        let bytes = unsafe { std::slice::from_raw_parts(directory, length) };
        let path = std::str::from_utf8(bytes).map_err(|error| error.to_string())?;
        let mut data = GameData::load(Path::new(path), DataEra::current())?;
        if master_length > 0 && !master_path.is_null() {
            let master_bytes = unsafe { std::slice::from_raw_parts(master_path, master_length) };
            if let Ok(master_str) = std::str::from_utf8(master_bytes) {
                if let Ok(master) = Master::load(Path::new(master_str)) {
                    data.skills = master.skill_data.clone();
                    data.master = master;
                }
            }
        }
        Ok(Box::into_raw(Box::new(data)))
    })
}

/// Reads the field, course and conditions of a saved race, given as JSON. The recorded result is not used. Returns
/// null on failure. `racesim_release` frees the race.
///
/// # Safety
/// `json` must be readable for `length` bytes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn racesim_prepare_saved_race(json: *const u8, length: usize) -> *mut RaceInput {
    guarded(std::ptr::null_mut(), || {
        let bytes = unsafe { std::slice::from_raw_parts(json, length) };
        let text = std::str::from_utf8(bytes).map_err(|error| error.to_string())?;
        let (mut input, _) = corpus::parse_race(text)?;
        // The engine does not implement race items
        for horse in &mut input.horses {
            horse.item_ids.clear();
        }
        Ok(Box::into_raw(Box::new(input)))
    })
}

/// Frees a race from `racesim_prepare_saved_race`.
///
/// # Safety
/// `race` must come from `racesim_prepare_saved_race` and must not be used afterward.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn racesim_release(race: *mut RaceInput) {
    drop(unsafe { Box::from_raw(race) });
}

/// Simulates one race per seed on all processor threads and stores the outcome of each runner and every skill span.
/// The outcomes of seed `k` occupy the elements from `k * runners` in gate order, and the skill spans are in seed
/// order, so the result does not depend on the thread count. Returns 0 on success. One caller at a time may use the
/// race. The data is read only.
///
/// # Safety
/// `data` must come from `racesim_open` and `race` from `racesim_prepare_saved_race`. `seeds` must be readable for
/// `seed_count` elements. `output` must be writable, and its `outcomes` writable for `outcome_count` elements.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn racesim_run(
    data: *const GameData,
    race: *const RaceInput,
    seeds: *const i32,
    seed_count: usize,
    output: *mut TrialOutput,
) -> i32 {
    guarded(1, || {
        let (data, race, output) = unsafe { (&*data, &*race, &mut *output) };
        let seeds = unsafe { std::slice::from_raw_parts(seeds, seed_count) };
        let outcome_count = output.outcome_count;
        let outcomes = unsafe { std::slice::from_raw_parts_mut(output.outcomes, outcome_count) };
        let runners = race.horses.len();
        if outcome_count != seed_count * runners {
            return Err(format!("{seed_count} races of {runners} runners cannot fill {outcome_count} outcomes"));
        }
        let threads = thread::available_parallelism().map_or(1, NonZero::get).min(seed_count);
        let seeds_per_thread = seed_count.div_ceil(threads);
        let spans = thread::scope(|scope| {
            let workers: Vec<_> = seeds
                .chunks(seeds_per_thread)
                .zip(outcomes.chunks_mut(seeds_per_thread * runners))
                .enumerate()
                .map(|(worker, (seeds, outcomes))| {
                    scope.spawn(move || {
                        let _arena = ThreadArena::attach();
                        let mut input = race.clone();
                        let mut spans = Vec::new();
                        let races = seeds.iter().zip(outcomes.chunks_mut(runners)).enumerate();
                        for (offset, (&seed, outcomes)) in races {
                            input.random_seed = seed;
                            let race_index = (worker * seeds_per_thread + offset) as i32;
                            run_race(&input, data, race_index, outcomes, &mut spans);
                        }
                        spans
                    })
                })
                .collect();
            let mut spans = Vec::new();
            for worker in workers {
                spans.extend(worker.join().map_err(panic_text)?);
            }
            Ok::<_, String>(spans)
        })?;
        let spans = spans.into_boxed_slice();
        output.skill_span_count = spans.len();
        output.skill_spans = Box::into_raw(spans).cast();
        Ok(0)
    })
}

/// Frees the skill spans of a `TrialOutput`.
///
/// # Safety
/// `spans` and `count` must come from one `TrialOutput`, and the spans must not be used afterward.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn racesim_release_skill_spans(spans: *mut SkillSpan, count: usize) {
    drop(unsafe { Box::from_raw(std::ptr::slice_from_raw_parts_mut(spans, count)) });
}

/// Stores 1 for each skill of a batch that can activate for the runner under any lobby of `batch`, otherwise 0.
/// A skill counts as unable to activate only when a fixed fact of the race rules it out, such as the course, the
/// ground, the condition or the running style. Returns 0 on success.
///
/// # Safety
/// `data` must come from `racesim_open` and `race` from `racesim_prepare_saved_race`. The arrays of `batch` must be
/// readable for their counts, and `possible` writable for `skill_count` elements.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn racesim_possible_skills(
    data: *const GameData,
    race: *const RaceInput,
    batch: *const SkillBatch,
    possible: *mut u8,
) -> i32 {
    guarded(1, || {
        let (data, base, batch) = unsafe { (&*data, &*race, &*batch) };
        let skills = unsafe { std::slice::from_raw_parts(batch.skill_ids, batch.skill_count) };
        let lobbies = unsafe { std::slice::from_raw_parts(batch.lobbies, batch.lobby_count) };
        let possible = unsafe { std::slice::from_raw_parts_mut(possible, batch.skill_count) };
        possible.fill(0);
        if skills.is_empty() || lobbies.is_empty() {
            return Ok(0);
        }
        let prepared: Vec<(RaceInput, usize)> =
            lobbies.iter().map(|lobby| varied_lobby(base, batch.runner, lobby)).collect();
        let atomic_flags: Vec<std::sync::atomic::AtomicU8> =
            (0..skills.len()).map(|_| std::sync::atomic::AtomicU8::new(0)).collect();
        for_each_on_threads(
            prepared.into_iter(),
            || (),
            |_, (input, gate)| {
                // SAFETY: `unused_race` ends with this closure.
                let _scope = unsafe { arena::open_scope() };
                let mut unused_race = race::init(&input, data);
                for (flag, &skill_id) in atomic_flags.iter().zip(skills) {
                    if flag.load(std::sync::atomic::Ordering::Relaxed) == 0
                        && !skill::never_activates(&mut unused_race, gate, skill_id)
                    {
                        flag.store(1, std::sync::atomic::Ordering::Relaxed);
                    }
                }
            },
        )?;
        for (dst, src) in possible.iter_mut().zip(&atomic_flags) {
            *dst = src.load(std::sync::atomic::Ordering::Relaxed);
        }
        Ok(0)
    })
}

/// Returns 1 when `racesim_run_skill_batch` runs its races on the GPU, otherwise 0. The first call builds the GPU
/// kernels.
///
/// # Safety
/// `data` must come from `racesim_open`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn racesim_skill_trials_use_gpu(data: *const GameData) -> usize {
    guarded(0, || {
        #[cfg(feature = "gpu")]
        if gpu_trials::available(unsafe { &*data }) {
            return Ok(1);
        }
        #[cfg(not(feature = "gpu"))]
        let _ = data;
        Ok(0)
    })
}

/// Runs the baseline races and every statically active candidate skill for every lobby of `batch`, storing the
/// accumulated baseline and per-skill tallies in `output`. Uses GPU V2 (`GpuInitializer` + Wave32 `Runner`) when
/// available, falling back to CPU threads otherwise. Returns 0 on success.
///
/// # Safety
/// `data` must come from `racesim_open` and `race` from `racesim_prepare_saved_race`. The arrays of `batch` and
/// `batch.score_rules` must be readable for their counts, and `output.tallies` writable for `skill_count` elements.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn racesim_run_skill_batch(
    data: *const GameData,
    race: *const RaceInput,
    batch: *const SkillBatch,
    output: *mut SkillBatchOutput,
) -> i32 {
    guarded(1, || {
        let (data, base, batch, output) = unsafe { (&*data, &*race, &*batch, &mut *output) };
        let skills = unsafe { std::slice::from_raw_parts(batch.skill_ids, batch.skill_count) };
        let replaced = unsafe { std::slice::from_raw_parts(batch.replaced_skill_ids, batch.skill_count) };
        let raw_lobbies = unsafe { std::slice::from_raw_parts(batch.lobbies, batch.lobby_count) };
        let rules = unsafe { &*batch.score_rules };
        let stop = unsafe { batch.stop.as_ref() };
        let tallies = unsafe { std::slice::from_raw_parts_mut(output.tallies, batch.skill_count) };

        let lobbies = prepare_lobbies(data, base, batch.runner, raw_lobbies, skills, replaced)?;

        #[cfg(feature = "gpu")]
        if gpu_trials::available(data) {
            if let Some((b_score, b_wins, races_sim)) =
                gpu_trials::run_skill_batch(data, &lobbies, skills, replaced, rules, stop, tallies)
            {
                output.baseline_score = b_score;
                output.baseline_wins = b_wins;
                output.races_simulated = races_sim;
                return Ok(0);
            }
        }

        let (b_score, b_wins, races_sim) =
            run_skill_batch_cpu(data, base, batch.runner, &lobbies, skills, replaced, rules, stop, tallies)?;
        output.baseline_score = b_score;
        output.baseline_wins = b_wins;
        output.races_simulated = races_sim;
        Ok(0)
    })
}

/// Builds each lobby's base `RaceInput`, course facts, and the exact subset of candidate skills that can activate on
/// that specific lobby (filtering out fixed mismatches like wrong season, weather, ground, track, or gate).
fn prepare_lobbies(
    data: &GameData,
    base: &RaceInput,
    runner: usize,
    raw_lobbies: &[SkillLobby],
    skills: &[i32],
    replaced: &[i32],
) -> Result<Vec<PreparedLobby>, String> {
    let mut prepared: Vec<Option<PreparedLobby>> = (0..raw_lobbies.len()).map(|_| None).collect();
    let slots: Vec<(usize, RaceInput, usize, Vec<i32>)> = raw_lobbies
        .iter()
        .enumerate()
        .map(|(idx, lobby)| {
            let (input, gate) = varied_lobby(base, runner, lobby);
            let seeds = if lobby.seed_count == 0 {
                Vec::new()
            } else {
                unsafe { std::slice::from_raw_parts(lobby.seeds, lobby.seed_count) }.to_vec()
            };
            (idx, input, gate, seeds)
        })
        .collect();
    let results = Mutex::new(Vec::with_capacity(slots.len()));
    for_each_on_threads(
        slots.into_iter(),
        || (),
        |_, (idx, input, gate, seeds)| {
            let (distance, border_time, active_skills) = {
                // SAFETY: `unused_race` ends with this block; only primitive values and an outside-allocated Vec leave.
                let _scope = unsafe { arena::open_scope() };
                let mut unused_race = race::init(&input, data);
                let distance = unused_race.info.race_course_set.distance;
                let border_time = unused_race.info.border_time_scaled;
                let mut active = arena::outside(|| Vec::with_capacity(skills.len()));
                for k in 0..skills.len() {
                    let can_new = !skill::never_activates(&mut unused_race, gate, skills[k]);
                    let can_old = replaced[k] != 0 && !skill::never_activates(&mut unused_race, gate, replaced[k]);
                    if can_new || can_old {
                        arena::outside(|| active.push(k));
                    }
                }
                (distance, border_time, active)
            };
            results.lock().unwrap().push((idx, PreparedLobby { input, gate, distance, border_time, seeds, active_skills }));
        },
    )?;
    for (idx, item) in results.into_inner().unwrap() {
        prepared[idx] = Some(item);
    }
    Ok(prepared.into_iter().map(|o| o.unwrap()).collect())
}

/// CPU fallback for `racesim_run_skill_batch`: runs each lobby's seeds using a watching baseline race and
/// `SharedRace` checkpoints, matching the GPU result bit for bit.
#[allow(clippy::too_many_arguments)]
fn run_skill_batch_cpu(
    data: &GameData,
    base: &RaceInput,
    runner: usize,
    lobbies: &[PreparedLobby],
    skills: &[i32],
    replaced: &[i32],
    rules: &ScoreRules,
    stop: Option<&std::sync::atomic::AtomicU32>,
    tallies: &mut [SkillTally],
) -> Result<(i64, i64, u64), String> {
    tallies.fill(SkillTally::default());
    let mut baseline_score: i64 = 0;
    let mut baseline_wins: i64 = 0;
    let mut races_simulated: u64 = 0;
    let can_share: Vec<bool> = skills
        .iter()
        .map(|&id| skill::stays_baseline_until_first_effect(data, base, runner, id))
        .collect();

    for lobby in lobbies {
        if stop.is_some_and(|flag| flag.load(std::sync::atomic::Ordering::Relaxed) != 0) {
            break;
        }
        let active = &lobby.active_skills;
        let active_ids: Vec<i32> = active.iter().map(|&k| skills[k]).collect();
        let active_replaced: Vec<i32> = active.iter().map(|&k| replaced[k]).collect();
        let seed_count = lobby.seeds.len();
        let active_count = active.len();

        let mut baselines = vec![BaselineOutcome::default(); seed_count];
        let mut activations = vec![0u8; active_count * seed_count];
        let rows = activations.chunks_mut(active_count.max(1)).chain(std::iter::repeat_with(|| &mut [][..]));
        for_each_on_threads(
            lobby.seeds.iter().copied().zip(&mut baselines).zip(rows),
            || lobby.input.clone(),
            |input, ((seed, baseline), row)| {
                input.random_seed = seed;
                let horse = &mut input.horses[lobby.gate];
                let base_skill_len = horse.skills.len();
                horse.skills.extend(active_ids.iter().map(|&skill_id| SkillInput { skill_id, level: 1 }));
                horse.muted_skills = active_ids.clone();
                horse.observed_skills = active_ids.clone();
                let _scope = unsafe { arena::open_scope() };
                let (race, pos_score) = simulate_to_finish(input, data, lobby.gate, rules);
                row.fill(0);
                for span in race.recorder.skill_spans.iter().filter(|span| span.horse == lobby.gate) {
                    if let Ok(a) = active_ids.binary_search(&span.skill_id) {
                        row[a] |= FIRED_SKILL;
                    }
                    for (flag, _) in row.iter_mut().zip(&active_replaced).filter(|(_, tier)| **tier == span.skill_id) {
                        *flag |= FIRED_REPLACED_TIER;
                    }
                }
                *baseline = BaselineOutcome {
                    score: pos_score + race_score(&race, input, lobby.gate, rules),
                    finish_order: race.recorder.results[lobby.gate].finish_order,
                };
                let horse = &mut input.horses[lobby.gate];
                horse.skills.truncate(base_skill_len);
                horse.muted_skills.clear();
                horse.observed_skills.clear();
            },
        )?;
        for b in &baselines {
            baseline_score += b.score as i64;
            if b.finish_order == 0 {
                baseline_wins += 1;
            }
        }
        races_simulated += seed_count as u64;
        if active_count == 0 {
            continue;
        }

        // Build per-seed race inputs and shared stops for active skills that activated.
        let seed_inputs: Vec<RaceInput> = lobby
            .seeds
            .iter()
            .map(|&seed| {
                let mut input = lobby.input.clone();
                input.random_seed = seed;
                input
            })
            .collect();
        let mut shared_races: Vec<Option<SharedRace<'_>>> = (0..seed_count).map(|_| None).collect();
        for_each_on_threads(
            shared_races.iter_mut().enumerate(),
            || (),
            |_, (s, shared)| {
                let row = &activations[s * active_count..][..active_count];
                let (kept, tiers): (Vec<_>, Vec<_>) = (0..active_count)
                    .filter(|&a| row[a] != 0 && can_share[active[a]])
                    .map(|a| (active_ids[a], active_replaced[a]))
                    .unzip();
                if !kept.is_empty() {
                    *shared = Some(SharedRace::new(&seed_inputs[s], lobby.gate, data, [&kept, &tiers], rules));
                }
            },
        )?;

        let mut results = vec![(SkillOutcome::default(), false); active_count * seed_count];
        let mut ran_count = std::sync::atomic::AtomicU64::new(0);
        for_each_on_threads(
            results.iter_mut().enumerate(),
            || seed_inputs.clone(),
            |inputs, (pos, out)| {
                let (a, s) = (pos / seed_count, pos % seed_count);
                let flag = activations[s * active_count + a];
                let k = active[a];
                if flag != 0 || !can_share[k] {
                    let stop = if can_share[k] {
                        shared_races[s].as_ref().and_then(|shared| shared.stop_before(active_ids[a]))
                    } else {
                        None
                    };
                    *out = run_skill_race(
                        &mut inputs[s],
                        lobby.gate,
                        data,
                        [active_ids[a], active_replaced[a]],
                        stop,
                        &baselines[s],
                        rules,
                    );
                    ran_count.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
                } else {
                    *out = (SkillOutcome::default(), false);
                }
            },
        )?;
        races_simulated += *ran_count.get_mut();
        for a in 0..active_count {
            let tally = &mut tallies[active[a]];
            for &(outcome, activated) in &results[a * seed_count..(a + 1) * seed_count] {
                if activated {
                    tally.activations += 1;
                }
                tally.win_delta += outcome.win_delta as i64;
                tally.score_delta += outcome.score_delta as i64;
            }
        }
    }

    Ok((baseline_score, baseline_wins, races_simulated))
}

/// Borrows an array of the application, which may be null when empty.
unsafe fn borrow<'a, T>(items: *const T, count: usize) -> &'a [T] {
    if count == 0 {
        return &[];
    }
    unsafe { std::slice::from_raw_parts(items, count) }
}

/// Borrows an array of the application, which may be null when empty.
unsafe fn borrow_mut<'a, T>(items: *mut T, count: usize) -> &'a mut [T] {
    if count == 0 {
        return &mut [];
    }
    unsafe { std::slice::from_raw_parts_mut(items, count) }
}

/// Runs every seed of every lobby of `batch` for the tested runner with each loadout, each in the saved race of the
/// loadout's variant for the lobby's round with the lobby's course, conditions, gate order and moods, and stores the
/// scored outcome of each trial and the skill counts of each loadout in `output`. Trial `k` of a loadout is seed `k` of
/// the lobbies laid end to end, so every loadout runs the same seeds. Uses the GPU when available, otherwise CPU
/// threads. Returns 0 on success.
///
/// # Safety
/// `data` must come from `racesim_open`, and every race of `batch` from `racesim_prepare_saved_race`. The arrays of
/// `batch` and `batch.score_rules` must be readable for their counts, and the arrays of `output` writable for theirs.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn racesim_run_loadout_batch(
    data: *const GameData,
    batch: *const LoadoutBatch,
    output: *mut LoadoutBatchOutput,
) -> i32 {
    guarded(1, || {
        let (data, batch, output) = unsafe { (&*data, &*batch, &mut *output) };
        let (rounds, variants) = (batch.round_count, batch.variant_count);
        if batch.races.is_null()
            || batch.runners.is_null()
            || batch.loadouts.is_null()
            || batch.lobbies.is_null()
            || batch.score_rules.is_null()
            || output.outcomes.is_null()
        {
            return Err("a loadout batch lacks its races, runners, loadouts, lobbies, score rules or outcomes".to_string());
        }
        if rounds == 0 || variants == 0 || batch.loadout_count == 0 || batch.lobby_count == 0 {
            return Err(format!(
                "a loadout batch of {rounds} rounds, {variants} variants, {} loadouts and {} lobbies has nothing to run",
                batch.loadout_count, batch.lobby_count
            ));
        }
        let races = unsafe { borrow(batch.races, variants * rounds) };
        let runners = unsafe { borrow(batch.runners, rounds) };
        let loadouts = unsafe { borrow(batch.loadouts, batch.loadout_count) };
        let raw_lobbies = unsafe { borrow(batch.lobbies, batch.lobby_count) };
        let rules = unsafe { &*batch.score_rules };
        let stop = unsafe { batch.stop.as_ref() };
        let trials: usize = raw_lobbies.iter().map(|lobby| lobby.seed_count).sum();
        if trials != output.trial_count {
            return Err(format!("{trials} loadout trials cannot fill {} outcomes", output.trial_count));
        }
        if let Some(lobby) = raw_lobbies.iter().find(|lobby| lobby.round_index as usize >= rounds) {
            return Err(format!("lobby of round {} is past the last of {rounds} rounds", lobby.round_index));
        }
        if let Some(loadout) = loadouts.iter().find(|loadout| loadout.variant as usize >= variants) {
            return Err(format!("loadout of variant {} is past the last of {variants} variants", loadout.variant));
        }
        if let Some(loadout) = loadouts.iter().find(|loadout| !(0..=4).contains(&loadout.running_style)) {
            return Err(format!("loadout running style {} is not 0 to 4", loadout.running_style));
        }
        let mut lobbies = Vec::with_capacity(loadouts.len() * raw_lobbies.len());
        for loadout in loadouts {
            let skills: Option<Vec<_>> = (!loadout.skills.is_null()).then(|| {
                let skills = unsafe { borrow(loadout.skills, loadout.skill_count) };
                skills.iter().map(|skill| SkillInput { skill_id: skill.skill_id, level: skill.level }).collect()
            });
            for lobby in raw_lobbies {
                let round = lobby.round_index as usize;
                let conditions = SkillLobby {
                    course_set_id: lobby.course_set_id,
                    race_instance_id: lobby.race_instance_id,
                    season: lobby.season,
                    weather: lobby.weather,
                    ground_condition: lobby.ground_condition,
                    gate_order: lobby.gate_order,
                    seeds: lobby.seeds,
                    seed_count: lobby.seed_count,
                };
                let base = unsafe { &*races[loadout.variant as usize * rounds + round] };
                let (mut input, gate) = varied_lobby(base, runners[round], &conditions);
                for (horse, &index) in input.horses.iter_mut().zip(&lobby.gate_order) {
                    if lobby.moods[index as usize] != 0 {
                        horse.motivation = lobby.moods[index as usize] as i32;
                    }
                }
                if let Some(skills) = &skills {
                    input.horses[gate].skills = skills.clone();
                }
                if loadout.running_style != 0 {
                    input.horses[gate].running_style = loadout.running_style;
                }
                let seeds = unsafe { borrow(lobby.seeds, lobby.seed_count) }.to_vec();
                lobbies.push(PreparedLobby { input, gate, distance: 0, border_time: 0.0, seeds, active_skills: Vec::new() });
            }
        }
        // Distance and standard time depend on the course alone, so the first loadout's lobbies give them to all
        let (first, rest) = lobbies.split_at_mut(raw_lobbies.len());
        for_each_on_threads(
            first.iter_mut(),
            || (),
            |_, lobby| {
                // SAFETY: `unused_race` ends with this closure, and only primitive values leave it.
                let _scope = unsafe { arena::open_scope() };
                let unused_race = race::init(&lobby.input, data);
                lobby.distance = unused_race.info.race_course_set.distance;
                lobby.border_time = unused_race.info.border_time_scaled;
            },
        )?;
        for (lobby, course) in rest.iter_mut().zip(first.iter().cycle()) {
            lobby.distance = course.distance;
            lobby.border_time = course.border_time;
        }
        let first_trials = raw_lobbies
            .iter()
            .scan(0, |next, lobby| {
                let first = *next;
                *next += lobby.seed_count;
                Some(first)
            })
            .collect();
        let stride = if output.skills.is_null() { 0 } else { output.skill_stride };
        let outcomes = unsafe { borrow_mut(output.outcomes, loadouts.len() * trials) };
        let counts = unsafe { borrow_mut(output.skills, loadouts.len() * stride) };
        let mut sinks = H2HSinks {
            first_trials,
            outcomes: per_loadout(outcomes, loadouts.len(), trials),
            counts: per_loadout(counts, loadouts.len(), stride),
        };
        sinks.clear();
        let sinks = Mutex::new(sinks);

        #[cfg(feature = "gpu")]
        if gpu_trials::available(data) {
            if let Some(races_simulated) = gpu_trials::run_h2h_batch(data, &lobbies, rules, stop, &sinks) {
                output.races_simulated = races_simulated;
                output.used_gpu = 1;
                return Ok(0);
            }
            sinks.lock().unwrap_or_else(|poisoned| poisoned.into_inner()).clear();
        }

        let trials = lobbies.iter().enumerate().flat_map(|(idx, lobby)| (0..lobby.seeds.len()).map(move |seed| (idx, seed)));
        output.races_simulated = run_h2h_trials_on_cpu(data, &lobbies, trials, rules, stop, &sinks)?;
        output.used_gpu = 0;
        Ok(0)
    })
}

/// Splits an output array into `count` runs of `stride` items, one per loadout, all empty when `stride` is 0.
fn per_loadout<T>(items: &mut [T], count: usize, stride: usize) -> Vec<&mut [T]> {
    if stride == 0 {
        return (0..count).map(|_| &mut [][..]).collect();
    }
    items.chunks_mut(stride).collect()
}

/// Runs H2H trials, each a prepared lobby and the index of its seed, on processor threads and stores them in `sinks`.
/// Returns the number of races run, which falls short of the trials when `stop` is set.
pub(crate) fn run_h2h_trials_on_cpu(
    data: &GameData,
    lobbies: &[PreparedLobby],
    trials: impl Iterator<Item = (usize, usize)> + Send,
    rules: &ScoreRules,
    stop: Option<&std::sync::atomic::AtomicU32>,
    sinks: &Mutex<H2HSinks>,
) -> Result<u64, String> {
    let races = std::sync::atomic::AtomicU64::new(0);
    for_each_on_threads(
        trials,
        || (),
        |_, (lobby_idx, seed)| {
            if stop.is_some_and(|flag| flag.load(std::sync::atomic::Ordering::Relaxed) != 0) {
                return;
            }
            let lobby = &lobbies[lobby_idx];
            let gate = lobby.gate;
            let mut input = lobby.input.clone();
            input.random_seed = lobby.seeds[seed];
            // SAFETY: The race ends with this closure, and the input is older than the scope.
            let _scope = unsafe { arena::open_scope() };
            let mut race = started_race(&input, data);
            while !tick::step(&mut race) {}
            tick::finish(&mut race);
            let recorder = &race.recorder;
            let result = &recorder.results[gate];
            let rushed = recorder.spans.iter().filter(|span| span.horse == gate && span.kind == span_kind::RUSHED);
            let record = H2HRecord {
                finish_order: result.finish_order,
                second_gap: recorder.results.iter().find(|r| r.finish_order == 1).map_or(0.0, |r| r.finish_diff_time),
                finish_time_scaled: result.finish_time_scaled,
                rushed_seconds: rushed.map(|span| span.end - span.start).sum(),
                start_delay: result.start_delay_time,
                positioning_bits: race.horses[gate].positioning_bits,
                final_hp: race.horses[gate].hp,
                last_spurt_start: result.last_spurt_start_distance,
            };
            // The same counts as the GPU keeps for each skill of the runner: skill events, and effect spans
            let skills = race.horses[gate].skill_manager.skills.iter().map(|skill| {
                let is_event = |e: &&uma_race_sim::api::Event| {
                    e.kind == event_kind::SKILL && e.params[0] == gate as i32 && e.params[1] == skill.id
                };
                let events = recorder.events.iter().filter(is_event).count() as u32;
                let activated = recorder.skill_spans.iter().any(|span| span.horse == gate && span.skill_id == skill.id);
                (skill.id, events, activated)
            });
            sinks.lock().unwrap_or_else(|poisoned| poisoned.into_inner()).store(lobby_idx, seed, lobby, &record, skills, rules, data);
            races.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        },
    )?;
    Ok(races.into_inner())
}

/// Returns the base race of a lobby and the gate of the runner under test, with positioning tracking enabled.
fn varied_lobby(base: &RaceInput, runner: usize, lobby: &SkillLobby) -> (RaceInput, usize) {
    let order = &lobby.gate_order[..base.horses.len()];
    let mut horses: Vec<_> = order.iter().map(|&index| base.horses[index as usize].clone()).collect();
    for (gate, horse) in horses.iter_mut().enumerate() {
        horse.frame_order = gate as i32 + 1;
    }
    let gate = order
        .iter()
        .position(|&index| index as usize == runner)
        .expect("every lobby holds the runner under test at a gate");
    horses[gate].track_positioning = true;
    let input = RaceInput {
        random_seed: 0,
        course_set_id: lobby.course_set_id,
        ground_condition: lobby.ground_condition,
        weather: lobby.weather,
        season: lobby.season,
        time: base.time,
        race_type: base.race_type,
        horses,
        race_instance_id: lobby.race_instance_id,
    };
    (input, gate)
}

/// A variation of a trial up to the first effects of its skills, from which each skill race continues.
struct SharedRace<'a> {
    /// In race order, none past the first random skill pick of the runner under test, because an observed skill can
    /// take the place of a pick.
    stops: Vec<RaceStop<'a>>,
    /// The skills that continue from a stop, in ascending order.
    skills: Vec<i32>,
    /// For each skill, the race time of the first effect of the skill or of the tier that it replaces.
    first_effects: Vec<f32>,
}

/// One point of a shared race, between two steps.
struct RaceStop<'a> {
    /// The race without any skill under test.
    race: Race<'a>,
    progress: PositioningProgress,
    /// What the runner under test holds at this point in the race that watches the skills.
    watchers: SkillManager,
}

impl<'a> SharedRace<'a> {
    /// Runs the race that watches the skills, which finds their first effects and holds their state at each stop, then
    /// the race without them up to the last stop that any skill can use. Takes the skills and their replaced tiers.
    fn new(input: &'a RaceInput, gate: usize, data: &'a GameData, [skills, tiers]: [&[i32]; 2], rules: &ScoreRules) -> Self {
        let mut watch_input = input.clone();
        let horse = &mut watch_input.horses[gate];
        horse.skills.extend(skills.iter().map(|&skill_id| SkillInput { skill_id, level: 1 }));
        horse.muted_skills = skills.to_vec();
        horse.observed_skills = skills.to_vec();
        let mut watch = started_race(&watch_input, data);
        let mut watchers = Vec::new();
        let mut steps = 0;
        let mut finished = false;
        let mut picked = false;
        while !finished {
            picked |= !watch.horses[gate].skill_manager.reserved_skill_ids.is_empty();
            if steps % STOP_INTERVAL_STEPS == 0 && !picked {
                watchers.push(watch.horses[gate].skill_manager.clone());
            }
            finished = tick::step(&mut watch);
            steps += 1;
        }
        let mut first_effects = vec![f32::INFINITY; skills.len()];
        for span in watch.recorder.skill_spans.iter().filter(|span| span.horse == gate) {
            for (k, first_effect) in first_effects.iter_mut().enumerate() {
                if skills[k] == span.skill_id || tiers[k] == span.skill_id {
                    *first_effect = first_effect.min(span.start);
                }
            }
        }
        let latest = first_effects.iter().copied().fold(0.0, f32::max);
        let mut race = started_race(input, data);
        let mut progress = PositioningProgress::default();
        let mut stops = Vec::with_capacity(watchers.len());
        let mut watchers = watchers.into_iter().peekable();
        while let Some(held) = watchers.next() {
            if !(race.accumulate_time_since_start < latest) {
                break;
            }
            stops.push(RaceStop { race: race.clone(), progress, watchers: held });
            if watchers.peek().is_some() {
                for _ in 0..STOP_INTERVAL_STEPS {
                    step_scored(&mut race, input, gate, rules, &mut progress);
                }
            }
        }
        SharedRace { stops, skills: skills.to_vec(), first_effects }
    }

    /// Returns the last stop before the first effect of a skill, if the skill continues from a stop.
    fn stop_before(&self, skill_id: i32) -> Option<&RaceStop<'a>> {
        let first_effect = self.first_effects[self.skills.binary_search(&skill_id).ok()?];
        self.stops.iter().rev().find(|stop| stop.race.accumulate_time_since_start < first_effect)
    }
}

/// Adds a skill to the runner at `gate` in effect, simulates the race, removes the skill again and returns what it
/// changed. The ids are the skill and the tier that it replaces, or 0. The skill draws from its own generator, so the
/// race is the baseline race up to its first effect and the difference measures that skill alone, which also lets the
/// race continue from a stop before that effect. An upgrade mutes the tier that it replaces, because the game holds only
/// one tier of a skill.
fn run_skill_race(
    input: &mut RaceInput,
    gate: usize,
    data: &GameData,
    [skill_id, replaced_id]: [i32; 2],
    stop: Option<&RaceStop>,
    baseline: &BaselineOutcome,
    rules: &ScoreRules,
) -> (SkillOutcome, bool) {
    let horse = &mut input.horses[gate];
    horse.skills.push(SkillInput { skill_id, level: 1 });
    horse.observed_skills.push(skill_id);
    if replaced_id != 0 {
        horse.muted_skills.push(replaced_id);
    }
    let (score, finish_order, activated) = {
        // SAFETY: The race ends with this block, and the stop and the input are older than the scope.
        let _scope = unsafe { arena::open_scope() };
        let (race, positioning_score) = match stop {
            Some(stop) => {
                let mut race = stop.race.clone();
                race.input = input;
                let watched = skill::find_skill(&stop.watchers, skill_id).expect("a stop holds the skills that continue from it");
                race.horses[gate].skill_manager.adopt_observed_skill(&stop.watchers, watched);
                finish_race(race, input, gate, rules, stop.progress)
            }
            None => finish_race(started_race(input, data), input, gate, rules, PositioningProgress::default()),
        };
        let activated = race.recorder.skill_spans.iter().any(|span| span.horse == gate && span.skill_id == skill_id);
        (positioning_score + race_score(&race, input, gate, rules), race.recorder.results[gate].finish_order, activated)
    };
    let horse = &mut input.horses[gate];
    horse.skills.pop();
    horse.observed_skills.clear();
    horse.muted_skills.clear();
    (
        SkillOutcome {
            win_delta: (finish_order == 0) as i32 - (baseline.finish_order == 0) as i32,
            score_delta: score - baseline.score,
        },
        activated,
    )
}

/// What the score of the runner under test has gathered so far for being ahead going into each phase.
#[derive(Clone, Copy, Default)]
struct PositioningProgress {
    phases_entered: usize,
    score: i32,
}

/// Returns a race between its start and its first step, recording no frames, which a score does not read.
fn started_race<'a>(input: &'a RaceInput, data: &'a GameData) -> Race<'a> {
    let mut race = race::init(input, data);
    race.record_frames = false;
    tick::start(&mut race);
    race
}

/// Runs one step and adds up the positioning score of the runner at `gate`. Returns whether every runner has finished.
fn step_scored(race: &mut Race, input: &RaceInput, gate: usize, rules: &ScoreRules, progress: &mut PositioningProgress) -> bool {
    // The game judges a phase change by the distances before the step
    let ahead = is_ahead_of_same_style(race, input, gate);
    let finished = tick::step(race);
    while progress.phases_entered < rules.positioning.len() && race.horses[gate].phase as usize > progress.phases_entered {
        if ahead {
            progress.score += rules.positioning[progress.phases_entered];
        }
        progress.phases_entered += 1;
    }
    finished
}

/// Runs a race to its finish and returns it with the score of the runner at `gate` for being ahead going into each phase.
fn finish_race<'a>(
    mut race: Race<'a>,
    input: &RaceInput,
    gate: usize,
    rules: &ScoreRules,
    mut progress: PositioningProgress,
) -> (Race<'a>, i32) {
    while !step_scored(&mut race, input, gate, rules, &mut progress) {}
    tick::finish(&mut race);
    (race, progress.score)
}

/// Simulates one race and returns the finished race with the score of the runner at `gate` for being ahead going into
/// each phase.
pub(crate) fn simulate_to_finish<'a>(input: &'a RaceInput, data: &'a GameData, gate: usize, rules: &ScoreRules) -> (Race<'a>, i32) {
    finish_race(started_race(input, data), input, gate, rules, PositioningProgress::default())
}

/// Returns whether the runner at `gate` is ahead of all other runners of its running style.
fn is_ahead_of_same_style(race: &Race, input: &RaceInput, gate: usize) -> bool {
    let (style, distance) = (input.horses[gate].running_style, race.horses[gate].distance);
    let runners = input.horses.iter().zip(&race.horses).enumerate();
    runners.filter(|(other, (entry, _))| *other != gate && entry.running_style == style).all(|(_, (_, h))| h.distance < distance)
}

/// Returns the team trial score before bonuses of the runner at `gate` in a finished race, without the score for being
/// ahead going into each phase. The activations of a muted skill do not score.
pub(crate) fn race_score(race: &Race, input: &RaceInput, gate: usize, rules: &ScoreRules) -> i32 {
    let spans = race.recorder.spans.iter().filter(|span| span.horse == gate && span.kind == span_kind::RUSHED);
    let record = RunnerRecord {
        results: &race.recorder.results,
        gate,
        border_time: race.info.border_time_scaled,
        rushed_seconds: spans.map(|span| span.end - span.start).sum(),
    };
    let events = race.recorder.events.iter().filter(|event| event.kind == event_kind::SKILL && event.params[0] == gate as i32);
    team_trial_score(&record, &input.horses[gate], rules, race.data, events.map(|event| (event.params[1], 1)))
}

/// Returns the raw team trial score earned by a single skill event of `skill_id` at `level`.
pub(crate) fn skill_event_value(skill_id: i32, level: i32, rules: &ScoreRules, data: &GameData) -> i32 {
    match data.skills.get(&skill_id).map_or(0, |skill| skill.rarity) {
        RARITY_NORMAL => rules.normal_skill,
        RARITY_RARE => rules.rare_skill,
        RARITY_EVOLVED => rules.evolved_skill,
        rarity @ RARITY_FIRST_UNIQUE..=RARITY_LAST_UNIQUE => {
            let idx = (rarity - RARITY_FIRST_UNIQUE) as usize;
            let lv = (level - 1).clamp(0, 9) as usize;
            rules.unique_skill[idx][lv]
        }
        _ => 0,
    }
}

/// What a finished race recorded of the runner at `gate` that its team trial score reads.
struct RunnerRecord<'r> {
    results: &'r [HorseResult],
    gate: usize,
    /// The race's standard course time.
    border_time: f32,
    /// The total length of the runner's rushed spans.
    rushed_seconds: f32,
}

/// Returns the team trial score before bonuses of a runner, without the score for being ahead going into each phase.
/// `skill_events` holds skill ids with their number of skill events; the activations of a muted skill do not score.
fn team_trial_score(
    record: &RunnerRecord,
    entry: &HorseInput,
    rules: &ScoreRules,
    data: &GameData,
    skill_events: impl Iterator<Item = (i32, u32)>,
) -> i32 {
    let results = record.results;
    let result = &results[record.gate];
    let mut score = rules.place.get(result.finish_order as usize).copied().unwrap_or(0);
    if result.finish_order == 0 {
        let lengths = results.iter().find(|r| r.finish_order == 1).map_or(0.0, |r| r.finish_diff_time * LENGTHS_PER_SECOND);
        let margin = MARGIN_LENGTH_LIMITS.iter().position(|&limit| lengths < limit).unwrap_or(MARGIN_LENGTH_LIMITS.len());
        score += rules.margin[margin];
    }
    if result.finish_order < rules.long_shot_place && entry.popularity >= rules.long_shot_popularity {
        score += rules.long_shot;
    }
    // The game compares with the standard course time rounded up to a tenth of a second
    let standard_tenths = (record.border_time as f64 * 10.0).ceil();
    let tenths_under = (standard_tenths - result.finish_time_scaled as f64 * 10.0).floor() as i32;
    if tenths_under > 0 {
        score += rules.target_time[tenths_under.min(LAST_TARGET_TIME_BRACKET) as usize];
    }
    if record.rushed_seconds > 0.0 {
        // The first second of a rush does not count
        score += rules.rushed + rules.rushed_per_second * (record.rushed_seconds as i32 - 1).max(0);
    }
    if result.start_delay_time < STRONG_START_DELAY {
        score += rules.strong_start;
    }
    let skill_score = |(skill_id, events): (i32, u32)| -> i32 {
        if entry.muted_skills.contains(&skill_id) {
            return 0;
        }
        let level = entry.skills.iter().find(|skill| skill.skill_id == skill_id).map_or(1, |skill| skill.level);
        skill_event_value(skill_id, level, rules, data) * events as i32
    };
    score + skill_events.map(skill_score).sum::<i32>()
}

/// Applies `work` to each item on all processor threads but one, each thread with its own state from `state`.
fn for_each_on_threads<T: Send, S>(
    items: impl Iterator<Item = T> + Send,
    state: impl Fn() -> S + Sync,
    work: impl Fn(&mut S, T) + Sync,
) -> Result<(), String> {
    let queue = Mutex::new(items);
    let threads = thread::available_parallelism().map_or(1, NonZero::get).saturating_sub(1).max(1);
    thread::scope(|scope| {
        let workers: Vec<_> = (0..threads)
            .map(|_| {
                scope.spawn(|| {
                    let _arena = ThreadArena::attach();
                    let mut thread_state = state();
                    loop {
                        let next = queue.lock().unwrap_or_else(|poisoned| poisoned.into_inner()).next();
                        let Some(item) = next else { break };
                        work(&mut thread_state, item);
                    }
                })
            })
            .collect();
        for worker in workers {
            worker.join().map_err(panic_text)?;
        }
        Ok(())
    })
}

/// Simulates one race, stores the outcome of each runner in gate order and adds its skill spans to `spans`.
fn run_race(
    input: &RaceInput,
    data: &GameData,
    race_index: i32,
    outcomes: &mut [RunnerOutcome],
    spans: &mut Vec<SkillSpan>,
) {
    outcomes.fill(RunnerOutcome::default());
    // SAFETY: The race ends with this function, and the spans are stored outside the scope.
    let _scope = unsafe { arena::open_scope() };
    let mut race = race::init(input, data);
    tick::start(&mut race);
    loop {
        let all_finished = tick::step(&mut race);
        observe_step(&race, outcomes);
        if all_finished {
            break;
        }
    }
    tick::finish(&mut race);
    store_result(&race, outcomes);
    store_mode_times(&race, outcomes);
    store_finish_gaps(&race, outcomes);
    arena::outside(|| store_skill_spans(&race, race_index, spans));
}

/// Adds the step to the values that the race result does not hold. A runner counts from the opening of its gate
/// until the step in which it finishes.
fn observe_step(race: &Race, outcomes: &mut [RunnerOutcome]) {
    let goal = race.info.race_course_set.distance as f32;
    let time = race.accumulate_time_since_start;
    for (runner, (h, outcome)) in race.horses.iter().zip(outcomes).enumerate() {
        if h.is_finished || h.delay_time > 0.0 {
            continue;
        }
        // The speed covers the part of the step after the gate opens. The move falls short of it only through the
        // limit of the world transform.
        let planned_move = h.last_speed * (time - h.delay_time_saved).min(DT);
        outcome.world_transform_loss += planned_move - (h.distance - h.prev_distance);
        if h.ai.is_down_slope_accel_mode {
            if h.phase >= Phase::End {
                outcome.downhill_time_late += DT;
            } else {
                outcome.downhill_time_early += DT;
            }
        }
        if h.hp > 0.0 {
            continue;
        }
        if outcome.hp_out_distance == 0.0 && goal - h.distance > HP_OUT_GOAL_MARGIN {
            outcome.hp_out_distance = goal - h.distance;
        }
        let guts = stats::guts(h);
        let per_second = hp::calc_dec_hp_per_sec(
            race,
            runner,
            race.info.base_speed,
            h.ground_modifier_param.multi_hp_sub,
            h.phase,
            guts,
            h.last_self_speed,
        );
        outcome.hp_shortfall += per_second * DT;
    }
}

/// Stores the values that the end state of the race holds.
fn store_result(race: &Race, outcomes: &mut [RunnerOutcome]) {
    let late_race = race.info.phase_distances.phase_end_start_distance;
    let results = race.horses.iter().zip(&race.recorder.results);
    for ((h, result), outcome) in results.zip(outcomes) {
        outcome.finish_order = result.finish_order;
        outcome.finish_time = result.finish_time_raw;
        outcome.start_delay = result.start_delay_time;
        outcome.late_start = (result.start_delay_time > DT) as i32;
        let spurt_start = result.last_spurt_start_distance;
        outcome.spurt_delay = if spurt_start < 0.0 { -1.0 } else { (spurt_start - late_race).max(0.0) };
        outcome.spurt_speed = h.ai.last_spurt_target_speed;
        outcome.start_hp = h.max_hp;
        outcome.final_hp = h.hp;
    }
}

/// Adds up the time that each runner spent in the modes that the race records as spans.
fn store_mode_times(race: &Race, outcomes: &mut [RunnerOutcome]) {
    for span in &race.recorder.spans {
        let outcome = &mut outcomes[span.horse];
        let length = span.end - span.start;
        match span.kind {
            span_kind::DUEL => outcome.duel_time += length,
            span_kind::SPEED_UP | span_kind::OVERTAKE | span_kind::PACE_UP | span_kind::PACE_UP_EX => {
                outcome.pace_up_time += length;
            }
            span_kind::PACE_DOWN => outcome.pace_down_time += length,
            _ => {}
        }
    }
}

/// Stores how far short of the goal each runner was when the previous finisher finished.
fn store_finish_gaps(race: &Race, outcomes: &mut [RunnerOutcome]) {
    let goal = race.info.race_course_set.distance as f32;
    let results = &race.recorder.results;
    let mut finishers: Vec<usize> = (0..results.len()).collect();
    finishers.sort_unstable_by_key(|&runner| results[runner].finish_order);
    for pair in finishers.windows(2) {
        let distance = distance_at(&race.recorder.frames, pair[1], results[pair[0]].finish_time_raw);
        outcomes[pair[1]].finish_gap = (goal - distance).max(0.0);
    }
}

/// Adds the skill spans of the race, placed on the course. A skill still active at the end of the race ends at the
/// goal.
fn store_skill_spans(race: &Race, race_index: i32, spans: &mut Vec<SkillSpan>) {
    let goal = race.info.race_course_set.distance as f32;
    let frames = &race.recorder.frames;
    spans.extend(race.recorder.skill_spans.iter().map(|span| SkillSpan {
        race: race_index,
        runner: span.horse as i32,
        skill_id: span.skill_id,
        passive: span.infinite as i32,
        start_distance: distance_at(frames, span.horse, span.start).min(goal),
        end_distance: span.end.map_or(goal, |end| distance_at(frames, span.horse, end).min(goal)),
    }));
}

/// Returns the distance of a runner at a time, interpolated between the recorded frames around that time.
fn distance_at(frames: &[Frame], runner: usize, time: f32) -> f32 {
    let next = frames.partition_point(|frame| frame.time < time);
    if next == 0 || next == frames.len() {
        return frames[next.min(frames.len() - 1)].horses[runner].distance;
    }
    let (before, after) = (&frames[next - 1], &frames[next]);
    let share = (time - before.time) / (after.time - before.time);
    let (from, to) = (before.horses[runner].distance, after.horses[runner].distance);
    from + (to - from) * share
}
