//! Skill trials on the GPU (the fork's `gpu` feature): every race of a batch of trials in one call, each scored from
//! what the GPU reports of it. The GPU has no race stops, so each skill race runs from the start.

use std::panic::{AssertUnwindSafe, catch_unwind};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Mutex, OnceLock};

use uma_race_sim::api::{RaceInput, SkillInput};
use uma_race_sim::data::GameData;
use uma_race_sim::gpu::simulate::RaceOutcome;
use uma_race_sim::gpu::{Gpu, GpuSim};
use uma_race_sim::sim::race;

use crate::{RunnerRecord, ScoreRules, SkillOutcome, SkillTrial, panic_text, team_trial_score, trial_parts, varied_race};

/// Environment variable that keeps the skill races on the CPU when it is `cpu`.
const DEVICE_VARIABLE: &str = "RACESIM_DEVICE";

/// `VK_PHYSICAL_DEVICE_TYPE_CPU`: a Vulkan driver that executes shaders on the processor, without a GPU.
const SOFTWARE_DEVICE_TYPE: i32 = 4;

/// The GPU and its kernels, built on first use for the game data of the process. None: no usable GPU.
static SIMULATOR: OnceLock<Option<Mutex<Simulator>>> = OnceLock::new();

/// Set when a GPU call fails. The skill races of the process then run on the CPU.
static GPU_FAILED: AtomicBool = AtomicBool::new(false);

/// A [`GpuSim`] that one thread at a time may use.
struct Simulator(GpuSim<'static>);

// SAFETY: a `Gpu` and its buffers may be used from any thread (its queue and pools are locked), and the mutex around
// the simulator lets only one thread use it at a time.
unsafe impl Send for Simulator {}

/// Runs a GPU operation. A failure or panic is reported on standard error and returns None.
fn attempt<T>(operation: impl FnOnce() -> Result<T, String>) -> Option<T> {
    let failure = match catch_unwind(AssertUnwindSafe(operation)) {
        Ok(Ok(value)) => return Some(value),
        Ok(Err(text)) => text,
        Err(panic) => panic_text(panic),
    };
    eprintln!("skill trials continue on the CPU: {failure}");
    None
}

/// Opens the GPU and builds its kernels. Fails when the machine has no Vulkan device with the required compute
/// features, or when its only device is a software driver.
fn open_simulator(data: &'static GameData) -> Result<Mutex<Simulator>, String> {
    let gpu = Gpu::new()?;
    if gpu.info.device_type.as_raw() == SOFTWARE_DEVICE_TYPE {
        return Err(format!("{} is a software driver", gpu.info.name));
    }
    let gpu: &'static Gpu = Box::leak(Box::new(gpu));
    Ok(Mutex::new(Simulator(GpuSim::new(gpu, data)?)))
}

/// Returns the GPU simulator, building it on first use, or None when trials run on the CPU.
fn simulator(data: &'static GameData) -> Option<&'static Mutex<Simulator>> {
    SIMULATOR
        .get_or_init(|| {
            if std::env::var(DEVICE_VARIABLE).is_ok_and(|v| v.eq_ignore_ascii_case("cpu")) {
                return None;
            }
            attempt(|| open_simulator(data))
        })
        .as_ref()
        .filter(|_| !GPU_FAILED.load(Ordering::Relaxed))
}

/// Whether the trials of this process run on the GPU.
pub fn available(data: &'static GameData) -> bool {
    simulator(data).is_some()
}

/// A race with its skills under test on the runner at `gate`, which the score follows.
fn tracked(mut input: RaceInput, gate: usize) -> RaceInput {
    input.horses[gate].track_positioning = true;
    input
}

/// The race's standard course time, which only the course decides.
fn border_time(input: &RaceInput, data: &GameData) -> f32 {
    race::init(input, data).info.border_time_scaled
}

/// The team trial score of the runner at `gate` from what the GPU reported of its race, positioning included.
fn outcome_score(outcome: &RaceOutcome, input: &RaceInput, gate: usize, rules: &ScoreRules, border_time: f32, data: &GameData) -> i32 {
    let horse = &outcome.horses[gate];
    let record = RunnerRecord { results: &outcome.results, gate, border_time, rushed_seconds: horse.rushed_seconds };
    let events = horse.skills.iter().map(|c| (c.skill_id, c.events));
    let positioning = rules.positioning.iter().enumerate().filter(|&(k, _)| horse.positioning_bits >> k & 1 != 0).map(|(_, &v)| v);
    team_trial_score(&record, &input.horses[gate], rules, data, events) + positioning.sum::<i32>()
}

/// Runs every trial on the GPU and returns true. On a failure it returns false, the outcomes are not complete, and the
/// caller must run the trials on the CPU.
pub fn run_skill_trials(data: &'static GameData, base: &RaceInput, trials: &[&SkillTrial], outcomes: &mut [&mut [SkillOutcome]]) -> bool {
    let finished = attempt(|| run_on_gpu(data, base, trials, outcomes)).is_some();
    GPU_FAILED.fetch_or(!finished, Ordering::Relaxed);
    finished
}

/// `racesim_run_skill_trial` for every trial at once: each skill race of a variation where the skill or the tier it
/// replaces activated, run from the start.
fn run_on_gpu(data: &'static GameData, base: &RaceInput, trials: &[&SkillTrial], outcomes: &mut [&mut [SkillOutcome]]) -> Result<(), String> {
    let sim = simulator(data).ok_or("no GPU")?.lock().map_err(|_| "the GPU simulator failed earlier")?;
    let mut inputs = Vec::new();
    let mut places = Vec::new();
    for (t, trial) in trials.iter().enumerate() {
        let parts = unsafe { trial_parts(trial) };
        let variation_count = parts.variations.len();
        outcomes[t].fill(SkillOutcome::default());
        // Variation by variation: the races of a variation differ only in the skill under test, which the GPU keeps in
        // the lane's state (a live skill), so neighbouring lanes share one skill program.
        let races: Vec<_> = parts.variations.iter().map(|variation| varied_race(base, trial, variation)).collect();
        for (v, (race, gate)) in races.iter().enumerate() {
            for k in 0..parts.skills.len() {
                if parts.activations[v * parts.skills.len() + k] == 0 {
                    continue;
                }
                let mut input = race.clone();
                let horse = &mut input.horses[*gate];
                horse.skills.push(SkillInput { skill_id: parts.skills[k], level: 1 });
                horse.observed_skills.push(parts.skills[k]);
                horse.muted_skills.push(parts.replaced[k]);
                inputs.push(tracked(input, *gate));
                places.push((t, k * variation_count + v, v, *gate));
            }
        }
    }
    let borders: Vec<f32> = trials.iter().map(|trial| border_time(&varied_race(base, trial, &unsafe { trial_parts(trial) }.variations[0]).0, data)).collect();
    let (results, _) = sim.0.outcomes_with_report(&inputs)?;
    for ((outcome, input), &(t, position, v, gate)) in results.iter().zip(&inputs).zip(&places) {
        let parts = unsafe { trial_parts(trials[t]) };
        let rules = unsafe { &*trials[t].score_rules };
        let baseline = &parts.baselines[v];
        let finish_order = outcome.results[gate].finish_order;
        outcomes[t][position] = SkillOutcome {
            win_delta: (finish_order == 0) as i32 - (baseline.finish_order == 0) as i32,
            score_delta: outcome_score(outcome, input, gate, rules, borders[t], data) - baseline.score,
        };
    }
    Ok(())
}
