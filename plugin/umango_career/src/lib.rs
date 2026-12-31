use std::ffi::{c_char, c_uint, c_void, CStr, CString};
use std::fmt::Write as _;
use std::panic::{catch_unwind, AssertUnwindSafe};
use std::path::{Path, PathBuf};
use std::ptr::{null, null_mut};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::mpsc::{sync_channel, Receiver, SyncSender, TrySendError};
use std::sync::OnceLock;
use std::time::{Duration, SystemTime, UNIX_EPOCH};
use std::{env, fs, io, mem, slice, thread};

type P = *mut c_void;

#[repr(i32)]
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum InitResult {
    Error,
    Ok,
}

#[repr(C)]
#[derive(Clone, Copy)]
pub struct Vtable {
    pub hachimi_instance: unsafe extern "C" fn() -> P,
    pub hachimi_get_interceptor: unsafe extern "C" fn(this: P) -> P,
    pub interceptor_hook: unsafe extern "C" fn(this: P, orig_addr: P, hook_addr: P) -> P,
    pub interceptor_hook_vtable: unsafe extern "C" fn(this: P, vtable: *mut P, vtable_index: usize, hook_addr: P) -> P,
    pub interceptor_get_trampoline_addr: unsafe extern "C" fn(this: P, hook_addr: P) -> P,
    pub interceptor_unhook: unsafe extern "C" fn(this: P, hook_addr: P) -> P,
    pub il2cpp_resolve_symbol: unsafe extern "C" fn(name: *const c_char) -> P,
    pub il2cpp_get_assembly_image: unsafe extern "C" fn(assembly_name: *const c_char) -> P,
    pub il2cpp_get_class: unsafe extern "C" fn(image: P, namespace: *const c_char, class_name: *const c_char) -> P,
    pub il2cpp_get_method: unsafe extern "C" fn(class: P, name: *const c_char, args_count: i32) -> P,
    pub il2cpp_get_method_overload: unsafe extern "C" fn(class: P, name: *const c_char, params: *const c_uint, param_count: usize) -> P,
    pub il2cpp_get_method_addr: unsafe extern "C" fn(class: P, name: *const c_char, args_count: i32) -> P,
    pub il2cpp_get_method_overload_addr: unsafe extern "C" fn(class: P, name: *const c_char, params: *const c_uint, param_count: usize) -> P,
    pub il2cpp_get_method_cached: unsafe extern "C" fn(class: P, name: *const c_char, args_count: i32) -> P,
    pub il2cpp_get_method_addr_cached: unsafe extern "C" fn(class: P, name: *const c_char, args_count: i32) -> P,
    pub il2cpp_find_nested_class: unsafe extern "C" fn(class: P, name: *const c_char) -> P,
    pub il2cpp_get_field_from_name: unsafe extern "C" fn(class: P, name: *const c_char) -> P,
    pub il2cpp_get_field_value: unsafe extern "C" fn(obj: P, field: P, out_value: P),
    pub il2cpp_set_field_value: unsafe extern "C" fn(obj: P, field: P, value: *const c_void),
    pub il2cpp_get_static_field_value: unsafe extern "C" fn(field: P, out_value: P),
    pub il2cpp_set_static_field_value: unsafe extern "C" fn(field: P, value: *const c_void),
    pub il2cpp_unbox: unsafe extern "C" fn(obj: P) -> P,
    pub il2cpp_get_main_thread: unsafe extern "C" fn() -> P,
    pub il2cpp_get_attached_threads: unsafe extern "C" fn(out_size: *mut usize) -> *mut P,
    pub il2cpp_schedule_on_thread: unsafe extern "C" fn(thread: P, callback: unsafe extern "C" fn()),
    pub il2cpp_create_array: unsafe extern "C" fn(element_type: P, length: usize) -> P,
    pub il2cpp_get_singleton_like_instance: unsafe extern "C" fn(class: P) -> P,
    pub log: unsafe extern "C" fn(level: i32, target: *const c_char, message: *const c_char),
}

const SCALARS: [&CStr; 34] = [
    c"card_id", c"chara_grade", c"speed", c"stamina", c"power", c"wiz", c"guts", c"vital",
    c"max_speed", c"max_stamina", c"max_power", c"max_wiz", c"max_guts", c"motivation", c"fans", c"rarity",
    c"race_running_style", c"talent_level", c"turn", c"skill_point", c"state", c"playing_state", c"scenario_id", c"route_id",
    c"proper_distance_short", c"proper_distance_mile", c"proper_distance_middle", c"proper_distance_long",
    c"proper_running_style_nige", c"proper_running_style_senko", c"proper_running_style_sashi", c"proper_running_style_oikomi",
    c"proper_ground_turf", c"proper_ground_dirt",
];
const CARD_ID: usize = 0;
const TURN: usize = 18;
const STATE: usize = 20;

const LISTS: [(&CStr, &CStr, &[&CStr]); 5] = [
    (c"skill_array", c"SkillData", &[c"skill_id", c"level"]),
    (c"disable_skill_id_array", c"", &[]),
    (c"skill_tips_array", c"SkillTips", &[c"group_id", c"rarity", c"level"]),
    (c"chara_effect_id_array", c"", &[]),
    (c"skill_upgrade_info_array", c"SingleModeSkillUpgrade", &[c"condition_id", c"total_count", c"current_count"]),
];
const CHARA_EFFECTS: usize = 3;

const ARRAY_LEN: usize = 0x18;
const ARRAY_DATA: usize = 0x20;
const MAX_ARRAY_LEN: usize = 4096;
const DEFAULT_TIPS_RATE: [i32; 6] = [0, 10, 20, 30, 35, 40];
const FAST_LEARNER: i32 = 7;
const FINAL_TURN: i32 = 78;

pub struct Snapshot {
    pub scalars: [Option<i32>; SCALARS.len()],
    pub lists: [Option<Vec<i32>>; LISTS.len()],
    pub tips_rate: Vec<i32>,
    pub effect_discount: Option<i32>,
    pub captured_at: u64,
}

fn num(v: Option<i32>) -> String {
    v.map_or_else(|| "null".to_string(), |v| v.to_string())
}

impl Snapshot {
    pub fn to_json(&self) -> String {
        let s = &self.scalars;
        let final_screen = s[STATE].unwrap_or(0) != 0 || s[TURN].unwrap_or(0) >= FINAL_TURN;
        let fast_learner = self.lists[CHARA_EFFECTS].as_deref().unwrap_or_default().contains(&FAST_LEARNER);
        let mut j = String::with_capacity(8192);
        write!(
            j,
            "{{\n  \"schema_version\": 1,\n  \"captured_at\": \"{}\",\n  \"captured_at_unix\": {},\n  \"is_final_screen\": {},\n  \"chara_id\": {},\n",
            iso8601(self.captured_at),
            self.captured_at,
            final_screen,
            num(s[CARD_ID].map(|c| c / 100))
        )
        .unwrap();
        for (name, v) in SCALARS.iter().zip(s) {
            write!(j, "  \"{}\": {},\n", name.to_str().unwrap(), num(*v)).unwrap();
        }
        write!(
            j,
            "  \"has_fast_learner\": {},\n  \"chara_effect_discount\": {},\n  \"skill_tips_rate\": {:?},\n",
            fast_learner,
            num(self.effect_discount),
            self.tips_rate
        )
        .unwrap();
        for (i, ((name, _, fields), list)) in LISTS.iter().zip(&self.lists).enumerate() {
            write!(j, "  \"{}\": ", name.to_str().unwrap()).unwrap();
            match list {
                None => j.push_str("null"),
                Some(v) if fields.is_empty() => write!(j, "{v:?}").unwrap(),
                Some(v) if v.is_empty() => j.push_str("[]"),
                Some(v) => {
                    j.push('[');
                    for (k, e) in v.chunks(fields.len()).enumerate() {
                        j.push_str(if k == 0 { "\n    {" } else { ",\n    {" });
                        for (f, (field, x)) in fields.iter().zip(e).enumerate() {
                            write!(j, "{}\"{}\": {}", if f == 0 { "" } else { ", " }, field.to_str().unwrap(), x).unwrap();
                        }
                        j.push('}');
                    }
                    j.push_str("\n  ]");
                }
            }
            j.push_str(if i + 1 == LISTS.len() { "\n}\n" } else { ",\n" });
        }
        j
    }
}

pub fn iso8601(t: u64) -> String {
    let z = (t / 86400) as i64 + 719468;
    let doe = z.rem_euclid(146097);
    let yoe = (doe - doe / 1460 + doe / 36524 - doe / 146096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let y = yoe + z.div_euclid(146097) * 400 + (m <= 2) as i64;
    let sec = t % 86400;
    format!("{y:04}-{m:02}-{d:02}T{:02}:{:02}:{:02}Z", sec / 3600, sec / 60 % 60, sec % 60)
}

unsafe fn read_i32(obj: *const u8, offset: i32) -> i32 {
    (obj.add(offset as usize) as *const i32).read_unaligned()
}

unsafe fn read_array(arr: *const u8, fields: &[i32]) -> Vec<i32> {
    if arr.is_null() {
        return Vec::new();
    }
    let len = (arr.add(ARRAY_LEN) as *const usize).read_unaligned();
    assert!(len <= MAX_ARRAY_LEN, "Il2CppArray at {arr:?} reports implausible length {len}");
    let data = arr.add(ARRAY_DATA);
    if fields.is_empty() {
        return slice::from_raw_parts(data as *const i32, len).to_vec();
    }
    let mut out = Vec::with_capacity(len * fields.len());
    for &e in slice::from_raw_parts(data as *const *const u8, len) {
        if !e.is_null() {
            out.extend(fields.iter().map(|&f| read_i32(e, f)));
        }
    }
    out
}

type InvokeFn = unsafe extern "C" fn(method: P, obj: P, params: *mut P, exc: *mut P) -> P;
type ApplyFn = unsafe extern "C-unwind" fn(this: P, chara: P, method: *const c_void);

struct Game {
    vt: Vtable,
    orig: AtomicUsize,
    scalars: [i32; SCALARS.len()],
    lists: [i32; LISTS.len()],
    elems: [Vec<i32>; LISTS.len()],
    tips: Option<(usize, usize, unsafe extern "C" fn(P))>,
    discount: Option<(usize, InvokeFn)>,
    tx: SyncSender<Snapshot>,
}

static GAME: OnceLock<Game> = OnceLock::new();

fn log(vt: &Vtable, level: i32, msg: &str) {
    let msg = CString::new(msg).unwrap_or_default();
    unsafe { (vt.log)(level, c"umango_career".as_ptr(), msg.as_ptr()) }
}

impl Game {
    unsafe fn capture(&self, this: P, chara: *const u8) -> Snapshot {
        let vt = &self.vt;
        let mut tips_rate = DEFAULT_TIPS_RATE.to_vec();
        if let Some((class, field, class_init)) = self.tips {
            class_init(class as P);
            let mut arr: *const u8 = null();
            (vt.il2cpp_get_static_field_value)(field as P, &mut arr as *mut *const u8 as P);
            if !arr.is_null() {
                tips_rate = read_array(arr, &[]);
            }
        }
        let mut effect_discount = None;
        if let Some((method, invoke)) = self.discount {
            let mut exc: P = null_mut();
            let boxed = invoke(method as P, this, null_mut(), &mut exc);
            if exc.is_null() && !boxed.is_null() {
                effect_discount = Some(((vt.il2cpp_unbox)(boxed) as *const i32).read_unaligned());
            } else {
                log(vt, 2, "GetCharaEffectSkillPointDiscount raised an exception");
            }
        }
        Snapshot {
            scalars: self.scalars.map(|o| (o >= 0).then(|| read_i32(chara, o))),
            lists: std::array::from_fn(|i| {
                let o = self.lists[i];
                (o >= 0).then(|| read_array((chara.add(o as usize) as *const *const u8).read_unaligned(), &self.elems[i]))
            }),
            tips_rate,
            effect_discount,
            captured_at: SystemTime::now().duration_since(UNIX_EPOCH).unwrap_or_default().as_secs(),
        }
    }
}

unsafe extern "C-unwind" fn apply_single_mode_chara(this: P, chara: P, method: *const c_void) {
    let g = GAME.get().unwrap();
    let mut orig_addr = g.orig.load(Ordering::Acquire);
    if orig_addr == 0 {
        let interceptor = (g.vt.hachimi_get_interceptor)((g.vt.hachimi_instance)());
        orig_addr = (g.vt.interceptor_get_trampoline_addr)(interceptor, apply_single_mode_chara as ApplyFn as P) as usize;
        if orig_addr != 0 {
            g.orig.store(orig_addr, Ordering::Release);
        }
    }
    if orig_addr != 0 {
        let orig: ApplyFn = mem::transmute(orig_addr);
        orig(this, chara, method);
    }
    if chara.is_null() {
        return;
    }
    match catch_unwind(AssertUnwindSafe(|| g.capture(this, chara as *const u8))) {
        Ok(s) => match g.tx.try_send(s) {
            Ok(()) => {}
            Err(TrySendError::Full(_)) => log(&g.vt, 2, "writer busy, career snapshot dropped"),
            Err(TrySendError::Disconnected(_)) => log(&g.vt, 1, "writer thread gone, career snapshot dropped"),
        },
        Err(e) => {
            let why = e.downcast_ref::<String>().map(String::as_str).or(e.downcast_ref::<&str>().copied());
            log(&g.vt, 1, &format!("capturing career snapshot: {}", why.unwrap_or("unknown panic")));
        }
    }
}

pub fn write_atomic(path: &Path, data: &[u8]) -> io::Result<()> {
    if let Some(dir) = path.parent() {
        fs::create_dir_all(dir)?;
    }
    let mut tmp = path.as_os_str().to_owned();
    tmp.push(".tmp");
    fs::write(&tmp, data)?;
    let mut attempt = 0;
    loop {
        match fs::rename(&tmp, path) {
            Ok(()) => return Ok(()),
            Err(e) if attempt == 20 => return Err(e),
            Err(_) => {
                attempt += 1;
                thread::sleep(Duration::from_millis(50));
            }
        }
    }
}

fn writer(vt: Vtable, rx: Receiver<Snapshot>, path: PathBuf) {
    while let Ok(mut s) = rx.recv() {
        while let Ok(next) = rx.try_recv() {
            s = next;
        }
        match write_atomic(&path, s.to_json().as_bytes()) {
            Ok(()) => log(&vt, 4, &format!("wrote turn {} snapshot to {}", num(s.scalars[TURN]), path.display())),
            Err(e) => log(&vt, 1, &format!("writing {}: {e}", path.display())),
        }
    }
}

pub fn json_string(text: &str, key: &str) -> Option<String> {
    let quoted = format!("\"{key}\"");
    let rest = text[text.find(&quoted)? + quoted.len()..].trim_start().strip_prefix(':')?.trim_start().strip_prefix('"')?;
    let mut out = String::new();
    let mut chars = rest.chars();
    while let Some(c) = chars.next() {
        match c {
            '"' => return Some(out),
            '\\' => out.push(match chars.next()? {
                'n' => '\n',
                't' => '\t',
                c => c,
            }),
            c => out.push(c),
        }
    }
    None
}

pub fn expand_env(s: &str) -> String {
    let parts: Vec<&str> = s.split('%').collect();
    let mut out = String::with_capacity(s.len() + 64);
    for (i, part) in parts.iter().enumerate() {
        if i % 2 == 0 {
            out.push_str(part);
        } else if let (true, Ok(v)) = (i + 1 < parts.len(), env::var(part)) {
            out.push_str(&v);
        } else {
            out.push('%');
            out.push_str(part);
            if i + 1 < parts.len() {
                out.push('%');
            }
        }
    }
    out
}

fn output_path() -> Option<PathBuf> {
    if let Some(p) = env::var_os("UMANGO_CAREER_OUTPUT").filter(|p| !p.is_empty()) {
        return Some(p.into());
    }
    let horseact = env::current_exe()
        .ok()
        .and_then(|exe| fs::read_to_string(exe.parent()?.join("hachimi").join("horseACTConfig.json")).ok())
        .and_then(|cfg| json_string(&cfg, "outputPath"))
        .map(|dir| expand_env(&dir))
        .filter(|dir| !dir.is_empty() && !dir.contains('%'));
    let docs = match horseact {
        Some(dir) => PathBuf::from(dir),
        None => PathBuf::from(env::var_os("USERPROFILE")?).join("Documents"),
    };
    Some(docs.join("Saved races").join("Career").join("active_career.json"))
}

unsafe fn init(vt: &Vtable) -> Result<String, String> {
    let field_offset: Option<unsafe extern "C" fn(P) -> usize> = mem::transmute((vt.il2cpp_resolve_symbol)(c"il2cpp_field_get_offset".as_ptr()));
    let field_offset = field_offset.ok_or("il2cpp_field_get_offset not exported")?;
    let class_init: Option<unsafe extern "C" fn(P)> = mem::transmute((vt.il2cpp_resolve_symbol)(c"il2cpp_runtime_class_init".as_ptr()));
    let invoke: Option<InvokeFn> = mem::transmute((vt.il2cpp_resolve_symbol)(c"il2cpp_runtime_invoke".as_ptr()));
    let class = |img: P, name: &CStr| (vt.il2cpp_get_class)(img, c"Gallop".as_ptr(), name.as_ptr());
    let offset = |class: P, name: &CStr| {
        let f = (vt.il2cpp_get_field_from_name)(class, name.as_ptr());
        if f.is_null() {
            log(vt, 2, &format!("field {} missing, exported as null", name.to_string_lossy()));
            return -1;
        }
        field_offset(f) as i32
    };

    let img = (vt.il2cpp_get_assembly_image)(c"umamusume.dll".as_ptr());
    let http = (vt.il2cpp_get_assembly_image)(c"umamusume.Http.dll".as_ptr());
    if img.is_null() || http.is_null() {
        return Err("umamusume.dll or umamusume.Http.dll image not found".into());
    }
    let wsmd = class(img, c"WorkSingleModeData");
    let cd = if wsmd.is_null() { null_mut() } else { (vt.il2cpp_find_nested_class)(wsmd, c"WorkSingleModeCharaData".as_ptr()) };
    let addr = if cd.is_null() { null_mut() } else { (vt.il2cpp_get_method_addr)(cd, c"ApplySingleModeChara".as_ptr(), 1) };
    let dto = class(http, c"SingleModeChara");
    if addr.is_null() || dto.is_null() {
        return Err("WorkSingleModeData+WorkSingleModeCharaData.ApplySingleModeChara or SingleModeChara not found".into());
    }

    let scalars = SCALARS.map(|name| offset(dto, name));
    let mut lists = LISTS.map(|(name, _, _)| offset(dto, name));
    let elems = std::array::from_fn(|i| {
        let (name, elem_class, fields) = LISTS[i];
        if fields.is_empty() || lists[i] < 0 {
            return Vec::new();
        }
        let c = class(http, elem_class);
        let offs: Vec<i32> = if c.is_null() { Vec::new() } else { fields.iter().map(|&f| offset(c, f)).collect() };
        if offs.len() != fields.len() || offs.contains(&-1) {
            log(vt, 2, &format!("{} element layout unresolved, exported as null", name.to_string_lossy()));
            lists[i] = -1;
        }
        offs
    });

    let tips_class = class(img, c"WorkSingleModeCharaData");
    let tips_field = if tips_class.is_null() { null_mut() } else { (vt.il2cpp_get_field_from_name)(tips_class, c"SKILL_TIPS_RATE".as_ptr()) };
    let tips = class_init.filter(|_| !tips_field.is_null()).map(|f| (tips_class as usize, tips_field as usize, f));
    if tips.is_none() {
        log(vt, 2, "WorkSingleModeCharaData.SKILL_TIPS_RATE unavailable, exporting default rates");
    }
    let method = (vt.il2cpp_get_method)(cd, c"GetCharaEffectSkillPointDiscount".as_ptr(), 0);
    let discount = invoke.filter(|_| !method.is_null()).map(|f| (method as usize, f));
    if discount.is_none() {
        log(vt, 2, "GetCharaEffectSkillPointDiscount unavailable, chara_effect_discount exported as null");
    }

    let path = output_path().ok_or("USERPROFILE not set and no UMANGO_CAREER_OUTPUT given")?;
    let (tx, rx) = sync_channel(4);
    GAME.set(Game { vt: *vt, orig: AtomicUsize::new(0), scalars, lists, elems, tips, discount, tx })
        .map_err(|_| "plugin initialized twice")?;
    let interceptor = (vt.hachimi_get_interceptor)((vt.hachimi_instance)());
    let trampoline = (vt.interceptor_hook)(interceptor, addr, apply_single_mode_chara as ApplyFn as P);
    if trampoline.is_null() {
        return Err("hooking ApplySingleModeChara failed".into());
    }
    GAME.get().unwrap().orig.store(trampoline as usize, Ordering::Release);
    let vt = *vt;
    let msg = format!("hooked ApplySingleModeChara, writing {}", path.display());
    thread::Builder::new()
        .name("umango_career writer".into())
        .spawn(move || writer(vt, rx, path))
        .map_err(|e| format!("spawning writer thread: {e}"))?;
    Ok(msg)
}

#[no_mangle]
pub unsafe extern "C" fn hachimi_init(vtable: *const Vtable, version: i32) -> InitResult {
    if version != 1 {
        return InitResult::Error;
    }
    let vt = &*vtable;
    match init(vt) {
        Ok(msg) => {
            log(vt, 3, &msg);
            InitResult::Ok
        }
        Err(e) => {
            log(vt, 1, &e);
            InitResult::Error
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::mem::{offset_of, size_of};

    #[test]
    fn vtable_layout_matches_hachimi() {
        assert_eq!(size_of::<Vtable>(), 28 * 8);
        assert_eq!(offset_of!(Vtable, hachimi_instance), 0);
        assert_eq!(offset_of!(Vtable, interceptor_hook), 2 * 8);
        assert_eq!(offset_of!(Vtable, interceptor_unhook), 5 * 8);
        assert_eq!(offset_of!(Vtable, il2cpp_resolve_symbol), 6 * 8);
        assert_eq!(offset_of!(Vtable, il2cpp_get_class), 8 * 8);
        assert_eq!(offset_of!(Vtable, il2cpp_get_method), 9 * 8);
        assert_eq!(offset_of!(Vtable, il2cpp_get_method_addr), 11 * 8);
        assert_eq!(offset_of!(Vtable, il2cpp_get_method_cached), 13 * 8);
        assert_eq!(offset_of!(Vtable, il2cpp_find_nested_class), 15 * 8);
        assert_eq!(offset_of!(Vtable, il2cpp_get_field_from_name), 16 * 8);
        assert_eq!(offset_of!(Vtable, il2cpp_get_static_field_value), 19 * 8);
        assert_eq!(offset_of!(Vtable, il2cpp_unbox), 21 * 8);
        assert_eq!(offset_of!(Vtable, il2cpp_get_singleton_like_instance), 26 * 8);
        assert_eq!(offset_of!(Vtable, log), 27 * 8);
        assert_eq!(size_of::<InitResult>(), 4);
        assert_eq!(InitResult::Error as i32, 0);
        assert_eq!(InitResult::Ok as i32, 1);
    }

    #[test]
    fn rejects_unknown_version_without_touching_vtable() {
        for v in [0, 2, -1] {
            assert_eq!(unsafe { hachimi_init(null(), v) }, InitResult::Error);
        }
    }

    fn snapshot() -> Snapshot {
        let mut scalars = [Some(0); SCALARS.len()];
        let set = |s: &mut [Option<i32>; 34], name: &str, v: i32| s[SCALARS.iter().position(|n| n.to_str().unwrap() == name).unwrap()] = Some(v);
        set(&mut scalars, "card_id", 100602);
        set(&mut scalars, "speed", 1200);
        set(&mut scalars, "skill_point", 1234);
        set(&mut scalars, "turn", 77);
        set(&mut scalars, "proper_ground_dirt", 7);
        Snapshot {
            scalars,
            lists: [
                Some(vec![200012, 1, 900011, 3]),
                Some(vec![]),
                Some(vec![20001, 1, 4]),
                Some(vec![7, 12]),
                Some(vec![]),
            ],
            tips_rate: DEFAULT_TIPS_RATE.to_vec(),
            effect_discount: Some(10),
            captured_at: 1767225600,
        }
    }

    #[test]
    fn json_schema() {
        let s = snapshot();
        let v: serde_json::Value = serde_json::from_str(&s.to_json()).unwrap();
        assert_eq!(v["schema_version"], 1);
        assert_eq!(v["captured_at"], "2026-01-01T00:00:00Z");
        assert_eq!(v["captured_at_unix"], 1767225600u64);
        assert_eq!(v["chara_id"], 1006);
        assert_eq!(v["card_id"], 100602);
        assert_eq!(v["speed"], 1200);
        assert_eq!(v["skill_point"], 1234);
        assert_eq!(v["proper_ground_dirt"], 7);
        assert_eq!(v["is_final_screen"], false);
        assert_eq!(v["has_fast_learner"], true);
        assert_eq!(v["chara_effect_discount"], 10);
        assert_eq!(v["skill_tips_rate"], serde_json::json!([0, 10, 20, 30, 35, 40]));
        assert_eq!(v["skill_array"], serde_json::json!([{"skill_id": 200012, "level": 1}, {"skill_id": 900011, "level": 3}]));
        assert_eq!(v["disable_skill_id_array"], serde_json::json!([]));
        assert_eq!(v["skill_tips_array"], serde_json::json!([{"group_id": 20001, "rarity": 1, "level": 4}]));
        assert_eq!(v["chara_effect_id_array"], serde_json::json!([7, 12]));
        assert_eq!(v["skill_upgrade_info_array"], serde_json::json!([]));
        for name in SCALARS {
            assert!(v.get(name.to_str().unwrap()).is_some());
        }
        assert_eq!(v.as_object().unwrap().len(), 5 + SCALARS.len() + 3 + LISTS.len());
    }

    #[test]
    fn json_final_screen_and_missing_values() {
        let mut s = snapshot();
        s.scalars[TURN] = Some(78);
        let v: serde_json::Value = serde_json::from_str(&s.to_json()).unwrap();
        assert_eq!(v["is_final_screen"], true);

        s.scalars[TURN] = Some(40);
        s.scalars[STATE] = Some(3);
        let v: serde_json::Value = serde_json::from_str(&s.to_json()).unwrap();
        assert_eq!(v["is_final_screen"], true);

        s.scalars = [None; SCALARS.len()];
        s.lists = [None, None, None, None, None];
        s.effect_discount = None;
        s.tips_rate = vec![];
        s.captured_at = 0;
        let v: serde_json::Value = serde_json::from_str(&s.to_json()).unwrap();
        assert_eq!(v["chara_id"], serde_json::Value::Null);
        assert_eq!(v["card_id"], serde_json::Value::Null);
        assert_eq!(v["is_final_screen"], false);
        assert_eq!(v["has_fast_learner"], false);
        assert_eq!(v["chara_effect_discount"], serde_json::Value::Null);
        assert_eq!(v["skill_array"], serde_json::Value::Null);
        assert_eq!(v["skill_tips_rate"], serde_json::json!([]));
        assert_eq!(v["captured_at"], "1970-01-01T00:00:00Z");

        s.scalars[CARD_ID] = Some(i32::MIN);
        s.scalars[1] = Some(i32::MAX);
        s.lists[0] = Some(vec![-1, i32::MIN]);
        let v: serde_json::Value = serde_json::from_str(&s.to_json()).unwrap();
        assert_eq!(v["card_id"], i32::MIN);
        assert_eq!(v["chara_id"], i32::MIN / 100);
        assert_eq!(v["chara_grade"], i32::MAX);
        assert_eq!(v["skill_array"], serde_json::json!([{"skill_id": -1, "level": i32::MIN}]));
    }

    #[test]
    fn iso8601_dates() {
        assert_eq!(iso8601(0), "1970-01-01T00:00:00Z");
        assert_eq!(iso8601(951782400), "2000-02-29T00:00:00Z");
        assert_eq!(iso8601(1798761599), "2026-12-31T23:59:59Z");
        assert_eq!(iso8601(4102444800), "2100-01-01T00:00:00Z");
    }

    #[test]
    fn reads_il2cpp_arrays() {
        let mut ints = vec![0u64; 4 + 2];
        ints[3] = 3;
        let words: [i32; 3] = [0, 10, 40];
        unsafe { std::ptr::copy_nonoverlapping(words.as_ptr(), ints.as_mut_ptr().add(4) as *mut i32, 3) };
        assert_eq!(unsafe { read_array(ints.as_ptr() as *const u8, &[]) }, vec![0, 10, 40]);

        let obj_a: [i32; 6] = [0, 0, 0, 0, 200012, 2];
        let obj_b: [i32; 6] = [0, 0, 0, 0, 900011, 5];
        let objs = [0u64, 0, 0, 3, obj_a.as_ptr() as u64, 0, obj_b.as_ptr() as u64];
        assert_eq!(unsafe { read_array(objs.as_ptr() as *const u8, &[0x10, 0x14]) }, vec![200012, 2, 900011, 5]);
        assert!(unsafe { read_array(null(), &[0x10]) }.is_empty());

        let empty = [0u64; 4];
        assert!(unsafe { read_array(empty.as_ptr() as *const u8, &[]) }.is_empty());
    }

    #[test]
    #[should_panic(expected = "implausible length")]
    fn rejects_garbage_array_length() {
        let bogus = [0u64, 0, 0, 1 << 40];
        unsafe { read_array(bogus.as_ptr() as *const u8, &[]) };
    }

    #[test]
    fn atomic_writer_replaces_existing_file() {
        let dir = env::temp_dir().join(format!("umango_career_test_{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        let path = dir.join("Saved races").join("Career").join("active_career.json");
        let tmp = path.with_file_name("active_career.json.tmp");

        write_atomic(&path, b"{\"turn\": 1}").unwrap();
        assert_eq!(fs::read_to_string(&path).unwrap(), "{\"turn\": 1}");
        assert!(!tmp.exists());

        let reader = fs::File::open(&path).unwrap();
        write_atomic(&path, snapshot().to_json().as_bytes()).unwrap();
        drop(reader);
        let v: serde_json::Value = serde_json::from_str(&fs::read_to_string(&path).unwrap()).unwrap();
        assert_eq!(v["chara_id"], 1006);
        assert!(!tmp.exists());
        assert_eq!(fs::read_dir(path.parent().unwrap()).unwrap().count(), 1);
        fs::remove_dir_all(&dir).unwrap();
    }

    #[test]
    fn horseact_config_parsing() {
        let cfg = "{\n  \"outputPath\": \"%USERPROFILE%\\\\Documents\",\n  \"apiKey\": \"\"\n}";
        assert_eq!(json_string(cfg, "outputPath").unwrap(), "%USERPROFILE%\\Documents");
        assert_eq!(json_string(cfg, "apiKey").unwrap(), "");
        assert_eq!(json_string(cfg, "serverUrl"), None);
        assert_eq!(json_string("{\"outputPath\": 3}", "outputPath"), None);

        env::set_var("UMANGO_CAREER_TEST_DIR", "C:\\Users\\x");
        assert_eq!(expand_env("%UMANGO_CAREER_TEST_DIR%\\Documents"), "C:\\Users\\x\\Documents");
        assert_eq!(expand_env("D:\\Saved"), "D:\\Saved");
        assert_eq!(expand_env("%UMANGO_CAREER_NOPE%\\a"), "%UMANGO_CAREER_NOPE%\\a");
        assert_eq!(expand_env("50%off"), "50%off");
    }
}
