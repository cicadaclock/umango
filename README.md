# Umango

This is an UM:PD Team Trial analysis tool designed to read your team trials race data and present visualizations of aggregated data in order to help you decide your next uma upgrade. It uses your team trials folder, and your local UM:PD database to populate the data.

## Race simulator

Race simulation runs on [our fork](https://github.com/cicadaclock/uma-race-simulator) of [uma-race-simulator](https://github.com/kachi-dev/uma-race-simulator) by Kachi (MIT). Build it with Rust and Git installed:

```sh
./build_engine.sh
```

This uses the fork in `../uma-race-simulator`, cloning it there if needed, then builds `racesim/racesim.dll` and installs its game data to `racesim/data`. With `rustup component add llvm-tools-preview` and a saved team trial result, the build is profile guided: it runs sample skill surveys for a few minutes, and the engine runs about 10% faster. `./build_engine.sh --quick` skips that. The game data belongs to Cygames, Inc. and is not part of this repository.

`racesim/courses.json` holds the course layouts that the course view draws, which is not included with Umango. You will need to provide your own. Races simulate without it.

## Skill analysis

The Skill Analysis tab tests every possible skill on an existing TT uma. Pick a TT category and an uma from your latest saved team trial race. The field of that round runs on every racecourse of the category's pool, with randomized season, weather, and ground condition, and gates shuffled per race.

Skills are filtered out only when fixed facts of the course, ground, condition, or running style prevent them from ever activating. Every remaining skill is tested across all courses of the category's pool in Wave32-aligned lobbies (3 stratified condition and gate-order setups per course, 32 seeds each = 96 races per course) submitted in one distance-sorted GPU V2 batch with GPU-side race initialization and paired common random numbers against the baseline. A run can be stopped at any time.

Score is what the uma earns in the race minus the ace, opponent rating, streak and support bonus scores. This means if your uma runs out of stamina consistently, then stamina skills may add more score than what the skill is worth as your uma may now be able to finish 1/2/3. The skill point cost is before any hint discount, and an upgrade costs only what it adds beyond the previous skill tier.

## Career Skill Optimizer & Hachimi Plugin

The **Skill Optimizer** tab finds the highest-scoring combination of skills you can buy within your skill point budget at the end of a career run when swapping the finished uma into a chosen Team Trials team slot.

1. **Capture end-of-run JSON via Hachimi (`plugin/umango_career/`):**
   Build `plugin/umango_career/target/release/umango_career.dll` (`cargo build --release --manifest-path plugin/umango_career/Cargo.toml`), copy it next to `horseACT.dll`, and add `"umango_career.dll"` after `"horseACT.dll"` in `hachimi/config.json` `load_libraries`. It hooks `WorkSingleModeData+WorkSingleModeCharaData.ApplySingleModeChara` (collision-free with `horseACT` and Hachimi) and atomically writes `Documents\Saved races\Career\active_career.json` on every career update and final skill screen. See [plugin/umango_career/README.md](plugin/umango_career/README.md) for the JSON schema.
2. **Optimize in Umango:**
   Open the **Skill Optimizer** tab (it auto-loads and watches `active_career.json`, or load any career JSON manually), pick which existing fielded Team Trials member to replace (setting Dirt, Sprint, Mile, Medium, or Long and recent TT fields automatically), optionally pin/exclude skills or override running style, and click **Optimize**.
3. **Engine & algorithm:**
   Skills that cannot activate on the selected category are pruned first via `PossibleSkills`. Candidate full skill combinations are then evaluated in parallel on GPU V2 (`racesim_run_loadout_batch`, ABI v12, bit-exact with CPU) with common random numbers and popularity/rank-grade tracking. **Interaction Surrogate BO** (Bayesian Ridge pairwise + recovery-cliff model with Thompson Sampling) is the default after winning our 5-category held-out GPU benchmark (`cmd/opt_bench`), with **MCKP + Local Search**, **Memetic GA / CEM**, and **Forward-Backward Beam** also selectable.

