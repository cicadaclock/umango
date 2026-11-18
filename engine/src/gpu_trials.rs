//! Skill trials on the GPU (the fork's `gpu` feature): every race of a batch of trials in one call, each scored from
//! what the GPU reports of it. The GPU has no race stops, so each skill race runs from the start.

use std::sync::{Mutex, OnceLock};

use uma_race_sim::api::{RaceInput, SkillInput};
use uma_race_sim::data::GameData;
use uma_race_sim::gpu::simulate::RaceOutcome;
use uma_race_sim::gpu::{Gpu, GpuSim};
use uma_race_sim::sim::race;

use crate::{
    BaselineOutcome, FIRED_REPLACED_TIER, FIRED_SKILL, RunnerRecord, ScoreRules, SkillOutcome, SkillTrial, team_trial_score,
    trial_parts, varied_race,
};

/// Environment variable that moves the trials to the GPU when it is `gpu`. The CPU is the default: with its race
/// stops it finishes a survey sooner, because every skill race of a survey is its own lobby on the GPU.
const DEVICE_VARIABLE: &str = "RACESIM_DEVICE";

/// The GPU and its kernels, built on first use for the game data of the process. None: no usable GPU.
static SIMULATOR: OnceLock<Option<Mutex<Simulator>>> = OnceLock::new();

/// A [`GpuSim`] that one thread at a time may use.
struct Simulator(GpuSim<'static>);

// SAFETY: a `Gpu` and its buffers may be used from any thread (its queue and pools are locked), and the mutex around
// the simulator lets only one thread use it at a time.
unsafe impl Send for Simulator {}

/// Returns the GPU simulator, building it on first use, or None when trials run on the CPU.
fn simulator(data: &'static GameData) -> Option<&'static Mutex<Simulator>> {
    SIMULATOR
        .get_or_init(|| {
            if !std::env::var(DEVICE_VARIABLE).is_ok_and(|v| v.eq_ignore_ascii_case("gpu")) {
                return None;
            }
            let gpu: &'static Gpu = Box::leak(Box::new(Gpu::new().ok()?));
            GpuSim::new(gpu, data).ok().map(|sim| Mutex::new(Simulator(sim)))
        })
        .as_ref()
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

/// `racesim_watch_skills` for every trial at once: one race per variation with every skill watching.
pub fn watch_skills(data: &'static GameData, base: &RaceInput, trials: &[&SkillTrial]) -> Result<(), String> {
    let sim = simulator(data).ok_or("no GPU")?.lock().map_err(|_| "the GPU simulator failed earlier")?;
    let mut inputs = Vec::new();
    let mut places = Vec::new();
    for (t, trial) in trials.iter().enumerate() {
        let parts = unsafe { trial_parts(trial) };
        for (v, variation) in parts.variations.iter().enumerate() {
            let (mut input, gate) = varied_race(base, trial, variation);
            let horse = &mut input.horses[gate];
            horse.skills.extend(parts.skills.iter().map(|&skill_id| SkillInput { skill_id, level: 1 }));
            horse.muted_skills = parts.skills.to_vec();
            horse.observed_skills = parts.skills.to_vec();
            inputs.push(tracked(input, gate));
            places.push((t, v, gate));
        }
    }
    let borders: Vec<f32> = trials.iter().map(|trial| border_time(&varied_race(base, trial, &unsafe { trial_parts(trial) }.variations[0]).0, data)).collect();
    let (outcomes, _) = sim.0.outcomes_with_report(&inputs)?;
    for ((outcome, input), &(t, v, gate)) in outcomes.iter().zip(&inputs).zip(&places) {
        let parts = unsafe { trial_parts(trials[t]) };
        let rules = unsafe { &*trials[t].score_rules };
        let row = unsafe { std::slice::from_raw_parts_mut(trials[t].activations.add(v * parts.skills.len()), parts.skills.len()) };
        let fired = |id: i32| outcome.horses[gate].skills.iter().any(|c| c.skill_id == id && c.spans > 0);
        for (k, flag) in row.iter_mut().enumerate() {
            *flag = if fired(parts.skills[k]) { FIRED_SKILL } else { 0 } | if parts.replaced[k] != 0 && fired(parts.replaced[k]) { FIRED_REPLACED_TIER } else { 0 };
        }
        let baseline = unsafe { &mut *trials[t].baselines.add(v) };
        *baseline = BaselineOutcome {
            score: outcome_score(outcome, input, gate, rules, borders[t], data),
            finish_order: outcome.results[gate].finish_order,
        };
    }
    Ok(())
}

/// `racesim_run_skill_trial` for every trial at once: each skill race of a variation where the skill or the tier it
/// replaces activated, run from the start.
pub fn run_skill_trials(data: &'static GameData, base: &RaceInput, trials: &[&SkillTrial], outcomes: &mut [&mut [SkillOutcome]]) -> Result<(), String> {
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
