//! Skill trials and H2H trials on the GPU V2 backend (`uma-race-simulator` `gpu-v2`):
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
    BaselineOutcome, H2HRecord, H2HSinks, LAST_TARGET_TIME_BRACKET, LENGTHS_PER_SECOND, MARGIN_LENGTH_LIMITS,
    PreparedLobby, STRONG_START_DELAY, ScoreRules, SkillTally, panic_text, race_score, run_h2h_trials_on_cpu,
    simulate_to_finish, skill_event_value,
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
    /// HP at the finish, read for H2H batches only.
    hp: Vec<u32>,
    /// Start distance of the last spurt, read for H2H batches only.
    spurt_start: Vec<u32>,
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

/// What every chunk of one GPU run shares.
struct Batch<'a> {
    data: &'a GameData,
    lobbies: &'a [PreparedLobby],
    skills: &'a [i32],
    replaced: &'a [i32],
    shared: Shared,
    /// Most runners of any lobby, the horse planes read back.
    runner_count: usize,
    max_skill_bytes: u64,
    stop: Option<&'a AtomicU32>,
    /// Whether to read the planes that an H2H outcome needs beyond a team trial score.
    h2h: bool,
}

/// Time spent in each part of one GPU run, reported with `UMA_GPU_PROFILE`.
#[derive(Default)]
struct Timings {
    templates: Duration,
    init: Duration,
    steps: Duration,
    read: Duration,
    flagged: usize,
}

impl Timings {
    fn report(&self, label: &str, races: u64, jobs: usize, chunks: usize, started: Instant) {
        if std::env::var_os("UMA_GPU_PROFILE").is_none() {
            return;
        }
        let wall = started.elapsed().as_secs_f64();
        eprintln!(
            "[gpu-v2-{label}] {races} races ({jobs} templates, {chunks} chunks, {} flagged) in {wall:.2}s ({:.0} races/s) | tpl={:.2}s init={:.2}s steps={:.2}s read={:.2}s",
            self.flagged,
            races as f64 / wall.max(1e-9),
            self.templates.as_secs_f64(),
            self.init.as_secs_f64(),
            self.steps.as_secs_f64(),
            self.read.as_secs_f64(),
        );
    }
}

/// Scores the lanes of GPU chunks and re-runs on the CPU the lanes that the GPU could not finish.
trait ChunkScorer {
    /// Scores each job's lanes from the readback planes, given the lane count and each job's first lane, and adds the
    /// lanes that must re-run on the CPU to `flagged`.
    fn score(
        &mut self,
        jobs: &[Job],
        templates: &[Option<LobbyTemplate>],
        planes: &BatchPlanes,
        lanes: usize,
        offsets: &[usize],
        flagged: &mut Vec<(Job, usize)>,
    );

    /// Re-runs flagged lanes on the CPU so the result stays bit-exact.
    fn rerun(&mut self, flagged: &[(Job, usize)]) -> Result<(), String>;
}

/// Returns true when the caller requested cancellation.
#[inline]
fn is_stopped(stop: Option<&AtomicU32>) -> bool {
    stop.is_some_and(|flag| flag.load(Ordering::Relaxed) != 0)
}

/// Sorts jobs by course distance so that shorter courses retire together.
fn sorted_by_distance(mut jobs: Vec<Job>) -> Vec<Job> {
    jobs.sort_by_key(|j| (j.distance, j.lobby_idx, j.skill_idx.unwrap_or(0)));
    jobs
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
    let started = Instant::now();

    tallies.fill(SkillTally::default());
    if lobbies.is_empty() {
        return Ok((0, 0, 0));
    }

    let baseline_jobs = sorted_by_distance(
        lobbies.iter().enumerate().map(|(lobby_idx, l)| Job { lobby_idx, skill_idx: None, distance: l.distance }).collect(),
    );
    let skill_jobs = sorted_by_distance(
        lobbies
            .iter()
            .enumerate()
            .flat_map(|(lobby_idx, l)| {
                l.active_skills.iter().map(move |&k| Job { lobby_idx, skill_idx: Some(k), distance: l.distance })
            })
            .collect(),
    );
    let batch = Batch {
        data,
        lobbies,
        skills,
        replaced,
        shared: Shared::default(),
        runner_count: lobbies[0].input.horses.len(),
        max_skill_bytes: run::skill_state_bytes(sim.gpu, true),
        stop,
        h2h: false,
    };

    // Size batches conservatively using the largest skill_words among a baseline and a few skill jobs.
    let step = skill_jobs.len().div_ceil(15).max(1);
    let sample: Vec<Job> = baseline_jobs.iter().take(1).chain(skill_jobs.iter().step_by(step)).copied().collect();
    let max_batch_lanes = run::batch_lanes(sim.gpu, estimate_skill_words(&batch, &sample, sim.threads), batch.max_skill_bytes);

    let mut scorer = SkillScorer {
        data,
        lobbies,
        skills,
        replaced,
        rules,
        runner_count: batch.runner_count,
        threads: sim.threads,
        baselines: lobbies.iter().map(|l| vec![BaselineOutcome::default(); l.seeds.len()]).collect(),
        baseline_score: 0,
        baseline_wins: 0,
        tallies,
    };
    let mut prev = None;
    let mut timings = Timings::default();

    // Run baseline jobs first so every lobby's baselines are available for all skill batches.
    let base_chunks = chunk_jobs(&baseline_jobs, lobbies, max_batch_lanes);
    if !run_chunks(&sim, &batch, &base_chunks, &mut prev, &mut timings, &mut scorer)? {
        return Ok((scorer.baseline_score, scorer.baseline_wins, 0));
    }
    let mut races_simulated: u64 = baseline_jobs.iter().map(|j| lobbies[j.lobby_idx].seeds.len() as u64).sum();

    let skill_chunks = chunk_jobs(&skill_jobs, lobbies, max_batch_lanes);
    if !run_chunks(&sim, &batch, &skill_chunks, &mut prev, &mut timings, &mut scorer)? {
        return Ok((scorer.baseline_score, scorer.baseline_wins, races_simulated));
    }
    races_simulated += skill_jobs.iter().map(|j| lobbies[j.lobby_idx].seeds.len() as u64).sum::<u64>();

    let jobs = baseline_jobs.len() + skill_jobs.len();
    timings.report("trials", races_simulated, jobs, base_chunks.len() + skill_chunks.len(), started);
    Ok((scorer.baseline_score, scorer.baseline_wins, races_simulated))
}

/// Runs every trial of the loadout lobbies (each loadout in turn) on the GPU V2 backend and stores them in `sinks`.
/// Returns the number of races simulated, or None on failure, after which the caller clears `sinks` and runs on the CPU.
pub fn run_h2h_batch(
    data: &'static GameData,
    lobbies: &[PreparedLobby],
    rules: &ScoreRules,
    stop: Option<&AtomicU32>,
    sinks: &Mutex<H2HSinks>,
) -> Option<u64> {
    if lobbies.iter().any(|l| needs_cpu(data, &l.input)) {
        return None;
    }
    let result = attempt(|| run_h2h_on_gpu(data, lobbies, rules, stop, sinks));
    if result.is_none() {
        GPU_FAILED.store(true, Ordering::Relaxed);
    }
    result
}

/// Executes one job per H2H lobby on GPU V2.
fn run_h2h_on_gpu(
    data: &'static GameData,
    lobbies: &[PreparedLobby],
    rules: &ScoreRules,
    stop: Option<&AtomicU32>,
    sinks: &Mutex<H2HSinks>,
) -> Result<u64, String> {
    let sim = simulator(data).ok_or("no GPU")?.lock().map_err(|_| "the GPU simulator failed earlier")?;
    let started = Instant::now();
    if lobbies.is_empty() {
        return Ok(0);
    }
    let jobs = sorted_by_distance(
        lobbies.iter().enumerate().map(|(lobby_idx, l)| Job { lobby_idx, skill_idx: None, distance: l.distance }).collect(),
    );
    let batch = Batch {
        data,
        lobbies,
        skills: &[],
        replaced: &[],
        shared: Shared::default(),
        runner_count: lobbies.iter().map(|l| l.input.horses.len()).max().unwrap_or(0),
        max_skill_bytes: run::skill_state_bytes(sim.gpu, true),
        stop,
        h2h: true,
    };
    let sample: Vec<Job> = jobs.iter().step_by(jobs.len().div_ceil(16)).copied().collect();
    let max_batch_lanes = run::batch_lanes(sim.gpu, estimate_skill_words(&batch, &sample, sim.threads), batch.max_skill_bytes);
    let chunks = chunk_jobs(&jobs, lobbies, max_batch_lanes);
    let mut scorer = H2HScorer { data, lobbies, rules, stop, sinks, races: 0 };
    let mut timings = Timings::default();
    run_chunks(&sim, &batch, &chunks, &mut None, &mut timings, &mut scorer)?;
    timings.report("h2h", scorer.races, jobs.len(), chunks.len(), started);
    Ok(scorer.races)
}

/// Returns the padded Wave32-aligned lane stride for a lobby.
fn lobby_stride(lobby: &PreparedLobby) -> usize {
    lobby.seeds.len().max(1).next_multiple_of(WAVE_WIDTH)
}

/// Builds the templates of sampled jobs to estimate per-lane skill state words with headroom.
fn estimate_skill_words(batch: &Batch, sample: &[Job], threads: usize) -> usize {
    let tpls = build_templates(batch, sample, threads);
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
fn build_templates(batch: &Batch, jobs: &[Job], threads: usize) -> Vec<Option<LobbyTemplate>> {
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
                                let input = job_race_input(batch.lobbies, job, batch.skills, batch.replaced);
                                LobbyTemplate::build(&input, batch.data, false, &batch.shared)
                            })
                        })
                        .collect::<Vec<_>>()
                })
            })
            .collect();
        handles.into_iter().flat_map(|h| h.join().expect("template worker panicked")).collect()
    })
}

/// Runs `chunks` in order, building the templates of chunk b + 1 on CPU threads while the GPU steps chunk b, and
/// re-runs each chunk's flagged lanes on the CPU once it is scored. Returns false when stopped.
fn run_chunks(
    sim: &Simulator,
    batch: &Batch,
    chunks: &[Vec<Job>],
    prev: &mut Option<Lanes<'static>>,
    timings: &mut Timings,
    scorer: &mut dyn ChunkScorer,
) -> Result<bool, String> {
    let Some(first) = chunks.first() else { return Ok(true) };
    if is_stopped(batch.stop) {
        return Ok(false);
    }
    let build_threads = sim.threads.saturating_sub(1).max(1);
    let t0 = Instant::now();
    let mut next_templates = build_templates(batch, first, sim.threads);
    timings.templates += t0.elapsed();

    for (b, chunk) in chunks.iter().enumerate() {
        if is_stopped(batch.stop) {
            return Ok(false);
        }
        let templates = std::mem::take(&mut next_templates);
        let (executed, built) = thread::scope(|sc| {
            let pending = chunks.get(b + 1).map(|next| {
                sc.spawn(move || {
                    let t = Instant::now();
                    (build_templates(batch, next, build_threads), t.elapsed())
                })
            });
            let executed = execute_chunk(sim, batch, chunk, &templates, prev, scorer);
            (executed, pending.map(|h| h.join().expect("template builder panicked")))
        });
        let (init, steps, read, flagged) = executed?;
        timings.init += init;
        timings.steps += steps;
        timings.read += read;
        if is_stopped(batch.stop) {
            return Ok(false);
        }
        timings.flagged += flagged.len();
        if !flagged.is_empty() {
            scorer.rerun(&flagged)?;
        }
        if let Some((tpls, dt)) = built {
            timings.templates += dt;
            next_templates = tpls;
        }
    }
    Ok(true)
}

/// Time spent initializing, stepping and reading back one chunk, and the lanes that must re-run on the CPU.
type ChunkResult = Result<(Duration, Duration, Duration, Vec<(Job, usize)>), String>;

/// Uploads, initializes, steps, reads back, and scores a chunk of jobs (splitting automatically if
/// `skill_bytes > max_skill_bytes` or VRAM OOM occurs).
fn execute_chunk(
    sim: &Simulator,
    batch: &Batch,
    jobs: &[Job],
    templates: &[Option<LobbyTemplate>],
    prev: &mut Option<Lanes<'static>>,
    scorer: &mut dyn ChunkScorer,
) -> ChunkResult {
    let stop = batch.stop;
    if jobs.is_empty() || is_stopped(stop) {
        return Ok((Duration::ZERO, Duration::ZERO, Duration::ZERO, Vec::new()));
    }
    let mut halves = |prev: &mut Option<Lanes<'static>>| -> ChunkResult {
        let mid = jobs.len() / 2;
        let (i1, s1, r1, mut f1) = execute_chunk(sim, batch, &jobs[..mid], &templates[..mid], prev, scorer)?;
        if is_stopped(stop) {
            return Ok((i1, s1, r1, f1));
        }
        let (i2, s2, r2, f2) = execute_chunk(sim, batch, &jobs[mid..], &templates[mid..], prev, scorer)?;
        f1.extend(f2);
        Ok((i1 + i2, s1 + s2, r1 + r2, f1))
    };
    // Check whether the whole chunk fits `max_skill_bytes`; if not, split in half recursively.
    let actual_sw = templates.iter().flatten().map(|t| t.skill_state.len()).max().unwrap_or(1);
    let total_lanes: usize = jobs.iter().map(|j| lobby_stride(&batch.lobbies[j.lobby_idx])).sum();
    let skill_bytes = (actual_sw * total_lanes * 4) as u64;
    if skill_bytes > batch.max_skill_bytes && jobs.len() > 1 {
        return halves(prev);
    }

    // Build contiguous Wave32-aligned lane_specs and record each job's lane range.
    let mut lane_specs: Vec<(i32, Option<usize>)> = Vec::with_capacity(total_lanes);
    let mut job_offsets: Vec<usize> = Vec::with_capacity(jobs.len());
    let mut flagged: Vec<(Job, usize)> = Vec::new();
    let mut counter_words = 0usize;

    for (tidx, &job) in jobs.iter().enumerate() {
        let lobby = &batch.lobbies[job.lobby_idx];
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
    let dev = match sim.initializer.init_batch(templates, &lane_specs, &sim.params, batch.max_skill_bytes, prev.take()) {
        Ok((dev, _, _)) => dev,
        Err(e) if out_of_memory(&e) && jobs.len() > 1 => {
            // Free any retained VRAM and retry as two smaller halves.
            *prev = None;
            return halves(prev);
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
    let m = batch.runner_count as u32;
    let h2h_planes = |field: layout::Field| {
        if !batch.h2h {
            return Ok(Vec::new());
        }
        dev.read_planes(sim.gpu, field.horse(0), m)
    };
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
        hp: h2h_planes(layout::H_HP)?,
        spurt_start: h2h_planes(layout::H_LS_START_DISTANCE)?,
    };
    let lanes = dev.lanes;
    *prev = Some(dev);

    scorer.score(jobs, templates, &planes, lanes, &job_offsets, &mut flagged);
    let read_dt = t_read.elapsed();

    Ok((init_dt, steps_dt, read_dt, flagged))
}

/// Scores the baselines and candidate skills of a skill survey.
struct SkillScorer<'a> {
    data: &'a GameData,
    lobbies: &'a [PreparedLobby],
    skills: &'a [i32],
    replaced: &'a [i32],
    rules: &'a ScoreRules,
    runner_count: usize,
    threads: usize,
    baselines: Vec<Vec<BaselineOutcome>>,
    baseline_score: i64,
    baseline_wins: i64,
    tallies: &'a mut [SkillTally],
}

impl ChunkScorer for SkillScorer<'_> {
    fn score(
        &mut self,
        jobs: &[Job],
        templates: &[Option<LobbyTemplate>],
        planes: &BatchPlanes,
        lanes: usize,
        offsets: &[usize],
        flagged: &mut Vec<(Job, usize)>,
    ) {
        let rules = self.rules;
        for (tidx, &job) in jobs.iter().enumerate() {
            let Some(tpl) = &templates[tidx] else { continue };
            let lobby = &self.lobbies[job.lobby_idx];
            let gate = lobby.gate;
            let entry = &lobby.input.horses[gate];
            let popularity = entry.popularity;
            let standard_tenths = (lobby.border_time as f64 * 10.0).ceil();
            let skill_pair = job.skill_idx.map(|k| (self.skills[k], self.replaced[k]));
            let scoring = prepare_scoring(tpl, entry, gate, skill_pair, rules, self.data);
            let base_lane = offsets[tidx];

            match job.skill_idx {
                None => {
                    let row = &mut self.baselines[job.lobby_idx];
                    for s in 0..lobby.seeds.len() {
                        let l = base_lane + s;
                        if planes.fault[l] != 0 || planes.done[l] == 0 {
                            flagged.push((job, s));
                            continue;
                        }
                        let (score, finish_order) = score_lane(
                            planes, lanes, l, gate, self.runner_count, popularity, standard_tenths, &scoring, rules,
                        );
                        row[s] = BaselineOutcome { score, finish_order };
                        self.baseline_score += score as i64;
                        if finish_order == 0 {
                            self.baseline_wins += 1;
                        }
                    }
                }
                Some(skill_k) => {
                    let row = &self.baselines[job.lobby_idx];
                    let tally = &mut self.tallies[skill_k];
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
                            planes, lanes, l, gate, self.runner_count, popularity, standard_tenths, &scoring, rules,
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
    }

    fn rerun(&mut self, flagged: &[(Job, usize)]) -> Result<(), String> {
        let (data, lobbies, skills, replaced, rules) = (self.data, self.lobbies, self.skills, self.replaced, self.rules);
        let chunk = flagged.len().div_ceil(self.threads.max(1));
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
                    self.baselines[job.lobby_idx][seed_idx] = BaselineOutcome { score, finish_order };
                    self.baseline_score += score as i64;
                    if finish_order == 0 {
                        self.baseline_wins += 1;
                    }
                }
                Some(k) => {
                    let base = &self.baselines[job.lobby_idx][seed_idx];
                    let tally = &mut self.tallies[k];
                    if activated {
                        tally.activations += 1;
                    }
                    tally.win_delta += (finish_order == 0) as i64 - (base.finish_order == 0) as i64;
                    tally.score_delta += (score - base.score) as i64;
                }
            }
        }
        Ok(())
    }
}

/// Scores the trials of the tested runner with each loadout.
struct H2HScorer<'a, 's> {
    data: &'a GameData,
    lobbies: &'a [PreparedLobby],
    rules: &'a ScoreRules,
    stop: Option<&'a AtomicU32>,
    sinks: &'a Mutex<H2HSinks<'s>>,
    /// Races scored so far, on the GPU or re-run on the CPU.
    races: u64,
}

impl ChunkScorer for H2HScorer<'_, '_> {
    fn score(
        &mut self,
        jobs: &[Job],
        templates: &[Option<LobbyTemplate>],
        planes: &BatchPlanes,
        lanes: usize,
        offsets: &[usize],
        flagged: &mut Vec<(Job, usize)>,
    ) {
        let mut sinks = self.sinks.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
        for (tidx, &job) in jobs.iter().enumerate() {
            let Some(tpl) = &templates[tidx] else { continue };
            let lobby = &self.lobbies[job.lobby_idx];
            let gate = lobby.gate;
            let skill_ids = &tpl.horse_meta[gate].skill_ids;
            let skill_word_start = 2 * tpl.horse_meta[..gate].iter().map(|m| m.skill_ids.len()).sum::<usize>();
            for s in 0..lobby.seeds.len() {
                let l = offsets[tidx] + s;
                if planes.fault[l] != 0 || planes.done[l] == 0 {
                    flagged.push((job, s));
                    continue;
                }
                let at = |plane: &[u32], h: usize| plane[h * lanes + l];
                let second = (0..lobby.input.horses.len()).find(|&h| at(&planes.finish_order, h) == 1);
                let record = H2HRecord {
                    finish_order: at(&planes.finish_order, gate) as i32,
                    second_gap: second.map_or(0.0, |h| f32::from_bits(at(&planes.finish_diff, h))),
                    finish_time_scaled: f32::from_bits(at(&planes.finish_time_scaled, gate)),
                    rushed_seconds: f32::from_bits(at(&planes.rushed_seconds, gate)),
                    start_delay: f32::from_bits(at(&planes.start_delay, gate)),
                    positioning_bits: at(&planes.positioning_bits, gate),
                    final_hp: f32::from_bits(at(&planes.hp, gate)),
                    last_spurt_start: f32::from_bits(at(&planes.spurt_start, gate)),
                };
                // Each skill's counters are its skill events, then its effect spans
                let skills = skill_ids.iter().enumerate().map(|(j, &skill_id)| {
                    let word = skill_word_start + 2 * j;
                    (skill_id, planes.counters[word * lanes + l], planes.counters[(word + 1) * lanes + l] > 0)
                });
                sinks.store(job.lobby_idx, s, lobby, &record, skills, self.rules, self.data);
                self.races += 1;
            }
        }
    }

    fn rerun(&mut self, flagged: &[(Job, usize)]) -> Result<(), String> {
        let trials = flagged.iter().map(|&(job, seed)| (job.lobby_idx, seed));
        self.races += run_h2h_trials_on_cpu(self.data, self.lobbies, trials, self.rules, self.stop, self.sinks)?;
        Ok(())
    }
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
