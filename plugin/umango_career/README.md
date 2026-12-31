# umango_career

A Hachimi plugin that saves the live career state to JSON for Umango's Skill Optimizer. It has no dependencies outside the Rust standard library.

It hooks `Gallop.WorkSingleModeData+WorkSingleModeCharaData.ApplySingleModeChara`. Every server response that carries `chara_info` passes through that method, including the skill purchases on the final screen. After the game's own code runs, the plugin copies the `Gallop.SingleModeChara` DTO and hands it to a background thread. That thread writes `active_career.json.tmp` and renames it over `active_career.json`, so readers never see a half-written file. Field offsets are looked up by name when the plugin loads. A field missing after a game update is written as `null`, and its name is logged.

## Build

```sh
cargo build --release --manifest-path plugin/umango_career/Cargo.toml
cargo test --manifest-path plugin/umango_career/Cargo.toml
```

The output is `plugin/umango_career/target/release/umango_career.dll`.

## Install

1. Copy `umango_career.dll` to the game folder, next to `umamusume.exe` and `horseACT.dll`.
2. Add it to `load_libraries` in `hachimi/config.json`, after `horseACT.dll`:

```json
"load_libraries": [
  "horseACT.dll",
  "umango_career.dll"
],
```

3. Start the game. The Hachimi log shows `hooked ApplySingleModeChara, writing <path>`.

## Output path

The first of these that is available is used:

1. The `UMANGO_CAREER_OUTPUT` environment variable, as a full file path.
2. `<outputPath>\Saved races\Career\active_career.json`, where `outputPath` comes from `hachimi/horseACTConfig.json`. `%VAR%` references are expanded.
3. `%USERPROFILE%\Documents\Saved races\Career\active_career.json`.

## JSON

```json
{
  "schema_version": 1,
  "captured_at": "2026-12-31T12:00:00Z",
  "captured_at_unix": 1798718400,
  "is_final_screen": true,
  "chara_id": 1006,
  "card_id": 100602,
  "chara_grade": 0,
  "speed": 1200,
  "stamina": 800,
  "power": 900,
  "wiz": 600,
  "guts": 500,
  "vital": 0,
  "max_speed": 1200,
  "max_stamina": 1200,
  "max_power": 1200,
  "max_wiz": 1200,
  "max_guts": 1200,
  "motivation": 5,
  "fans": 250000,
  "rarity": 3,
  "race_running_style": 2,
  "talent_level": 5,
  "turn": 78,
  "skill_point": 1234,
  "state": 1,
  "playing_state": 1,
  "scenario_id": 4,
  "route_id": 0,
  "proper_distance_short": 1,
  "proper_distance_mile": 7,
  "proper_distance_middle": 8,
  "proper_distance_long": 5,
  "proper_running_style_nige": 2,
  "proper_running_style_senko": 8,
  "proper_running_style_sashi": 7,
  "proper_running_style_oikomi": 3,
  "proper_ground_turf": 8,
  "proper_ground_dirt": 1,
  "has_fast_learner": true,
  "chara_effect_discount": 10,
  "skill_tips_rate": [0, 10, 20, 30, 35, 40],
  "skill_array": [
    {"skill_id": 100061, "level": 3},
    {"skill_id": 200012, "level": 1}
  ],
  "disable_skill_id_array": [],
  "skill_tips_array": [
    {"group_id": 20001, "rarity": 1, "level": 4}
  ],
  "chara_effect_id_array": [7],
  "skill_upgrade_info_array": []
}
```

- `chara_id` is `card_id / 100`.
- `is_final_screen` is `state != 0 || turn >= 78`.
- `has_fast_learner` is true when `chara_effect_id_array` contains 7.
- `skill_tips_rate` comes from the static field `Gallop.WorkSingleModeCharaData.SKILL_TIPS_RATE`. If that field can't be read, the default `[0, 10, 20, 30, 35, 40]` is written instead.
- `chara_effect_discount` is the value returned by `GetCharaEffectSkillPointDiscount()`. It is `null` if the method can't be found or throws.
- A scalar or array is `null` if the game no longer has that field. An array field that exists but holds no array is written as `[]`.
