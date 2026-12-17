//! Skill trials on the GPU V2 backend (`uma-race-simulator` `gpu-v2`):
//!
//! Each base lobby (course, conditions, gate order) and each active `(lobby, skill)` pair runs as one
//! `LobbyTemplate` across all of its Wave32-aligned seeds via GPU-side initialization (`GpuInitializer`) and the
//! fused Wave32 step kernels (`Runner`, `UMA_LIVE_SLOTS = false`). Templates for batch `b + 1` build on CPU threads
//! while the GPU steps batch `b`, device buffers are reused across batches, and team trial scores are computed
//! directly from the minimal readback planes with zero per-race allocations.

use std::panic::{AssertUnwindSafe, catch_unwind};
use std::sync::atomic::{AtomicBool, AtomicU32, Ordering};
use std::sync::{Mutex, OnceLock};
use std::thread;
use std::time::{Duration, Instant};

use uma_race_sim::api::{RaceInput, SkillInput};
use uma_race_sim::arena::{self, ThreadArena};
use uma_race_sim::data::GameData;
use uma_race_sim::gpu::init::{GpuInitializer, LobbyTemplate};
use uma_race_sim::gpu::run::{self, Lanes, Runner, Shared};
use uma_race_sim::gpu::{Buffer, Gpu, layout, needs_cpu, pack};

use crate::{
    BaselineOutcome, LAST_TARGET_TIME_BRACKET, LENGTHS_PER_SECOND, MARGIN_LENGTH_LIMITS, PreparedLobby,
    STRONG_START_DELAY, ScoreRules, SkillTally, panic_text, simulate_to_finish, skill_event_value,
    race_score,
};

/// Environment variable that keeps the skill races on the CPU when it is `cpu`.
const DEVICE_VARIABLE: &str = "RACESIM_DEVICE";

/// `VK_PHYSICAL_DEVICE_TYPE_CPU`: a Vulkan driver that executes shaders on the processor, without a GPU.
const SOFTWARE_DEVICE_TYPE: i32 = 4;

/// Subgroup width of the GPU V2 step kernels (`preferred_wave = 32`).
const WAVE_WIDTH: usize = 32;

/// Step limit matching `uma_race_sim::gpu::simulate::MAX_STEPS`.
const MAX_STEPS: u32 = 18_000;

/// Submission pacing budget so Windows TDR (2 s) never resets the GPU.
const SUBMIT_BUDGET: Duration = Duration::from_millis(250);

/// The GPU, its V2 kernels and era parameters, built on first use. None: no usable GPU.
static SIMULATOR: OnceLock<Option<Mutex<Simulator>>> = OnceLock::new();

/// Set when a GPU call fails. Remaining calls in the process then run on the CPU.
static GPU_FAILED: AtomicBool = AtomicBool::new(false);

/// A V2 GPU runner and initializer that one thread at a time may use.
struct Simulator {
    gpu: &'static Gpu,
    runner: Runner<'static>,
    initializer: GpuInitializer<'static>,
    params: Buffer<'static>,
    threads: usize,
}

// SAFETY: `Gpu`, `Runner`, `GpuInitializer`, and `Buffer` are thread-safe when externally synchronized by the mutex.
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

/// Opens the GPU and builds its V2 kernels (`UMA_LIVE_SLOTS = false`, Wave32) and GPU initializer.
fn open_simulator(data: &'static GameData) -> Result<Mutex<Simulator>, String> {
    let gpu = Gpu::new()?;
    if gpu.info.device_type.as_raw() == SOFTWARE_DEVICE_TYPE {
        return Err(format!("{} is a software driver", gpu.info.name));
    }
    let gpu: &'static Gpu = Box::leak(Box::new(gpu));
    let runner = Runner::new(gpu)?;
    let initializer = GpuInitializer::new(gpu)?;
    let params = gpu.upload(&pack::pack_params(&data.param).words)?;
    let threads = thread::available_parallelism().map_or(4, |n| n.get());
    Ok(Mutex::new(Simulator { gpu, runner, initializer, params, threads }))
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

/// Whether an error indicates device or host memory exhaustion.
fn out_of_memory(e: &str) -> bool {
    e.contains("OUT_OF_DEVICE_MEMORY")
        || e.contains("OUT_OF_HOST_MEMORY")
        || e.contains("no suitable memory type")
        || e.contains("past the device's limit")
}

/// One Wave32-aligned job: all seeds of one baseline lobby or one `(lobby, skill)` pair.
#[derive(Clone, Copy)]
struct Job {
    lobby_idx: usize,
    /// `None` for the baseline lobby, `Some(k)` for candidate skill `k`.
    skill_idx: Option<usize>,
    distance: i32,
}

/// Minimal planes read back from one GPU batch to score the runner under test.
struct BatchPlanes {
    fault: Vec<u32>,
    done: Vec<u32>,
    finish_order: Vec<u32>,
    finish_time_scaled: Vec<u32>,
    finish_diff: Vec<u32>,
    start_delay: Vec<u32>,
    rushed_seconds: Vec<u32>,
    positioning_bits: Vec<u32>,
    counters: Vec<u32>,
}

/// Precomputed per-template metadata needed to score a job's lanes with zero heap lookups.
struct TemplateScoring {
    /// Leading counter word offset where the runner at `gate`'s skills start.
    skill_word_start: usize,
    /// Score value per skill event for each skill of the runner at `gate` (0 for muted skills).
    skill_values: Vec<i32>,
    /// Index in `horse_meta[gate].skill_ids` of the added candidate skill, if any.
    added_skill_pos: Option<usize>,
}

/// Returns true when the caller requested cancellation.
#[inline]
fn is_stopped(stop: Option<&AtomicU32>) -> bool {
    stop.is_some_and(|flag| flag.load(Ordering::Relaxed) != 0)
}

/// Runs a batch of lobbies and all their active candidate skills on the GPU V2 backend.
/// Returns `Some((baseline_score, baseline_wins, races_simulated))` on success, or `None` on failure
/// (in which case the caller falls back to CPU).
pub fn run_skill_batch(
    data: &'static GameData,
    lobbies: &[PreparedLobby],
    skills: &[i32],
    replaced: &[i32],
    rules: &ScoreRules,
    stop: Option<&AtomicU32>,
    tallies: &mut [SkillTally],
) -> Option<(i64, i64, u64)> {
    if lobbies.iter().any(|l| needs_cpu(data, &l.input)) {
        return None;
    }
    let result = attempt(|| run_on_gpu(data, lobbies, skills, replaced, rules, stop, tallies));
    if result.is_none() {
        GPU_FAILED.store(true, Ordering::Relaxed);
    }
    result
}

/// Executes baselines and active skill jobs on GPU V2.
fn run_on_gpu(
    data: &'static GameData,
    lobbies: &[PreparedLobby],
    skills: &[i32],
    replaced: &[i32],
    rules: &ScoreRules,
    stop: Option<&AtomicU32>,
    tallies: &mut [SkillTally],
) -> Result<(i64, i64, u64), String> {
    let sim = simulator(data).ok_or("no GPU")?.lock().map_err(|_| "the GPU simulator failed earlier")?;
    let do_prof = std::env::var_os("UMA_GPU_PROFILE").is_some();
    let t_total = Instant::now();

    tallies.fill(SkillTally::default());
    if lobbies.is_empty() {
        return Ok((0, 0, 0));
    }

    let runner_count = lobbies[0].input.horses.len();
    let shared = Shared::default();
    let mut prev: Option<Lanes<'static>> = None;

    // Phase 1: Baseline jobs (sorted by distance ascending).
    let mut baseline_jobs: Vec<Job> = lobbies
        .iter()
        .enumerate()
        .map(|(lobby_idx, l)| Job { lobby_idx, skill_idx: None, distance: l.distance })
        .collect();
    baseline_jobs.sort_by_key(|j| (j.distance, j.lobby_idx));

    let mut baselines: Vec<Vec<BaselineOutcome>> =
        lobbies.iter().map(|l| vec![BaselineOutcome::default(); l.seeds.len()]).collect();
    let mut baseline_score: i64 = 0;
    let mut baseline_wins: i64 = 0;
    let mut races_simulated: u64 = 0;

    // Size batches conservatively using the largest skill_words among baselines + a few skill jobs.
    let max_skill_bytes = run::skill_state_bytes(sim.gpu, true);
    let mut skill_jobs: Vec<Job> = Vec::new();
    for (lobby_idx, lobby) in lobbies.iter().enumerate() {
        for &skill_idx in &lobby.active_skills {
            skill_jobs.push(Job { lobby_idx, skill_idx: Some(skill_idx), distance: lobby.distance });
        }
    }
    skill_jobs.sort_by_key(|j| (j.distance, j.lobby_idx, j.skill_idx.unwrap_or(0)));

    let est_skill_words = estimate_skill_words(data, lobbies, &baseline_jobs, &skill_jobs, skills, replaced, &shared, sim.threads);
    let max_batch_lanes = run::batch_lanes(sim.gpu, est_skill_words, max_skill_bytes);

    let mut total_tpl = Duration::ZERO;
    let mut total_init = Duration::ZERO;
    let mut total_steps = Duration::ZERO;
    let mut total_read = Duration::ZERO;
    let mut total_flagged = 0usize;

    // Run baseline jobs first so every lobby's baselines are available for all skill batches.
    let base_chunks = chunk_jobs(&baseline_jobs, lobbies, max_batch_lanes);
    for chunk in &base_chunks {
        if is_stopped(stop) {
            return Ok((baseline_score, baseline_wins, races_simulated));
        }
        let t0 = Instant::now();
        let templates = build_templates(data, lobbies, chunk, skills, replaced, &shared, sim.threads);
        total_tpl += t0.elapsed();
        let (sub_init, sub_steps, sub_read, flagged) = execute_chunk(
            &sim,
            chunk,
            &templates,
            lobbies,
            skills,
            replaced,
            runner_count,
            max_skill_bytes,
            rules,
            data,
            stop,
            &mut prev,
            &mut baselines,
            &mut baseline_score,
            &mut baseline_wins,
            tallies,
        )?;
        total_init += sub_init;
        total_steps += sub_steps;
        total_read += sub_read;
        if is_stopped(stop) {
            return Ok((baseline_score, baseline_wins, races_simulated));
        }
        total_flagged += flagged.len();
        finish_flagged_on_cpu(
            data,
            lobbies,
            skills,
            replaced,
            rules,
            &flagged,
            &mut baselines,
            &mut baseline_score,
            &mut baseline_wins,
            tallies,
            sim.threads,
        );
    }
    for j in &baseline_jobs {
        races_simulated += lobbies[j.lobby_idx].seeds.len() as u64;
    }

    // Phase 2: All active skill jobs, pipelining CPU template building of chunk b + 1 with GPU execution of chunk b.
    let skill_chunks = chunk_jobs(&skill_jobs, lobbies, max_batch_lanes);
    if !skill_chunks.is_empty() && !is_stopped(stop) {
        let build_threads = sim.threads.saturating_sub(1).max(1);
        let t0 = Instant::now();
        let mut current_templates = build_templates(data, lobbies, &skill_chunks[0], skills, replaced, &shared, sim.threads);
        total_tpl += t0.elapsed();

        for b in 0..skill_chunks.len() {
            if is_stopped(stop) {
                return Ok((baseline_score, baseline_wins, races_simulated));
            }
            let chunk = &skill_chunks[b];
            let templates = std::mem::take(&mut current_templates);
            let next_chunk = skill_chunks.get(b + 1);

            let (exec_res, next_built) = thread::scope(|sc| {
                let pending = next_chunk.map(|nc| {
                    let shared_ref = &shared;
                    sc.spawn(move || {
                        let t = Instant::now();
                        let tpls = build_templates(data, lobbies, nc, skills, replaced, shared_ref, build_threads);
                        (tpls, t.elapsed())
                    })
                });
                let exec = execute_chunk(
                    &sim,
                    chunk,
                    &templates,
                    lobbies,
                    skills,
                    replaced,
                    runner_count,
                    max_skill_bytes,
                    rules,
                    data,
                    stop,
                    &mut prev,
                    &mut baselines,
                    &mut baseline_score,
                    &mut baseline_wins,
                    tallies,
                );
                let built = pending.map(|h| h.join().expect("template builder panicked"));
                (exec, built)
            });

            let (sub_init, sub_steps, sub_read, flagged) = exec_res?;
            total_init += sub_init;
            total_steps += sub_steps;
            total_read += sub_read;
            if is_stopped(stop) {
                return Ok((baseline_score, baseline_wins, races_simulated));
            }
            total_flagged += flagged.len();
            if !flagged.is_empty() {
                finish_flagged_on_cpu(
                    data,
                    lobbies,
                    skills,
                    replaced,
                    rules,
                    &flagged,
                    &mut baselines,
                    &mut baseline_score,
                    &mut baseline_wins,
                    tallies,
                    sim.threads,
                );
            }
            if let Some((tpls, dt)) = next_built {
                total_tpl += dt;
                current_templates = tpls;
            }
        }
    }
    for j in &skill_jobs {
        races_simulated += lobbies[j.lobby_idx].seeds.len() as u64;
    }

    if do_prof {
        let wall = t_total.elapsed().as_secs_f64();
        let rate = races_simulated as f64 / wall.max(1e-9);
        eprintln!(
            "[gpu-v2-trials] {} races ({} baselines + {} skill templates, {} skill chunks, {} flagged) in {:.2}s ({:.0} races/s) | tpl={:.2}s init={:.2}s steps={:.2}s read={:.2}s",
            races_simulated,
            baseline_jobs.len(),
            skill_jobs.len(),
            skill_chunks.len(),
            total_flagged,
            wall,
            rate,
            total_tpl.as_secs_f64(),
            total_init.as_secs_f64(),
            total_steps.as_secs_f64(),
            total_read.as_secs_f64(),
        );
    }

    Ok((baseline_score, baseline_wins, races_simulated))
}

/// Returns the padded Wave32-aligned lane stride for a lobby.
fn lobby_stride(lobby: &PreparedLobby) -> usize {
    lobby.seeds.len().max(1).next_multiple_of(WAVE_WIDTH)
}

/// Samples up to 16 jobs to estimate per-lane skill state words with headroom.
fn estimate_skill_words(
    data: &GameData,
    lobbies: &[PreparedLobby],
    baseline_jobs: &[Job],
    skill_jobs: &[Job],
    skills: &[i32],
    replaced: &[i32],
    shared: &Shared,
    threads: usize,
) -> usize {
    let mut sample: Vec<Job> = Vec::new();
    if let Some(&b) = baseline_jobs.first() {
        sample.push(b);
    }
    if !skill_jobs.is_empty() {
        let step = skill_jobs.len().div_ceil(15);
        for j in skill_jobs.iter().step_by(step) {
            sample.push(*j);
        }
    }
    let tpls = build_templates(data, lobbies, &sample, skills, replaced, shared, threads);
    let max_sw = tpls.iter().flatten().map(|t| t.skill_state.len()).max().unwrap_or(1);
    max_sw + max_sw / 4
}

/// Groups jobs into batches whose padded lane count stays within `max_lanes`.
fn chunk_jobs(jobs: &[Job], lobbies: &[PreparedLobby], max_lanes: usize) -> Vec<Vec<Job>> {
    let mut chunks = Vec::new();
    let mut cur = Vec::new();
    let mut lanes = 0usize;
    for &job in jobs {
        let need = lobby_stride(&lobbies[job.lobby_idx]);
        if !cur.is_empty() && lanes + need > max_lanes {
            chunks.push(std::mem::take(&mut cur));
            lanes = 0;
        }
        cur.push(job);
        lanes += need;
    }
    if !cur.is_empty() {
        chunks.push(cur);
    }
    chunks
}

/// Constructs a `RaceInput` for `job` (either the baseline lobby or with one candidate skill added).
fn job_race_input(lobbies: &[PreparedLobby], job: Job, skills: &[i32], replaced: &[i32]) -> RaceInput {
    let lobby = &lobbies[job.lobby_idx];
    let mut input = lobby.input.clone();
    if let Some(k) = job.skill_idx {
        let horse = &mut input.horses[lobby.gate];
        horse.skills.push(SkillInput { skill_id: skills[k], level: 1 });
        horse.observed_skills.push(skills[k]);
        if replaced[k] != 0 {
            horse.muted_skills.push(replaced[k]);
        }
    }
    input
}

/// Builds `LobbyTemplate`s for `jobs` in parallel on `threads` CPU workers.
fn build_templates(
    data: &GameData,
    lobbies: &[PreparedLobby],
    jobs: &[Job],
    skills: &[i32],
    replaced: &[i32],
    shared: &Shared,
    threads: usize,
) -> Vec<Option<LobbyTemplate>> {
    if jobs.is_empty() {
        return Vec::new();
    }
    let chunk = jobs.len().div_ceil(threads.max(1));
    thread::scope(|sc| {
        let handles: Vec<_> = jobs
            .chunks(chunk)
            .map(|c| {
                sc.spawn(move || {
                    let _arena = ThreadArena::attach();
                    c.iter()
                        .map(|&job| {
                            arena::outside(|| {
                                let input = job_race_input(lobbies, job, skills, replaced);
                                LobbyTemplate::build(&input, data, false, shared)
                            })
                        })
                        .collect::<Vec<_>>()
                })
            })
            .collect();
        handles.into_iter().flat_map(|h| h.join().expect("template worker panicked")).collect()
    })
}

/// Uploads, initializes, steps, reads back, and scores a chunk of jobs (splitting automatically if
/// `skill_bytes > max_skill_bytes` or VRAM OOM occurs).
#[allow(clippy::too_many_arguments)]
fn execute_chunk(
    sim: &Simulator,
    jobs: &[Job],
    templates: &[Option<LobbyTemplate>],
    lobbies: &[PreparedLobby],
    skills: &[i32],
    replaced: &[i32],
    runner_count: usize,
    max_skill_bytes: u64,
    rules: &ScoreRules,
    data: &GameData,
    stop: Option<&AtomicU32>,
    prev: &mut Option<Lanes<'static>>,
    baselines: &mut [Vec<BaselineOutcome>],
    baseline_score: &mut i64,
    baseline_wins: &mut i64,
    tallies: &mut [SkillTally],
) -> Result<(Duration, Duration, Duration, Vec<(Job, usize)>), String> {
    if jobs.is_empty() || is_stopped(stop) {
        return Ok((Duration::ZERO, Duration::ZERO, Duration::ZERO, Vec::new()));
    }
    // Check whether the whole chunk fits `max_skill_bytes`; if not, split in half recursively.
    let actual_sw = templates.iter().flatten().map(|t| t.skill_state.len()).max().unwrap_or(1);
    let total_lanes: usize = jobs.iter().map(|j| lobby_stride(&lobbies[j.lobby_idx])).sum();
    let skill_bytes = (actual_sw * total_lanes * 4) as u64;
    if skill_bytes > max_skill_bytes && jobs.len() > 1 {
        let mid = jobs.len() / 2;
        let (i1, s1, r1, mut f1) = execute_chunk(
            sim, &jobs[..mid], &templates[..mid], lobbies, skills, replaced, runner_count, max_skill_bytes, rules, data,
            stop, prev, baselines, baseline_score, baseline_wins, tallies,
        )?;
        if is_stopped(stop) {
            return Ok((i1, s1, r1, f1));
        }
        let (i2, s2, r2, f2) = execute_chunk(
            sim, &jobs[mid..], &templates[mid..], lobbies, skills, replaced, runner_count, max_skill_bytes, rules, data,
            stop, prev, baselines, baseline_score, baseline_wins, tallies,
        )?;
        f1.extend(f2);
        return Ok((i1 + i2, s1 + s2, r1 + r2, f1));
    }

    // Build contiguous Wave32-aligned lane_specs and record each job's lane range.
    let mut lane_specs: Vec<(i32, Option<usize>)> = Vec::with_capacity(total_lanes);
    let mut job_offsets: Vec<usize> = Vec::with_capacity(jobs.len());
    let mut flagged: Vec<(Job, usize)> = Vec::new();
    let mut counter_words = 0usize;

    for (tidx, &job) in jobs.iter().enumerate() {
        let lobby = &lobbies[job.lobby_idx];
        let stride = lobby_stride(lobby);
        job_offsets.push(lane_specs.len());
        if let Some(tpl) = &templates[tidx] {
            let cw = 2 * tpl.horse_meta.iter().map(|m| m.skill_ids.len()).sum::<usize>();
            counter_words = counter_words.max(cw);
            for &seed in &lobby.seeds {
                lane_specs.push((seed, Some(tidx)));
            }
            for _ in lobby.seeds.len()..stride {
                lane_specs.push((0, None));
            }
        } else {
            for s in 0..lobby.seeds.len() {
                flagged.push((job, s));
            }
            for _ in 0..stride {
                lane_specs.push((0, None));
            }
        }
    }

    let t_init = Instant::now();
    let dev = match sim.initializer.init_batch(templates, &lane_specs, &sim.params, max_skill_bytes, prev.take()) {
        Ok((dev, _, _)) => dev,
        Err(e) if out_of_memory(&e) && jobs.len() > 1 => {
            // Free any retained VRAM and retry as two smaller halves.
            *prev = None;
            let mid = jobs.len() / 2;
            let (i1, s1, r1, mut f1) = execute_chunk(
                sim, &jobs[..mid], &templates[..mid], lobbies, skills, replaced, runner_count, max_skill_bytes, rules, data,
                stop, prev, baselines, baseline_score, baseline_wins, tallies,
            )?;
            if is_stopped(stop) {
                return Ok((i1, s1, r1, f1));
            }
            let (i2, s2, r2, f2) = execute_chunk(
                sim, &jobs[mid..], &templates[mid..], lobbies, skills, replaced, runner_count, max_skill_bytes, rules, data,
                stop, prev, baselines, baseline_score, baseline_wins, tallies,
            )?;
            f1.extend(f2);
            return Ok((i1 + i2, s1 + s2, r1 + r2, f1));
        }
        Err(e) => return Err(e),
    };
    let init_dt = t_init.elapsed();

    let t_steps = Instant::now();
    let mut pace = Duration::ZERO;
    let mut steps = 0u32;
    let (mut done_cnt, mut lane_offset, mut groups) = dev.active_range(sim.gpu)?;
    while steps < MAX_STEPS && done_cnt < dev.lanes {
        if is_stopped(stop) {
            *prev = Some(dev);
            return Ok((init_dt, t_steps.elapsed(), Duration::ZERO, Vec::new()));
        }
        let chunk_steps = if done_cnt > 0 { 100 } else { 200 };
        sim.runner.steps_paced_range(&dev, &sim.params, chunk_steps, SUBMIT_BUDGET, &mut pace, lane_offset, groups)?;
        steps += chunk_steps;
        (done_cnt, lane_offset, groups) = dev.active_range(sim.gpu)?;
    }
    let steps_dt = t_steps.elapsed();

    let t_read = Instant::now();
    let m = runner_count as u32;
    let planes = BatchPlanes {
        fault: dev.read_planes(sim.gpu, layout::R_GPU_FAULT.race(), 1)?,
        done: dev.read_planes(sim.gpu, layout::R_RACE_DONE.race(), 1)?,
        finish_order: dev.read_planes(sim.gpu, layout::H_FINISH_ORDER.horse(0), m)?,
        finish_time_scaled: dev.read_planes(sim.gpu, layout::H_FINISH_TIME_SCALED.horse(0), m)?,
        finish_diff: dev.read_planes(sim.gpu, layout::H_FINISH_TIME_DIFF_FROM_PREV.horse(0), m)?,
        start_delay: dev.read_planes(sim.gpu, layout::H_DELAY_TIME_SAVED.horse(0), m)?,
        rushed_seconds: dev.read_planes(sim.gpu, layout::H_RUSHED_SECONDS.horse(0), m)?,
        positioning_bits: dev.read_planes(sim.gpu, layout::H_POSITIONING_BITS.horse(0), m)?,
        counters: if counter_words > 0 {
            sim.gpu.read_at(&dev.skill_state, 0, counter_words * dev.lanes)?
        } else {
            Vec::new()
        },
    };
    let lanes = dev.lanes;
    *prev = Some(dev);

    // Score every lane directly from the readback planes.
    for (tidx, &job) in jobs.iter().enumerate() {
        let Some(tpl) = &templates[tidx] else { continue };
        let lobby = &lobbies[job.lobby_idx];
        let gate = lobby.gate;
        let entry = &lobby.input.horses[gate];
        let popularity = entry.popularity;
        let standard_tenths = (lobby.border_time as f64 * 10.0).ceil();
        let scoring = prepare_scoring(tpl, entry, gate, job.skill_idx.map(|k| (skills[k], replaced[k])), rules, data);
        let base_lane = job_offsets[tidx];

        match job.skill_idx {
            None => {
                let row = &mut baselines[job.lobby_idx];
                for s in 0..lobby.seeds.len() {
                    let l = base_lane + s;
                    if planes.fault[l] != 0 || planes.done[l] == 0 {
                        flagged.push((job, s));
                        continue;
                    }
                    let (score, finish_order) = score_lane(
                        &planes, lanes, l, gate, runner_count, popularity, standard_tenths, &scoring, rules,
                    );
                    row[s] = BaselineOutcome { score, finish_order };
                    *baseline_score += score as i64;
                    if finish_order == 0 {
                        *baseline_wins += 1;
                    }
                }
            }
            Some(skill_k) => {
                let row = &baselines[job.lobby_idx];
                let tally = &mut tallies[skill_k];
                let mut acts: i64 = 0;
                let mut wins: i64 = 0;
                let mut scores: i64 = 0;
                for s in 0..lobby.seeds.len() {
                    let l = base_lane + s;
                    if planes.fault[l] != 0 || planes.done[l] == 0 {
                        flagged.push((job, s));
                        continue;
                    }
                    let (score, finish_order) = score_lane(
                        &planes, lanes, l, gate, runner_count, popularity, standard_tenths, &scoring, rules,
                    );
                    if let Some(pos) = scoring.added_skill_pos {
                        if planes.counters[(scoring.skill_word_start + 2 * pos + 1) * lanes + l] > 0 {
                            acts += 1;
                        }
                    }
                    let base = &row[s];
                    wins += (finish_order == 0) as i64 - (base.finish_order == 0) as i64;
                    scores += (score - base.score) as i64;
                }
                tally.activations += acts;
                tally.win_delta += wins;
                tally.score_delta += scores;
            }
        }
    }
    let read_dt = t_read.elapsed();

    Ok((init_dt, steps_dt, read_dt, flagged))
}

/// Precomputes the counter word offset and per-event score values for the runner at `gate`.
fn prepare_scoring(
    tpl: &LobbyTemplate,
    entry: &uma_race_sim::api::HorseInput,
    gate: usize,
    skill_pair: Option<(i32, i32)>,
    rules: &ScoreRules,
    data: &GameData,
) -> TemplateScoring {
    let skill_word_start: usize = 2 * tpl.horse_meta[..gate].iter().map(|m| m.skill_ids.len()).sum::<usize>();
    let (added_id, replaced_id) = skill_pair.unwrap_or((0, 0));
    let skill_ids = &tpl.horse_meta[gate].skill_ids;
    let skill_values: Vec<i32> = skill_ids
        .iter()
        .map(|&id| {
            if replaced_id != 0 && id == replaced_id {
                return 0;
            }
            let level = if added_id != 0 && id == added_id {
                1
            } else {
                entry.skills.iter().find(|s| s.skill_id == id).map_or(1, |s| s.level)
            };
            skill_event_value(id, level, rules, data)
        })
        .collect();
    let added_skill_pos = if added_id != 0 { skill_ids.iter().rposition(|&id| id == added_id) } else { None };
    TemplateScoring { skill_word_start, skill_values, added_skill_pos }
}

/// Computes `(team_trial_score, finish_order)` for lane `l` directly from readback planes.
#[inline]
#[allow(clippy::too_many_arguments)]
fn score_lane(
    planes: &BatchPlanes,
    lanes: usize,
    l: usize,
    gate: usize,
    runner_count: usize,
    popularity: i32,
    standard_tenths: f64,
    scoring: &TemplateScoring,
    rules: &ScoreRules,
) -> (i32, i32) {
    let finish_order = planes.finish_order[gate * lanes + l] as i32;
    let mut score = rules.place.get(finish_order as usize).copied().unwrap_or(0);
    if finish_order == 0 {
        let mut second_diff = 0.0f32;
        for h in 0..runner_count {
            if planes.finish_order[h * lanes + l] as i32 == 1 {
                second_diff = f32::from_bits(planes.finish_diff[h * lanes + l]);
                break;
            }
        }
        let lengths = second_diff * LENGTHS_PER_SECOND;
        let margin = MARGIN_LENGTH_LIMITS.iter().position(|&limit| lengths < limit).unwrap_or(MARGIN_LENGTH_LIMITS.len());
        score += rules.margin[margin];
    }
    if finish_order < rules.long_shot_place && popularity >= rules.long_shot_popularity {
        score += rules.long_shot;
    }
    let finish_time_scaled = f32::from_bits(planes.finish_time_scaled[gate * lanes + l]);
    let tenths_under = (standard_tenths - finish_time_scaled as f64 * 10.0).floor() as i32;
    if tenths_under > 0 {
        score += rules.target_time[tenths_under.min(LAST_TARGET_TIME_BRACKET) as usize];
    }
    let rushed_seconds = f32::from_bits(planes.rushed_seconds[gate * lanes + l]);
    if rushed_seconds > 0.0 {
        score += rules.rushed + rules.rushed_per_second * (rushed_seconds as i32 - 1).max(0);
    }
    let start_delay = f32::from_bits(planes.start_delay[gate * lanes + l]);
    if start_delay < STRONG_START_DELAY {
        score += rules.strong_start;
    }
    let pos_bits = planes.positioning_bits[gate * lanes + l];
    if pos_bits & 1 != 0 {
        score += rules.positioning[0];
    }
    if pos_bits & 2 != 0 {
        score += rules.positioning[1];
    }
    for (j, &per_event) in scoring.skill_values.iter().enumerate() {
        if per_event != 0 {
            let events = planes.counters[(scoring.skill_word_start + 2 * j) * lanes + l];
            if events != 0 {
                score += per_event * events as i32;
            }
        }
    }
    (score, finish_order)
}

/// Re-runs any GPU-flagged or unpackable lanes on the CPU so the result stays bit-exact.
#[allow(clippy::too_many_arguments)]
fn finish_flagged_on_cpu(
    data: &GameData,
    lobbies: &[PreparedLobby],
    skills: &[i32],
    replaced: &[i32],
    rules: &ScoreRules,
    flagged: &[(Job, usize)],
    baselines: &mut [Vec<BaselineOutcome>],
    baseline_score: &mut i64,
    baseline_wins: &mut i64,
    tallies: &mut [SkillTally],
    threads: usize,
) {
    if flagged.is_empty() {
        return;
    }
    let chunk = flagged.len().div_ceil(threads.max(1));
    let results: Vec<(Job, usize, i32, i32, bool)> = thread::scope(|sc| {
        let handles: Vec<_> = flagged
            .chunks(chunk)
            .map(|c| {
                sc.spawn(move || {
                    let _arena = ThreadArena::attach();
                    c.iter()
                        .map(|&(job, seed_idx)| {
                            let lobby = &lobbies[job.lobby_idx];
                            let mut input = job_race_input(lobbies, job, skills, replaced);
                            input.random_seed = lobby.seeds[seed_idx];
                            let (score, finish_order, activated) = {
                                // SAFETY: the race ends with this block; only primitive values leave it.
                                let _scope = unsafe { arena::open_scope() };
                                let (race, pos_score) = simulate_to_finish(&input, data, lobby.gate, rules);
                                let score = pos_score + race_score(&race, &input, lobby.gate, rules);
                                let finish_order = race.recorder.results[lobby.gate].finish_order;
                                let activated = job.skill_idx.is_some_and(|k| {
                                    let sid = skills[k];
                                    race.recorder.skill_spans.iter().any(|sp| sp.horse == lobby.gate && sp.skill_id == sid)
                                });
                                (score, finish_order, activated)
                            };
                            (job, seed_idx, score, finish_order, activated)
                        })
                        .collect::<Vec<_>>()
                })
            })
            .collect();
        handles.into_iter().flat_map(|h| h.join().expect("CPU fallback worker panicked")).collect()
    });

    for (job, seed_idx, score, finish_order, activated) in results {
        match job.skill_idx {
            None => {
                baselines[job.lobby_idx][seed_idx] = BaselineOutcome { score, finish_order };
                *baseline_score += score as i64;
                if finish_order == 0 {
                    *baseline_wins += 1;
                }
            }
            Some(k) => {
                let base = &baselines[job.lobby_idx][seed_idx];
                let tally = &mut tallies[k];
                if activated {
                    tally.activations += 1;
                }
                tally.win_delta += (finish_order == 0) as i64 - (base.finish_order == 0) as i64;
                tally.score_delta += (score - base.score) as i64;
            }
        }
    }
}
