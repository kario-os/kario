//! Glyph outlines made ahead, in idle time (37-motion.md §2.14). A
//! character drawn for the first time costs its outline (Noto CJK's are
//! CFF charstrings, interpreted) and its coverage; canvas.rs keeps both
//! once drawn, so the same page again costs neither. After boot a thread
//! of the lowest priority (SCHED_IDLE) outlines the UI's own characters
//! and the rest of GB2312's level 1 (warm.txt) into a store of its own,
//! within budget(), and the drawing thread takes a glyph's outline from
//! there when it has none of its own. It outlines only while the panel is
//! lit, memory is not tight (the Shell's "memory") and nothing came for
//! QUIET_MS: a key, a touch or a line from the Shell stops it before its
//! next glyph. Memory tight, the store goes.

use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicU8, AtomicUsize, Ordering};
use std::sync::{Condvar, LazyLock, Mutex, MutexGuard, OnceLock, PoisonError};
use std::time::{Duration, Instant};

use ab_glyph::{Font, FontRef, Outline, OutlineCurve};

use crate::canvas::{Face, Fonts, Han, Shown};

/// The characters, a part after each line starting with '#': the UI's own
/// (its catalogs'), the most used first; the rest of GB2312's level 1
/// (scripts/warm-chars.py).
const CHARS: &str = include_str!("warm.txt");

/// Bytes of outlines the store keeps at most (curves and entries): a
/// 128th of the memory, within these (the whole list takes about 10.3 MB:
/// 7.6 MB, most of it, on a phone of 1 GB).
const WARM_MIN: usize = 2 << 20;
const WARM_MAX: usize = 12 << 20;

fn budget() -> usize {
    // SAFETY: sysinfo only fills in the struct it is given.
    let mut si: libc::sysinfo = unsafe { std::mem::zeroed() };
    let total = if unsafe { libc::sysinfo(&mut si) } == 0 { si.totalram as usize * si.mem_unit.max(1) as usize } else { 0 };
    (total / 128).clamp(WARM_MIN, WARM_MAX)
}

/// How long nothing must have come before the next glyph is outlined.
const QUIET_MS: u64 = 1000;

/// What an entry of the store takes besides its curves: the key, the
/// outline's bounds and vector, the map's slot.
const ENTRY: usize = 64;

/// A glyph in the outline caches: its font (where the FontRef is) and id.
pub type Key = (usize, u16);

#[derive(Default)]
struct Store {
    at: HashMap<Key, Option<Outline>>,
    bytes: usize,
}

/// The warm-up's store and what it waits for.
pub struct Gate {
    store: Mutex<Store>,
    /// Entries in the store, read without its lock.
    kept: AtomicUsize,
    /// Milliseconds (ms()) when input or a line from the Shell last came.
    poked: AtomicU64,
    lit: AtomicBool,
    tight: AtomicBool,
    han: AtomicU8,
    /// Moved when the store is dropped or the forms change: the warm-up
    /// starts over.
    generation: AtomicU64,
    stop: AtomicBool,
    quiet_ms: AtomicU64,
    budget: AtomicUsize,
    /// Glyphs the warm-up outlined, all along.
    outlined: AtomicU64,
    /// This generation's warm-up is done: all of it, or the store full.
    complete: AtomicBool,
    lock: Mutex<()>,
    changed: Condvar,
}

pub static GATE: LazyLock<Gate> = LazyLock::new(|| Gate {
    store: Mutex::new(Store::default()),
    kept: AtomicUsize::new(0),
    poked: AtomicU64::new(0),
    lit: AtomicBool::new(true),
    tight: AtomicBool::new(false),
    han: AtomicU8::new(0),
    generation: AtomicU64::new(0),
    stop: AtomicBool::new(false),
    quiet_ms: AtomicU64::new(QUIET_MS),
    budget: AtomicUsize::new(budget()),
    outlined: AtomicU64::new(0),
    complete: AtomicBool::new(false),
    lock: Mutex::new(()),
    changed: Condvar::new(),
});

/// Milliseconds on a clock of this process's.
fn ms() -> u64 {
    static BASE: OnceLock<Instant> = OnceLock::new();
    BASE.get_or_init(Instant::now).elapsed().as_millis() as u64
}

/// Input or a line from the Shell came: the warm-up outlines nothing more
/// until QUIET_MS after.
pub fn poke() {
    GATE.poked.store(ms(), Ordering::Relaxed);
}

fn forms_of(h: Han) -> u8 {
    match h {
        Han::Sc => 0,
        Han::Tc => 1,
        Han::Hk => 2,
    }
}

fn forms(n: u8) -> Han {
    [Han::Sc, Han::Tc, Han::Hk][usize::from(n.min(2))]
}

/// The characters' parts: the UI's, the rest.
fn parts() -> Vec<Vec<char>> {
    let mut out: Vec<Vec<char>> = Vec::new();
    for line in CHARS.lines() {
        if line.starts_with('#') {
            out.push(Vec::new());
        } else if let Some(p) = out.last_mut() {
            p.extend(line.chars());
        }
    }
    out
}

/// What the warm-up outlines, in order: the UI's characters in the regular
/// face and in bold (titles), then the rest in the regular.
fn jobs() -> Vec<(Face, Vec<char>)> {
    let mut p = parts().into_iter();
    let (ui, rest) = (p.next().unwrap_or_default(), p.next().unwrap_or_default());
    vec![(Face::Sans, ui.clone()), (Face::Bold, ui), (Face::Sans, rest)]
}

impl Gate {
    fn guard(&self) -> MutexGuard<'_, ()> {
        self.lock.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn kept(&self) -> MutexGuard<'_, Store> {
        self.store.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// A change the warm-up waits on.
    fn tell(&self, change: impl FnOnce()) {
        let _g = self.guard();
        change();
        self.changed.notify_all();
    }

    /// The panel lit or off: off, nothing is outlined.
    pub fn lit(&self, on: bool) {
        self.tell(|| self.lit.store(on, Ordering::Relaxed));
    }

    /// Memory tight (the Shell's "memory"): the store goes, and nothing is
    /// outlined until it is fine again, when the warm-up starts over.
    pub fn memory(&self, tight: bool) {
        if tight {
            self.drop_all();
        }
        self.tell(|| {
            if self.tight.swap(tight, Ordering::Relaxed) != tight {
                self.generation.fetch_add(1, Ordering::Relaxed);
            }
        });
    }

    /// The frames' Han forms: another, the store of the old ones goes and
    /// the warm-up starts over in the new.
    pub fn forms(&self, h: Han) {
        if self.han.load(Ordering::Relaxed) == forms_of(h) {
            return;
        }
        self.drop_all();
        self.tell(|| {
            self.han.store(forms_of(h), Ordering::Relaxed);
            self.generation.fetch_add(1, Ordering::Relaxed);
        });
    }

    fn drop_all(&self) {
        let mut s = self.kept();
        *s = Store::default();
        self.kept.store(0, Ordering::Relaxed);
    }

    /// Bytes the store holds.
    pub fn bytes(&self) -> usize {
        self.kept().bytes
    }

    /// The outline kept for key, if any (None inside: a glyph with none).
    pub fn outline(&self, key: Key) -> Option<Option<Outline>> {
        if self.kept.load(Ordering::Relaxed) == 0 {
            return None;
        }
        self.kept().at.get(&key).cloned()
    }

    /// Until the next glyph may be outlined: false when the warm-up is to
    /// start over (another generation) or stop.
    fn wait(&self, generation: u64) -> bool {
        let mut g = self.guard();
        loop {
            if self.stop.load(Ordering::Relaxed) || self.generation.load(Ordering::Relaxed) != generation {
                return false;
            }
            if !self.lit.load(Ordering::Relaxed) || self.tight.load(Ordering::Relaxed) {
                g = self.changed.wait(g).unwrap_or_else(PoisonError::into_inner);
                continue;
            }
            let (quiet, since) = (self.quiet_ms.load(Ordering::Relaxed), ms().saturating_sub(self.poked.load(Ordering::Relaxed)));
            if since >= quiet {
                return true;
            }
            g = self.changed.wait_timeout(g, Duration::from_millis(quiet - since)).unwrap_or_else(PoisonError::into_inner).0;
        }
    }

    /// Outlines ch in face f into the store; false once the store is full.
    fn outline_one(&self, f: &'static FontRef<'static>, ch: char) -> bool {
        let id = f.glyph_id(ch);
        let key = (f as *const FontRef as usize, id.0);
        if id.0 == 0 || self.kept().at.contains_key(&key) {
            return true;
        }
        let out = f.outline(id).map(|mut o| {
            o.curves.shrink_to_fit();
            o
        });
        self.outlined.fetch_add(1, Ordering::Relaxed);
        let size = ENTRY + out.as_ref().map_or(0, |o| o.curves.capacity() * std::mem::size_of::<OutlineCurve>());
        let mut s = self.kept();
        if s.bytes + size > self.budget.load(Ordering::Relaxed) {
            return false;
        }
        s.bytes += size;
        s.at.insert(key, out);
        self.kept.store(s.at.len(), Ordering::Relaxed);
        true
    }

    /// The warm-up: each job's characters, one glyph at a time, each when
    /// wait lets it; done (or full), until the next generation.
    fn run(&self, fonts: &'static Fonts) {
        let jobs = jobs();
        loop {
            let generation = self.generation.load(Ordering::Relaxed);
            self.complete.store(false, Ordering::Relaxed);
            let mut complete = true;
            'jobs: for (face, chars) in &jobs {
                for &ch in chars {
                    if !self.wait(generation) {
                        complete = false;
                        break 'jobs;
                    }
                    let f = fonts.face(Shown { face: *face, han: forms(self.han.load(Ordering::Relaxed)) });
                    if !self.outline_one(f, ch) {
                        break 'jobs;
                    }
                }
            }
            self.complete.store(complete, Ordering::Relaxed);
            let mut g = self.guard();
            while !self.stop.load(Ordering::Relaxed) && self.generation.load(Ordering::Relaxed) == generation {
                g = self.changed.wait(g).unwrap_or_else(PoisonError::into_inner);
            }
            if self.stop.load(Ordering::Relaxed) {
                return;
            }
        }
    }
}

/// This thread at the lowest priority: SCHED_IDLE runs it only on a CPU
/// with nothing else to run.
fn lowest() {
    let p = libc::sched_param { sched_priority: 0 };
    // SAFETY: sets the calling thread's own policy from a valid param.
    unsafe { libc::sched_setscheduler(0, libc::SCHED_IDLE, &p) };
}

/// The warm-up for fonts' faces, on a thread of its own (the panel's
/// renderer only: the Shell's snapshot renderers draw a page or two).
pub fn start(fonts: &'static Fonts) -> Option<std::thread::JoinHandle<()>> {
    std::thread::Builder::new()
        .name("paint-warm".into())
        .spawn(move || {
            lowest();
            GATE.run(fonts);
        })
        .ok()
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use crate::canvas::{self, Canvas};
    use crate::frame::Frame;
    use crate::layers::Layers;
    use crate::paint::{self, State};

    /// The tests that use GATE, one at a time.
    pub static ONE: Mutex<()> = Mutex::new(());

    pub fn one() -> MutexGuard<'static, ()> {
        ONE.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// GATE as at the start.
    pub fn reset(quiet_ms: u64, budget: usize) {
        GATE.drop_all();
        GATE.tell(|| {
            GATE.stop.store(false, Ordering::Relaxed);
            GATE.lit.store(true, Ordering::Relaxed);
            GATE.tight.store(false, Ordering::Relaxed);
            GATE.han.store(0, Ordering::Relaxed);
            GATE.quiet_ms.store(quiet_ms, Ordering::Relaxed);
            GATE.budget.store(budget, Ordering::Relaxed);
            GATE.complete.store(false, Ordering::Relaxed);
            GATE.generation.fetch_add(1, Ordering::Relaxed);
        });
    }

    fn complete() -> bool {
        GATE.complete.load(Ordering::Relaxed)
    }

    pub fn tight() -> bool {
        GATE.tight.load(Ordering::Relaxed)
    }

    pub fn defaults() {
        reset(QUIET_MS, super::budget());
    }

    /// Glyphs of the whole list in the regular and bold faces' SC forms.
    fn glyphs_in_list(fonts: &'static Fonts) -> usize {
        let mut keys = std::collections::HashSet::new();
        for (face, chars) in jobs() {
            let f = fonts.face(Shown { face, han: Han::Sc });
            keys.extend(chars.iter().map(|&ch| (f as *const FontRef as usize, f.glyph_id(ch).0)).filter(|k| k.1 != 0));
        }
        keys.len()
    }

    // The warm-up yields to input. Poked (a key, a touch, a line from the
    // Shell) before it starts, it outlines nothing while input keeps
    // coming; QUIET after the last it starts; poked half-way, it outlines
    // at most the glyph it had begun, and nothing more until QUIET after
    // the last input; then it goes on to the end, the whole list kept.
    #[test]
    fn the_warm_up_yields_to_input() {
        let _one = one();
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        reset(150, usize::MAX);
        let base = outlined();
        poke();
        let t = start(fonts);
        let keep_poking = |ms: u64| {
            let end = Instant::now() + Duration::from_millis(ms);
            while Instant::now() < end {
                poke();
                std::thread::sleep(Duration::from_millis(10));
            }
        };
        keep_poking(400);
        assert_eq!(outlined(), base, "it outlined glyphs while input kept coming");
        let end = Instant::now() + Duration::from_secs(10);
        while outlined() == base && Instant::now() < end {
            std::hint::spin_loop();
        }
        poke();
        let at_poke = outlined() - base;
        let total = glyphs_in_list(fonts) as u64;
        assert!(at_poke > 0 && at_poke < total, "poked half-way: {at_poke} of {total} outlined");
        keep_poking(300);
        let after = outlined() - base;
        assert!(after <= at_poke + 1, "{} glyphs outlined after the input ({at_poke} before it)", after - at_poke);
        assert!(until(Duration::from_secs(20), complete), "it did not go on after the input stopped: {} of {total}", outlined() - base);
        assert_eq!(GATE.kept.load(Ordering::Relaxed) as u64, total, "the whole list kept");
        stop(t);
    }

    // With the panel off it outlines nothing, lit it goes on; memory tight
    // (the Shell's "memory"), the store goes at once and nothing is
    // outlined; fine again, it starts over and keeps the list again.
    #[test]
    fn the_warm_up_waits_for_the_panel_and_memory() {
        let _one = one();
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        reset(0, usize::MAX);
        GATE.lit(false);
        let base = outlined();
        let t = start(fonts);
        std::thread::sleep(Duration::from_millis(200));
        assert_eq!(outlined(), base, "outlined with the panel off");
        GATE.lit(true);
        assert!(until(Duration::from_secs(20), complete), "lit, it did not finish");
        let full = GATE.bytes();
        assert!(full > 0);
        GATE.memory(true);
        assert_eq!((GATE.bytes(), GATE.kept.load(Ordering::Relaxed)), (0, 0), "memory tight, the store stays");
        let at = outlined();
        std::thread::sleep(Duration::from_millis(200));
        assert_eq!(outlined(), at, "outlined with memory tight");
        assert!(GATE.outline((0, 1)).is_none());
        GATE.memory(false);
        assert!(until(Duration::from_secs(20), || complete() && GATE.bytes() == full), "fine again, it did not keep the list again ({} of {full} bytes)", GATE.bytes());
        stop(t);
    }

    // The store keeps within its budget: full, the warm-up stops, the
    // UI's most used characters kept.
    #[test]
    fn the_warm_up_stays_within_its_budget() {
        let _one = one();
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let budget = 256 << 10;
        reset(0, budget);
        let t = start(fonts);
        assert!(until(Duration::from_secs(20), complete), "it did not finish");
        let bytes = GATE.bytes();
        assert!(bytes <= budget && bytes > budget / 2, "{bytes} bytes kept of {budget}");
        let f = fonts.face(Shown { face: Face::Sans, han: Han::Sc });
        let first = parts()[0][0];
        assert!(GATE.outline((f as *const FontRef as usize, f.glyph_id(first).0)).is_some(), "the most used character is not kept");
        stop(t);
        assert!((WARM_MIN..=WARM_MAX).contains(&super::budget()));
    }

    // A page of characters never drawn, drawn with the outlines made
    // ahead: the drawing thread takes them from the store and parses none
    // of them, and the picture is byte for byte the one parsing drew.
    #[test]
    fn a_page_drawn_from_the_warm_up_is_the_same_and_parses_none() {
        let _one = one();
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        reset(QUIET_MS, usize::MAX);
        let (f, chars) = new_page(400, 8);
        let draw = || {
            canvas::release();
            let mut cv = Canvas::new(480, 640, 2.0, fonts);
            let before = canvas::outline_counts();
            paint::draw(&mut cv, &f, &mut State::default());
            let after = canvas::outline_counts();
            (cv.pm.data().to_vec(), after.0 - before.0, after.1 - before.1)
        };
        let (parsed_pic, _, parsed) = draw();
        warm_now(fonts, chars);
        let (ahead_pic, taken, parsed_ahead) = draw();
        assert!(parsed_pic == ahead_pic, "the outlines made ahead draw another picture");
        assert!(taken >= 150 && parsed - parsed_ahead == taken, "{taken} taken from the store; parsed {parsed} before, {parsed_ahead} with it");
        reset(QUIET_MS, super::budget());
    }

    // The list has the UI's characters: those of every zh-Hans and
    // zh-Hant catalog but a few added since scripts/warm-chars.py last
    // ran, and all of GB2312's level 1, none twice.
    #[test]
    fn the_warm_list_has_the_uis_characters() {
        fn catalogs(d: &std::path::Path, out: &mut Vec<std::path::PathBuf>) {
            let Ok(rd) = std::fs::read_dir(d) else { return };
            for e in rd.flatten() {
                let p = e.path();
                let name = e.file_name().to_string_lossy().to_string();
                if p.is_dir() && !matches!(name.as_str(), "vendor" | "target" | "node_modules" | "examples" | "build") && !name.starts_with('.') {
                    catalogs(&p, out);
                } else if d.ends_with("locale") && (name == "zh-Hans.json" || name == "zh-Hant.json") {
                    out.push(p);
                }
            }
        }
        let mut files = Vec::new();
        catalogs(std::path::Path::new(concat!(env!("CARGO_MANIFEST_DIR"), "/..")), &mut files);
        if files.is_empty() {
            eprintln!("no catalogs: skipped");
            return;
        }
        let list: Vec<char> = parts().concat();
        let set: std::collections::HashSet<char> = list.iter().copied().collect();
        assert_eq!(set.len(), list.len(), "a character twice");
        assert!(list.len() >= 3755 && parts()[0].len() > 1000, "{} characters, {} the UI's", list.len(), parts()[0].len());
        let han = |c: char| matches!(c as u32, 0x3400..=0x9fff | 0xf900..=0xfaff);
        let mut ui = std::collections::HashSet::new();
        for f in &files {
            let v: serde_json::Value = serde_json::from_str(&std::fs::read_to_string(f).unwrap()).unwrap();
            for s in v.as_object().into_iter().flatten().filter_map(|(_, s)| s.as_str()) {
                ui.extend(s.chars().filter(|&c| han(c)));
            }
        }
        let missing = ui.iter().filter(|c| !set.contains(c)).count();
        assert!(missing * 50 <= ui.len(), "{missing} of the catalogs' {} characters not in warm.txt: run scripts/warm-chars.py", ui.len());
    }

    fn stop(t: Option<std::thread::JoinHandle<()>>) {
        GATE.tell(|| GATE.stop.store(true, Ordering::Relaxed));
        if let Some(t) = t {
            t.join().unwrap();
        }
        reset(QUIET_MS, budget());
    }

    fn fonts() -> Option<&'static Fonts> {
        Fonts::load().ok().map(|f| &*Box::leak(Box::new(f)))
    }

    fn outlined() -> u64 {
        GATE.outlined.load(Ordering::Relaxed)
    }

    /// Polls until f holds, at most for d.
    fn until(d: Duration, f: impl Fn() -> bool) -> bool {
        let end = Instant::now() + d;
        while Instant::now() < end {
            if f() {
                return true;
            }
            std::thread::sleep(Duration::from_millis(2));
        }
        f()
    }

    fn page(screen: &str, rows: &[String]) -> Frame {
        let body: Vec<_> = rows.iter().map(|t| serde_json::json!({"kind": "item", "title": t})).collect();
        serde_json::from_value(serde_json::json!({"t": "frame", "screen": screen, "theme": "light", "title": "Kario", "body": body})).unwrap()
    }

    /// A list page of the characters past the UI's, from the n-th: rows of
    /// a title of 12 and a subtitle of 16 (7 rows show at 480x640@2, 8 at
    /// 1080x2340@4.5); and the characters.
    fn new_page(n: usize, rows: usize) -> (Frame, Vec<char>) {
        let chars = parts()[1][n..n + rows * 28].to_vec();
        let body: Vec<_> = chars.chunks(28).map(|c| serde_json::json!({"kind": "item", "title": c[..12].iter().collect::<String>(), "subtitle": c[12..].iter().collect::<String>()})).collect();
        (serde_json::from_value(serde_json::json!({"t": "frame", "screen": "t/new", "theme": "light", "title": "Kario", "body": body})).unwrap(), chars)
    }

    /// Typing in a message: the pinyin "n" and its candidates (U+4F60 ...).
    fn candidates(with: bool) -> Frame {
        let mut v = serde_json::json!({"t": "frame", "screen": "t/msg", "theme": "light", "title": "Messages", "body": [{"kind": "item", "title": "Ada"}, {"kind": "item", "title": "Hello"}]});
        if with {
            let c = ["\u{4f60}", "\u{5e74}", "\u{80fd}", "\u{5973}", "\u{90a3}", "\u{5462}", "\u{5185}", "\u{96be}", "\u{62ff}", "\u{54ea}"];
            v["ime"] = serde_json::json!([{"items": ["n"]}, {"items": c, "sel": 0, "active": true, "numbered": true, "more": true}]);
        }
        serde_json::from_value(v).unwrap()
    }

    /// One frame on the live display's way (recorded, the damage painted),
    /// in ms; and the screen.
    fn shown(layers: &mut Layers, st: &mut State, f: &Frame, s: f32, fonts: &'static Fonts) -> (f64, Vec<u8>) {
        let (w, h) = (layers.screen().width(), layers.screen().height());
        let t0 = Instant::now();
        let mut cv = Canvas::recording(w, h, s, fonts);
        cv.refill(layers.reuse());
        paint::draw(&mut cv, f, st);
        layers.update(cv.take(), s);
        (t0.elapsed().as_secs_f64() * 1000.0, layers.screen().data().to_vec())
    }

    /// Outlines chars in the forms' regular face now, on this thread.
    pub fn warm_now(fonts: &'static Fonts, chars: impl IntoIterator<Item = char>) {
        let f = fonts.face(Shown { face: Face::Sans, han: Han::Sc });
        for ch in chars {
            assert!(GATE.outline_one(f, ch), "the store full");
        }
    }

    fn median(mut v: Vec<f64>) -> f64 {
        v.sort_by(f64::total_cmp);
        v[v.len() / 2]
    }

    // `cargo test --release first_use_bench -- --ignored --nocapture`: a
    // page of about 200 characters not drawn before, and the candidates of the
    // first key typed, on the live display's way at the bar phone's
    // 480x640@2 and the 6T's 1080x2340@4.5: the first time, the same again,
    // and the first time with the outlines made ahead; then what the whole
    // warm-up takes, in time and bytes (37-motion.md §2.14).
    #[test]
    #[ignore]
    fn first_use_bench() {
        let _one = one();
        let fonts = fonts().expect("fonts");
        reset(QUIET_MS, usize::MAX);
        let (a, new) = new_page(0, 8);
        let b = page("t/latin", &(0..20).map(|i| format!("Row {i} of the list")).collect::<Vec<_>>());
        for (w, h, s) in [(480, 640, 2.0), (1080, 2340, 4.5)] {
            let mut st = State::default();
            let mut layers = Layers::new(w, h, fonts);
            let (mut cold, mut again, mut warm, mut c_cold, mut c_again, mut c_warm) = (vec![], vec![], vec![], vec![], vec![], vec![]);
            let mut fresh = 0;
            for _ in 0..9 {
                canvas::release();
                GATE.drop_all();
                shown(&mut layers, &mut st, &b, s, fonts);
                let parsed = canvas::outline_counts().1;
                let (t, first) = shown(&mut layers, &mut st, &a, s, fonts);
                fresh = canvas::outline_counts().1 - parsed;
                cold.push(t);
                shown(&mut layers, &mut st, &b, s, fonts);
                let (t, second) = shown(&mut layers, &mut st, &a, s, fonts);
                again.push(t);
                assert!(first == second);
                canvas::release();
                warm_now(fonts, new.iter().copied());
                shown(&mut layers, &mut st, &b, s, fonts);
                let (t, ahead) = shown(&mut layers, &mut st, &a, s, fonts);
                warm.push(t);
                assert!(first == ahead, "the outlines made ahead draw what parsing did");

                canvas::release();
                GATE.drop_all();
                shown(&mut layers, &mut st, &candidates(false), s, fonts);
                c_cold.push(shown(&mut layers, &mut st, &candidates(true), s, fonts).0);
                shown(&mut layers, &mut st, &candidates(false), s, fonts);
                c_again.push(shown(&mut layers, &mut st, &candidates(true), s, fonts).0);
                canvas::release();
                shown(&mut layers, &mut st, &candidates(false), s, fonts);
                warm_now(fonts, candidates(true).ime[1].items.concat().chars());
                c_warm.push(shown(&mut layers, &mut st, &candidates(true), s, fonts).0);
            }
            println!(
                "first_use_bench {w}x{h}@{s}: a page of {fresh} glyphs not drawn before: first {:.2} ms, again {:.2} ms, first with outlines ahead {:.2} ms; the first candidates: first {:.2} ms, again {:.2} ms, ahead {:.2} ms (medians of 9)",
                median(cold),
                median(again),
                median(warm),
                median(c_cold),
                median(c_again),
                median(c_warm)
            );
        }
        GATE.drop_all();
        let t0 = Instant::now();
        let mut n = 0;
        for (face, chars) in jobs() {
            let f = fonts.face(Shown { face, han: Han::Sc });
            for ch in chars {
                assert!(GATE.outline_one(f, ch));
                n += 1;
            }
        }
        let took = t0.elapsed().as_secs_f64() * 1000.0;
        println!("first_use_bench: the whole warm-up, {n} glyphs: {took:.1} ms on one thread, {} KB kept ({} entries)", GATE.bytes() / 1024, GATE.kept.load(Ordering::Relaxed));
        reset(QUIET_MS, budget());
    }
}
