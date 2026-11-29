// phone-paint is our own renderer for the renderer slot (phone.frame/1,
// 23-renderer-protocol.md), written without Slint: tiny-skia for shapes and
// images, ab_glyph for text. Headless (--headless) it draws on request and
// writes PNG snapshots; otherwise it drives the panel through DRM/KMS and
// reads the keyboards through evdev.

mod bench;
mod canvas;
mod design;
mod frame;
mod gbm;
mod gpu;
mod i18n;
mod input;
mod keygate;
mod kms;
mod layers;
mod lid;
mod look;
mod motion;
mod node;
mod pace;
mod paint;
mod perf;
mod play;
mod raster;
mod scan;
mod seccomp;
mod skin;
mod sound_switch;
mod surfaces;
mod timing;
mod touch;

use std::collections::VecDeque;
use std::io::{BufRead, Write};
use std::sync::mpsc;
use std::time::{Duration, Instant};

use serde::Deserialize;

use input::Event;

const PROTO: &str = "phone.frame/1";

#[derive(Deserialize)]
struct Msg {
    t: String,
    #[serde(default)]
    name: String,
    #[serde(default)]
    proto: String,
    #[serde(default)]
    device: Option<frame::Device>,
    #[serde(default)]
    echo: bool,
    /// The side channel's file descriptor (hello): media surfaces.
    #[serde(default)]
    side_fd: Option<i32>,
    /// power: the panel on or off.
    #[serde(default)]
    on: Option<bool>,
    /// hello: say what each frame took ("drawn"), for the performance
    /// timeline; headless only.
    #[serde(default)]
    timing: bool,
    /// rate: the refresh rate phone-displayd chose.
    #[serde(default)]
    hz: u32,
    /// hello: the file the numbers of perf.rs go to, when asked ("stats")
    /// and at the end.
    #[serde(default)]
    stats: String,
    /// touch (headless): a finger's phase and where it is (logical pixels).
    #[serde(default)]
    phase: String,
    #[serde(default)]
    x: f32,
    #[serde(default)]
    y: f32,
}

/// A touch on the frame for the Shell (23-renderer-protocol.md §3): the
/// finger's phase and where it is, in logical pixels of the frame (a tenth
/// of one is enough), at its coming down what is under it, and the
/// touchscreen's number in "input" (dev; 0, none: played, not a device's).
fn touch_msg(dev: u32, phase: &str, x: f32, y: f32, hit: Option<&paint::Hit>) -> serde_json::Value {
    let tenth = |v: f32| (v * 10.0).round() / 10.0;
    let mut m = serde_json::json!({"t": "touch", "phase": phase, "x": tenth(x), "y": tenth(y)});
    if let Some(h) = hit {
        m["hit"] = h.json();
    }
    if dev != 0 {
        m["dev"] = dev.into();
    }
    m
}

/// The finger the Shell was told of on each touchscreen (its number), where
/// it was last said to be (logical pixels). Each is followed on its own: the
/// Shell drops the touches of one plugged in while the phone is locked,
/// and its finger must not end or hide the phone's own.
type Touching = std::collections::BTreeMap<u32, (f32, f32)>;

/// What the Shell is told of touchscreen dev's report at (x, y), logical
/// pixels of the frame as drawn (Large text's too). Coming down, the finger
/// is on what state was last drawn with: in a scroll or a glide, the step
/// the panel shows. A dark panel takes no touch (the Shell lights the
/// screen for keys only), nor one under the magnifier, where what is under
/// the finger is not where the frame has it (takes).
fn touched(dev: u32, phase: touch::Phase, x: f32, y: f32, takes: bool, state: &paint::State, touching: &mut Touching) -> Option<serde_json::Value> {
    match phase {
        touch::Phase::Down if takes => {
            touching.insert(dev, (x, y));
            Some(touch_msg(dev, phase.name(), x, y, Some(&paint::hit(state, x, y))))
        }
        // At most one a logical pixel the finger moves.
        touch::Phase::Move if touching.get(&dev).is_some_and(|&(lx, ly)| (x - lx).abs() >= 1.0 || (y - ly).abs() >= 1.0) => {
            touching.insert(dev, (x, y));
            Some(touch_msg(dev, phase.name(), x, y, None))
        }
        touch::Phase::Up | touch::Phase::Cancel if touching.remove(&dev).is_some() => Some(touch_msg(dev, phase.name(), x, y, None)),
        _ => None,
    }
}

fn proto_major(p: &str) -> Option<u32> {
    p.strip_prefix("phone.frame/")?.split('.').next()?.parse().ok()
}

fn send(v: &serde_json::Value) {
    let mut out = std::io::stdout().lock();
    let _ = writeln!(out, "{v}");
    let _ = out.flush();
}

/// The frame's scale: Settings › Large text draws everything bigger on the same panel.
fn zoomed(scale: f32, f: &frame::Frame) -> f32 {
    if f.zoom > 0.0 { scale * f.zoom } else { scale }
}

/// The mouse pointer, in panel pixels: shown from the first move until a
/// key is typed. While shown, the frame under it is kept so that moving it
/// redraws only the arrow, at most once a period of the panel.
struct Pointer {
    x: f32,
    y: f32,
    shown: bool,
    under: Option<tiny_skia::Pixmap>,
    drawn: Instant,
    due: bool,
}

/// How much sooner than steps took lately the next is drawn: the loop wakes
/// a little late, and a step can take longer than the last.
const STEP_LEAD: Duration = Duration::from_millis(2);

/// A transition on the panel (37-motion.md §3), stepped from the loop a
/// period at a time while messages keep coming in; a frame drawn meanwhile
/// becomes its new picture, or takes over from it (`Renderer::show_frame`).
struct Run {
    plan: motion::Plan,
    progress: motion::Progress,
    /// The screen it leaves (Back to that turns it round), and the panel
    /// of the frame before it (a menu sinking).
    from: String,
    before: Option<(motion::Panel, f32, bool)>,
    /// On the CPU path the old picture, what the steps take of the two
    /// pictures unchanged (`motion::Plan::made`), and the step last drawn;
    /// on the GPU the old picture is `gpu::Pic::Kept`.
    old: Option<tiny_skia::Pixmap>,
    made: Vec<u8>,
    out: Option<tiny_skia::Pixmap>,
    /// What the next step hands over: the rows its steps change, then what
    /// a frame it carried changed beside them; whether none of it is on the
    /// panel yet, and whether the next is compared whole (the first, or one
    /// after a frame that changed the plan).
    damage: Vec<kms::Rect>,
    first: bool,
    whole: bool,
}

/// The pictures a transition kept: the three a CPU one has.
const SPARE: usize = 3;

/// Memory for a picture of len bytes, a transition's left where one is
/// that size; what it had in it is still there.
fn spare(spare: &mut Vec<Vec<u8>>, len: usize) -> Vec<u8> {
    spare.retain(|b| b.capacity() >= len);
    spare.pop().unwrap_or_else(|| Vec::with_capacity(len))
}

/// A picture the size of `like`, in spare memory: a copy of it if `copy`,
/// else whatever was there (a step writes every pixel).
fn spare_pixmap(sp: &mut Vec<Vec<u8>>, like: &tiny_skia::Pixmap, copy: bool) -> tiny_skia::Pixmap {
    let mut b = spare(sp, like.data().len());
    if copy || b.len() != like.data().len() {
        b.clear();
        b.extend_from_slice(like.data());
    }
    tiny_skia::IntSize::from_wh(like.width(), like.height()).and_then(|size| tiny_skia::Pixmap::from_vec(b, size)).unwrap_or_else(|| like.clone())
}

impl Run {
    /// Its pictures' memory, for the next (`Renderer::spare`).
    fn leave(self, sp: &mut Vec<Vec<u8>>) {
        let pics = [self.old, self.out].into_iter().flatten().map(|p| p.take());
        for b in pics.chain([self.made]).filter(|b| b.capacity() > 0) {
            if sp.len() < SPARE {
                sp.push(b);
            }
        }
    }
}

/// Puts the frame just drawn on the panel, with the pointer over it when
/// shown; `changed`: where it differs from the picture on the panel, if
/// known; `moved`: a transition's steps were on the panel (its frame,
/// composed already, goes back on). With the GPU the layers are composed
/// first; if that fails, the CPU path takes the panel back for good and
/// true says the frame must be drawn again.
#[allow(clippy::too_many_arguments)]
fn present(d: &mut kms::Display, gpu: &mut Option<gpu::Gpu>, layers: &mut layers::Layers, changed: Option<&[kms::Rect]>, s: f32, fonts: &'static canvas::Fonts, p: &mut Pointer, moved: bool) -> bool {
    p.under = None;
    if let Some(g) = gpu.as_mut() {
        let res = (|| -> Result<(), String> {
            let fresh = g.compose(layers)?;
            if fresh || moved || p.shown || g.restyled() {
                show_gpu(d, g, g.shown(), s, fonts, p)?;
            }
            Ok(())
        })();
        return res.is_err_and(|e| give_up(d, gpu, layers, fonts, e));
    }
    show_cpu(d, layers.screen(), changed, s, fonts, p);
    false
}

/// A picture onto the panel through the dumb buffers, with the pointer
/// over it when shown (the picture kept under it for `repoint`).
fn show_cpu(d: &mut kms::Display, pm: &tiny_skia::Pixmap, changed: Option<&[kms::Rect]>, s: f32, fonts: &'static canvas::Fonts, p: &mut Pointer) {
    p.under = None;
    if !p.shown {
        d.show(pm, changed);
        return;
    }
    p.under = Some(pm.clone());
    let mut cv = canvas::Canvas::over(pm.clone(), s, fonts);
    paint::pointer(&mut cv, p.x / s, p.y / s);
    (p.drawn, p.due) = (Instant::now(), false);
    d.show(&cv.pm, None);
}

/// The pointer on a picture of its own, its tip PAD pixels in, for the GPU
/// to lay over the screen; and where that picture's corner goes.
fn arrow(p: &Pointer, s: f32, fonts: &'static canvas::Fonts) -> Option<(tiny_skia::Pixmap, (i32, i32))> {
    const PAD: f32 = 4.0;
    let pm = tiny_skia::Pixmap::new((13.0 * s + 2.0 * PAD).ceil() as u32, (20.0 * s + 2.0 * PAD).ceil() as u32)?;
    let mut cv = canvas::Canvas::over(pm, s, fonts);
    paint::pointer(&mut cv, PAD / s, PAD / s);
    Some((cv.pm, ((p.x - PAD).round() as i32, (p.y - PAD).round() as i32)))
}

/// A GPU screen picture onto the panel, with the pointer when shown.
fn show_gpu(d: &mut kms::Display, g: &mut gpu::Gpu, which: gpu::Pic, s: f32, fonts: &'static canvas::Fonts, p: &mut Pointer) -> Result<(), String> {
    let pointer = if p.shown { arrow(p, s, fonts) } else { None };
    if p.shown {
        (p.drawn, p.due) = (Instant::now(), false);
    }
    g.show(d, which, pointer.as_ref().map(|(pm, at)| gpu::Arrow { pm, at: *at }))
}

/// The GPU failed on the way: the panel goes back to the dumb buffers and
/// the CPU path, the layers start again (the next frame is drawn whole).
fn give_up(d: &mut kms::Display, gpu: &mut Option<gpu::Gpu>, layers: &mut layers::Layers, fonts: &'static canvas::Fonts, e: String) -> bool {
    eprintln!("phone-paint: gpu: {e}; drawing on the CPU from now on");
    if let Some(g) = gpu.take() {
        g.close(d);
    }
    let (w, h) = layers.size();
    *layers = layers::Layers::new(w, h, fonts);
    true
}

/// The magnifier's picture of a frame (Settings › Accessibility), None
/// while it is off: the frame drawn again zoomed (its text sharp at the
/// zoomed scale, not a picture scaled up) and cut around the focus. live:
/// for the panel (secure pictures shown), else a snapshot.
#[allow(clippy::too_many_arguments)]
fn magnified(width: u32, height: u32, s: f32, fonts: &'static canvas::Fonts, f: &frame::Frame, st: &mut paint::State, live: bool) -> Option<tiny_skia::Pixmap> {
    let z = look::Look::of(f).zoom;
    if z <= 0.0 {
        return None;
    }
    let mut cv = canvas::Canvas::new((width as f32 * z).round() as u32, (height as f32 * z).round() as u32, s * z, fonts);
    cv.mask_secure = !live;
    paint::draw(&mut cv, f, st);
    Some(look::crop(&cv.pm, look::window((width, height), s, z, cv.focus_box), width, height))
}

/// What the panel shows of a frame drawn as pm: pm itself (None), or with
/// Settings › Accessibility's magnifier or colour filters on, the
/// magnifier's picture (`magnified`), recoloured.
#[allow(clippy::too_many_arguments)]
fn looked(pm: &tiny_skia::Pixmap, width: u32, height: u32, s: f32, fonts: &'static canvas::Fonts, f: &frame::Frame, st: &mut paint::State, live: bool) -> Option<tiny_skia::Pixmap> {
    let look = look::Look::of(f);
    if look.plain() {
        return None;
    }
    let mut out = magnified(width, height, s, fonts, f, st, live).unwrap_or_else(|| pm.clone());
    look.filter(&mut out);
    Some(out)
}

/// The look of the frame just drawn for the panel: on the CPU path the
/// picture to show instead of the layers' screen (`looked`); on the GPU
/// path none, the GPU being given the colour filters (its present pass
/// applies them) and the magnifier's picture (shown in place of the
/// composed screen).
#[allow(clippy::too_many_arguments)]
fn looks(gpu: &mut Option<gpu::Gpu>, layers: &layers::Layers, width: u32, height: u32, s: f32, fonts: &'static canvas::Fonts, f: &frame::Frame, st: &mut paint::State) -> Result<Option<tiny_skia::Pixmap>, String> {
    let Some(g) = gpu.as_mut() else { return Ok(looked(layers.screen(), width, height, s, fonts, f, st, true)) };
    g.set_look(look::Look::of(f));
    match magnified(width, height, s, fonts, f, st, true) {
        Some(pm) => g.put_zoomed(&pm)?,
        None => g.drop_zoom(),
    }
    Ok(None)
}

/// Puts the frame just drawn (`redraw`, `changed`) on the panel as
/// `present` does, through Settings › Accessibility's look when one is on;
/// `moved` as `present` (the frame differs from the step on the panel, not
/// from the frame before); true as `present`.
#[allow(clippy::too_many_arguments)]
fn show(d: &mut kms::Display, gpu: &mut Option<gpu::Gpu>, layers: &mut layers::Layers, changed: &[kms::Rect], moved: bool, width: u32, height: u32, s: f32, fonts: &'static canvas::Fonts, f: &frame::Frame, st: &mut paint::State, p: &mut Pointer) -> bool {
    match looks(gpu, layers, width, height, s, fonts, f, st) {
        Ok(Some(out)) => {
            show_cpu(d, &out, None, s, fonts, p);
            false
        }
        Ok(None) => present(d, gpu, layers, (!moved).then_some(changed), s, fonts, p, moved),
        Err(e) => give_up(d, gpu, layers, fonts, e),
    }
}

/// Draws the current frame on the live display: recorded, then painted
/// where it differs from the one before (layers.rs). Returns where the
/// screen changed.
fn redraw(layers: &mut layers::Layers, width: u32, height: u32, s: f32, fonts: &'static canvas::Fonts, f: &frame::Frame, st: &mut paint::State) -> Vec<kms::Rect> {
    let mut cv = canvas::Canvas::recording(width, height, s, fonts);
    cv.mask_secure = false;
    paint::draw(&mut cv, f, st);
    let px = |v: i32| v.max(0) as usize;
    layers.update(cv.take(), s).screen.iter().map(|r| kms::Rect { x0: px(r.x0), y0: px(r.y0), x1: px(r.x1), y1: px(r.y1) }).collect()
}

/// What the shell sent and the keyboards reported, in order: the events
/// put aside while frames or "power"s were gathered come first.
struct Inbox {
    rx: mpsc::Receiver<Event>,
    held: VecDeque<Event>,
}

impl Inbox {
    /// The next event waiting, if one is.
    fn queued(&mut self) -> Option<Event> {
        self.held.pop_front().or_else(|| self.rx.try_recv().ok())
    }

    /// The "power" messages waiting behind one just taken (to turn the
    /// panel to `on`): the panel goes the way the last of them says, now,
    /// and is not turned back and forth (the Shell asks for one change at a
    /// time, but a renderer gets no say in who drives it). The rest keeps
    /// its order. The panel's state and how many it took.
    fn powers(&mut self, mut on: bool) -> (bool, usize) {
        while let Ok(ev) = self.rx.try_recv() {
            self.held.push_back(ev);
        }
        let mut n = 0;
        let mut rest = VecDeque::with_capacity(self.held.len());
        for ev in self.held.drain(..) {
            match &ev {
                Event::Line(l) if l.contains("\"power\"") => match serde_json::from_str::<Msg>(l) {
                    Ok(m) if m.t == "power" => {
                        on = m.on.unwrap_or(true);
                        n += 1;
                    }
                    _ => rest.push_back(ev),
                },
                _ => rest.push_back(ev),
            }
        }
        self.held = rest;
        (on, n)
    }

    /// The frames and patches waiting right behind one just taken, merged
    /// into doc: drawn as one, since the panel would not show them all.
    /// Stops at anything else, which stays first. How many it merged.
    fn frames(&mut self, doc: &mut serde_json::Value, mut dump: Option<&mut std::fs::File>, marks: &mut Marks) -> u64 {
        let mut n = 0;
        while let Some(next) = self.queued() {
            let frame = match &next {
                Event::Line(l) => serde_json::from_str::<serde_json::Value>(l).ok().filter(|v| matches!(v["t"].as_str(), Some("frame" | "patch"))),
                _ => None,
            };
            let Some(v) = frame else {
                self.held.push_front(next);
                return n;
            };
            let t = v["t"].as_str().unwrap_or_default().to_string();
            take_frame(doc, &t, v, dump.as_deref_mut(), marks);
            n += 1;
        }
        n
    }
}

/// The shell's "rate": the panel goes to the mode of hz where it has one,
/// and motion follows; the answer is the rate the panel runs at.
fn set_rate(display: Option<&mut kms::Display>, pace: &mut pace::Pace, timing: Option<&mut timing::Timing>, hz: u32, out: fn(&serde_json::Value)) {
    if !pace.set(hz) {
        return;
    }
    if let Some(t) = timing {
        t.set_rate(hz);
    }
    let (got, err) = match display {
        Some(d) => match d.set_rate(hz) {
            Ok(r) => (r, String::new()),
            Err(e) => (d.rate(), e),
        },
        None => (hz, String::new()),
    };
    if got != hz {
        pace.set(got);
    }
    out(&serde_json::json!({"t": "rate", "hz": got, "err": err}));
}

/// Step times, in ms: the draws (recording and painting the damage) and
/// the share of the screen they painted, the transition steps (composing),
/// the hand-overs to the panel (copying into the scan-out buffer, asking
/// for the flip), the waits before them (for the flip before, or a period
/// of the panel), the gaps between frames shown, and how many of those
/// were later than a period and a half of the rate the panel ran at.
#[derive(Default)]
struct Times {
    draws: Vec<f32>,
    painted: Vec<f32>,
    steps: Vec<f32>,
    shown: Vec<f32>,
    waits: Vec<f32>,
    gaps: Vec<f32>,
    late: usize,
}

impl Times {
    fn add(&mut self, o: &Times) {
        for (a, b) in [(&mut self.draws, &o.draws), (&mut self.painted, &o.painted), (&mut self.steps, &o.steps), (&mut self.shown, &o.shown), (&mut self.waits, &o.waits), (&mut self.gaps, &o.gaps)] {
            a.extend_from_slice(b);
        }
        self.late += o.late;
    }

    fn summary(&self) -> String {
        let q = quantile;
        format!(
            "{} draws (p50 {:.1} ms, p95 {:.1} ms, max {:.1} ms, p50 {:.0}% of the screen painted), {} transition steps (p50 {:.1} ms, p95 {:.1} ms), {} frames handed over (p50 {:.1} ms, p95 {:.1} ms; waiting before them p50 {:.1} ms, p95 {:.1} ms), a frame every p50 {:.1} ms, p95 {:.1} ms, {} later than a frame and a half",
            self.draws.len(),
            q(&self.draws, 0.5),
            q(&self.draws, 0.95),
            q(&self.draws, 1.0),
            q(&self.painted, 0.5),
            self.steps.len(),
            q(&self.steps, 0.5),
            q(&self.steps, 0.95),
            self.shown.len(),
            q(&self.shown, 0.5),
            q(&self.shown, 0.95),
            q(&self.waits, 0.5),
            q(&self.waits, 0.95),
            q(&self.gaps, 0.5),
            q(&self.gaps, 0.95),
            self.late,
        )
    }
}

fn quantile(v: &[f32], p: f32) -> f32 {
    let mut s = v.to_vec();
    s.sort_by(|a, b| a.total_cmp(b));
    s.get(((s.len() as f32 - 1.0) * p).round() as usize).copied().unwrap_or(0.0)
}

/// Whether a frame shown `gap` after the one before came a frame late on
/// a panel whose frames last `period` (60 Hz: later than 25 ms).
fn late(gap: Duration, period: Duration) -> bool {
    gap > period * 3 / 2
}

/// What the live display's motion costs (37-motion.md §5): with
/// PHONE_PAINT_TRACE set, a line on stderr after each burst of motion
/// (the frames until it settles), with the sums of every frame so far, and
/// of the frames due to a timer alone (the cursor, a spinner, the charging
/// battery, an overlay's phase); with PHONE_PAINT_STEPS=<file>, each frame
/// a line there as the headless renderer writes them (timing.rs), with the
/// hand-overs and the gaps.
struct Trace {
    on: bool,
    out: Option<std::fs::File>,
    burst: Times,
    all: Times,
    ticks: Times,
    last: Option<Instant>,
    /// When the frame (or an animation's step) to hand over next was drawn.
    drawn_at: Option<Instant>,
    /// The panel's page flips so far: asked for, completed.
    flips: (u64, u64),
    /// Always on: the gate's numbers (perf.rs); the panel's frames put
    /// when last looked at.
    perf: perf::Perf,
    puts: u64,
}

fn ms(d: Duration) -> f32 {
    d.as_secs_f32() * 1000.0
}

/// A burst's PHONE_PAINT_STEPS line on a panel, with its page flips so far
/// (asked for, completed).
fn steps_line(b: &Times, flips: (u64, u64)) -> serde_json::Value {
    serde_json::json!({"draw": b.draws, "transition": b.steps, "present": b.shown, "gap": b.gaps, "flips": [flips.0, flips.1]})
}

impl Trace {
    /// Opened before the sandbox: the file is not reachable after it.
    fn new(live: bool) -> Trace {
        let out = std::env::var_os("PHONE_PAINT_STEPS").filter(|_| live).and_then(|p| std::fs::OpenOptions::new().create(true).append(true).open(p).ok());
        let mut perf = perf::Perf::new(&perf::INPUTS);
        if let Some(f) = std::env::var_os("PHONE_PAINT_INPUTS").and_then(|p| std::fs::OpenOptions::new().create(true).append(true).open(p).ok()) {
            perf.log_to(f);
        }
        Trace { on: std::env::var_os("PHONE_PAINT_TRACE").is_some(), out, burst: Times::default(), all: Times::default(), ticks: Times::default(), last: None, drawn_at: None, flips: (0, 0), perf, puts: 0 }
    }

    fn drawn(&mut self, t0: Instant, share: f32) {
        self.burst.draws.push(ms(t0.elapsed()));
        self.burst.painted.push(share * 100.0);
        self.perf.drew(t0.elapsed());
        self.drawn_at = Some(Instant::now());
    }

    fn step(&mut self, t0: Instant) {
        self.burst.steps.push(ms(t0.elapsed()));
        self.perf.drew(t0.elapsed());
    }

    /// A transition started (on) or ended.
    fn moving(&mut self, on: bool) {
        self.perf.moving(on, perf::mono());
    }

    /// A frame handed to the panel from t0 on; how long that waited (for
    /// the flip before, or a period).
    fn shown(&mut self, t0: Instant, d: &mut kms::Display) -> Duration {
        let now = Instant::now();
        let wait = d.waited();
        let h = d.hand;
        let from = h.from.max(t0);
        self.perf.hand(perf::Hand { drawn: perf::mono_of(self.drawn_at.take().unwrap_or(from)), from: perf::mono_of(from), wait: h.wait, submit: h.submit, until: perf::mono_of(now) });
        self.flips = (d.flips_asked, d.flips_done);
        self.burst.shown.push(ms(now.duration_since(t0).saturating_sub(wait)));
        self.burst.waits.push(ms(wait));
        // A transition's steps were handed over inside the frame's
        // present: its own hand-over is from the last of them.
        let from = self.last.map_or(t0, |l| l.max(t0));
        self.handed(now.duration_since(from).saturating_sub(wait), self.last.is_some(), d);
        if let Some(l) = self.last {
            let gap = now.duration_since(l);
            self.burst.gaps.push(ms(gap));
            self.burst.late += usize::from(late(gap, d.period()));
        }
        self.last = Some(now);
        wait
    }

    /// The burst is over.
    fn end(&mut self) {
        let b = std::mem::take(&mut self.burst);
        self.last = None;
        if b.draws.is_empty() {
            return;
        }
        if let Some(f) = self.out.as_mut() {
            let _ = writeln!(f, "{}", steps_line(&b, self.flips));
        }
        if !self.on {
            return;
        }
        self.all.add(&b);
        // A frame that set nothing moving goes into the sums only.
        if b.draws.len() > 1 || !b.steps.is_empty() {
            self.report(&format!("motion: {}", b.summary()));
        }
    }

    fn report(&self, what: &str) {
        let t = &self.ticks;
        eprintln!(
            "phone-paint: {what}; so far: {}; timer frames: {} draws (p50 {:.1} ms, p95 {:.1} ms), handed over p50 {:.1} ms, p95 {:.1} ms; {} page flips, {} completed",
            self.all.summary(),
            t.draws.len(),
            quantile(&t.draws, 0.5),
            quantile(&t.draws, 0.95),
            quantile(&t.shown, 0.5),
            quantile(&t.shown, 0.95),
            self.flips.0,
            self.flips.1,
        );
    }

    /// To perf.rs: the frame drawn last handed over in took, and, when
    /// it put one on the panel, where the inputs a frame named are now.
    fn handed(&mut self, took: Duration, cont: bool, d: &kms::Display) {
        let put = std::mem::replace(&mut self.puts, d.puts) != d.puts;
        let flip = d.put_flip.filter(|_| put);
        self.perf.handed(took, cont, flip);
        if put {
            self.perf.photon(flip.map_or(perf::Photon::At(perf::mono()), perf::Photon::Flip));
        }
    }

    /// A frame due to a timer alone, drawn from t0 and shown from t1; the
    /// sums every TICKS_REPORTED of them.
    fn tick(&mut self, t0: Instant, t1: Instant, d: &mut kms::Display) {
        let wait = d.waited();
        self.perf.drew(t1.duration_since(t0));
        self.handed(t1.elapsed().saturating_sub(wait), false, d);
        if !self.on {
            return;
        }
        self.flips = (d.flips_asked, d.flips_done);
        self.ticks.draws.push(ms(t1.duration_since(t0)));
        self.ticks.shown.push(ms(t1.elapsed().saturating_sub(wait)));
        if self.ticks.draws.len().is_multiple_of(TICKS_REPORTED) {
            self.report("timer frames");
        }
    }
}

/// About every two seconds of an overlay's phase running.
const TICKS_REPORTED: usize = 120;

/// Moves the arrow over the frame kept under it (with the GPU, over its
/// screen picture); true as `present`.
fn repoint(d: &mut kms::Display, gpu: &mut Option<gpu::Gpu>, layers: &mut layers::Layers, p: &mut Pointer, scale: f32, fonts: &'static canvas::Fonts) -> bool {
    if let Some(g) = gpu.as_mut() {
        let res = show_gpu(d, g, g.shown(), scale, fonts, p);
        (p.drawn, p.due) = (Instant::now(), false);
        return res.is_err_and(|e| give_up(d, gpu, layers, fonts, e));
    }
    let Some(under) = &p.under else { return false };
    let mut cv = canvas::Canvas::over(under.clone(), scale, fonts);
    if p.shown {
        paint::pointer(&mut cv, p.x / scale, p.y / scale);
    }
    d.show(&cv.pm, None);
    (p.drawn, p.due) = (Instant::now(), false);
    false
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    if let Some(i) = args.iter().position(|a| a == "--bench") {
        let size = args.iter().position(|a| a == "--size").and_then(|i| args.get(i + 1)).map_or("480x640@2", |s| s.as_str());
        if let Err(e) = bench::run(args.get(i + 1).map_or("", |s| s.as_str()), size) {
            eprintln!("phone-paint: bench: {e}");
            std::process::exit(2);
        }
        return;
    }
    // --stats [FILE...]: the summaries perf.rs wrote as a table, against
    // the gate (the device's own by default).
    if let Some(i) = args.iter().position(|a| a == "--stats") {
        let files = if args.len() > i + 1 { args[i + 1..].to_vec() } else { vec!["/run/phone/paint-stats.json".to_string()] };
        match perf::table(&files, &mut std::io::stdout()) {
            Ok(true) => return,
            Ok(false) => std::process::exit(1),
            Err(e) => {
                eprintln!("phone-paint: stats: {e}");
                std::process::exit(2);
            }
        }
    }
    let snap_dir = args.iter().position(|a| a == "--snap-dir").and_then(|i| args.get(i + 1).cloned()).unwrap_or_else(|| ".".into());
    // PHONE_PAINT_HEADLESS=1: the device mode's renderer without a panel, for
    // the gate's run on a machine with none (tools/perf/host.sh); paced and
    // vblank: the same through the live display's loop (below).
    let headless_env = std::env::var("PHONE_PAINT_HEADLESS").unwrap_or_default();
    let headless = args.iter().any(|a| a == "--headless") || matches!(headless_env.as_str(), "1" | "paced" | "vblank");
    // --skin: every snapshot also as <name>.skin.png inside a phone body.
    let skin = args.iter().any(|a| a == "--skin");
    let mut first = String::new();
    let hello: Option<Msg> = std::io::stdin().lock().read_line(&mut first).ok().and_then(|_| serde_json::from_str(&first).ok());
    let shell_proto = hello.as_ref().map(|m| m.proto.clone()).unwrap_or_default();
    if proto_major(&shell_proto) != proto_major(PROTO) {
        eprintln!("phone-paint: the shell speaks {shell_proto:?}, this renderer {PROTO}");
        std::process::exit(3);
    }
    let side_fd = hello.as_ref().and_then(|m| m.side_fd);
    let stats_path = hello.as_ref().map(|m| m.stats.clone()).unwrap_or_default();
    // PHONE_PAINT_HEADLESS=paced: the renderer the Shell gives a stats file
    // (the gate's) shows its frames on a panel of no device, a period of
    // its rate apart, through the live display's loop (kms::Display::paced),
    // drawing on the CPU; the Shell's snapshot renderers stay headless.
    // vblank: the same, page flips completing at the panel's next vertical
    // blank (kms::Display::flipping).
    let paced = matches!(headless_env.as_str(), "paced" | "vblank") && !args.iter().any(|a| a == "--headless") && !stats_path.is_empty();
    let report = headless && !paced && hello.as_ref().is_some_and(|m| m.timing);
    let dev = hello.and_then(|m| m.device).unwrap_or_default();
    let (mut width, mut height, mut scale) = if dev.width > 0 { (dev.width, dev.height, dev.scale) } else { (480, 640, 2.0) };
    // PHONE_PAINT_TARGET=480x640[@2]: a product's screen drawn at its own
    // size in the middle of a bigger panel (the 6T's), the frames costing
    // what they would there (39-oneplus-6t.md §8.1).
    let target = std::env::var("PHONE_PAINT_TARGET").ok().and_then(|v| target_size(&v));
    if let Some(t) = target.filter(|_| headless) {
        (width, height, scale) = t;
    }
    // Before any thread and before the panel: the input opener is forked
    // from this process (input::start).
    let mut inputs = None;
    if !headless {
        let named = input::Named { sound_switch: dev.sound_switch.clone(), lid: dev.lid.clone() };
        match input::start(dev.keymap.keys().copied().collect(), dev.touch, named) {
            Ok(sock) => inputs = Some(sock),
            Err(e) => eprintln!("phone-paint: input: {e}"),
        }
    }
    // On the device the panel's mode decides the size, not the profile.
    let mut display = None;
    if !headless {
        match kms::Display::open() {
            Ok(mut d) => {
                let fits = target.filter(|&(w, h, _)| w <= d.width && h <= d.height);
                if target.is_some() && fits.is_none() {
                    eprintln!("phone-paint: PHONE_PAINT_TARGET is bigger than the {}x{} panel; left out", d.width, d.height);
                }
                if let Some((w, h, s)) = fits {
                    (width, height, scale) = (w, h, s);
                    d.origin = kms::letterbox((d.width, d.height), (w, h)).unwrap_or((0, 0));
                } else if dev.width > 0 && d.sideways(dev.width, dev.height) {
                    // A portrait panel in a landscape phone (24-sku-framework.md):
                    // drawn at the device's size, turned onto the panel.
                    d.rotated = true;
                } else if let Some(o) = kms::letterbox((d.width, d.height), (dev.width, dev.height)) {
                    // A monitor bigger than the device's screen: the device's
                    // screen in its middle (24-sku-framework.md §4).
                    d.origin = o;
                } else {
                    (width, height) = (d.width, d.height);
                }
                display = Some(d);
            }
            Err(e) => {
                eprintln!("phone-paint: display: {e}");
                std::process::exit(5);
            }
        }
    }
    let fonts: &'static canvas::Fonts = match canvas::Fonts::load() {
        Ok(f) => Box::leak(Box::new(f)),
        Err(e) => {
            eprintln!("phone-paint: {e}");
            std::process::exit(4);
        }
    };
    let mut features = if headless { vec!["snap", "images", "patch", "layout", "power", "timing", "phase", "rate", "touch", "pattern"] } else { vec!["kms", "keys", "images", "patch", "anim", "layout", "power", "mouse", "pointer", "phase", "rate", "pattern"] };
    if paced {
        display = if headless_env == "vblank" { kms::Display::flipping(width, height) } else { kms::Display::paced(width, height) };
        features.retain(|&f| f != "timing");
    }
    // Where the frame is on the panel, for a touchscreen's readings.
    let touch_place = display.as_ref().filter(|_| dev.touch && inputs.is_some()).map(|d| touch::Place { panel: (d.width, d.height), origin: d.origin, rotated: d.rotated, frame: (width, height) });
    if touch_place.is_some() {
        features.push("touch");
    }
    // The lid is reported (lid.rs): without this the shell counts it open.
    if inputs.is_some() && !dev.lid.is_empty() {
        features.push("lid");
    }
    // Inputs carry ids and frames name those they show (perf.rs).
    features.push("latency");
    // An overlay's code to type elsewhere is drawn large (paint.rs).
    features.push("digits");
    if let Some(fd) = side_fd {
        surfaces::listen(fd);
        features.push("shm");
    }
    // PHONE_PAINT_DUMP: every frame as merged, a line each, for --bench.
    let dump = std::env::var_os("PHONE_PAINT_DUMP").and_then(|p| std::fs::OpenOptions::new().create(true).append(true).open(p).ok());
    // PHONE_PAINT_STEPS or the hello's timing (headless): the live display's
    // steps timed (timing.rs).
    let steps_file = std::env::var_os("PHONE_PAINT_STEPS").filter(|_| display.is_none());
    // PHONE_PAINT_PLAY: the gate's run (play.rs); headless, its frames are
    // drawn as the panel would. Only the renderer the Shell gives a stats
    // file plays it: the Shell's snapshot renderers inherit its environment.
    let mut play_state = serde_json::Value::Null;
    let play = match std::env::var_os("PHONE_PAINT_PLAY").filter(|_| !stats_path.is_empty()).map(|p| play::Play::load(&p)) {
        Some(Ok(p)) => Some(p),
        Some(Err(e)) => {
            eprintln!("phone-paint: play: {e}");
            play_state = serde_json::json!({"state": "failed", "line": 0, "error": e});
            None
        }
        None => None,
    };
    let timing = if display.is_none() && (steps_file.is_some() || report || play.is_some()) { timing::Timing::open(steps_file.as_deref(), width, height, scale, fonts) } else { None };
    // On a panel: what its motion costs (PHONE_PAINT_TRACE, PHONE_PAINT_STEPS);
    // the gate's numbers, to hello's file (opened before the sandbox).
    let trace = Trace::new(display.is_some());
    let stats_out = perf::Out::open(Some(&stats_path));
    let panel = display.as_ref().map(|d| (if !paced { "kms" } else if headless_env == "vblank" { "vblank" } else { "paced" }, (d.width, d.height)));
    // The GPU path asked for (PHONE_PAINT_GPU, else the board's) and, where
    // the display's device cannot render, the GPU's render node (node.rs),
    // found and opened like the card before the sandbox.
    let ask = if paced { gpu::Ask::Cpu } else { gpu::Ask::choose(std::env::var("PHONE_PAINT_GPU").ok().as_deref(), &dev.gpu) };
    let card = display.as_ref().filter(|_| ask != gpu::Ask::Cpu).and_then(|d| d.node());
    let render = card.as_ref().map_or(Ok(None), |c| node::open(c, &dev.gpu_render));
    if display.is_some() && !paced {
        let nodes: Vec<&node::Info> = card.iter().chain(render.iter().flatten().map(|n| &n.info)).collect();
        match kms::drop_privileges(&kms::Reads::renderer(&nodes)) {
            Ok(got) => features.extend(got),
            Err(e) => {
                eprintln!("phone-paint: sandbox: {e}");
                std::process::exit(6);
            }
        }
    }
    // Compose: the GPU composes (gpu.rs); raster: it paints the display
    // list too (raster.rs); soft: it composes on a software rasterizer too,
    // for tests. It starts inside the sandbox, which must be set up while
    // there is one thread, so Mesa's threads are confined like the rest;
    // the card and the render node were opened before it (the kernel
    // driver loads the GPU's firmware then), Mesa's libraries are under
    // /usr, and it may list /dev/dri and read those nodes' devices in sysfs
    // (kms::Reads). A shader cache on disk it does without; if it cannot
    // start, the CPU draws as always.
    let mut gpu = None;
    if let Some(d) = display.as_mut().filter(|_| ask != gpu::Ask::Cpu) {
        match render.as_ref().map_err(String::clone).and_then(|r| gpu::Gpu::on_panel(d, r.as_ref(), width, height, ask == gpu::Ask::Soft)) {
            Ok(g) => {
                let on = match (&render, &card) {
                    (Ok(Some(n)), Some(c)) => format!(" on {} ({}), shown on {} ({}) through PRIME", n.info.path, n.info.driver, c.path, c.driver),
                    _ => String::new(),
                };
                eprintln!("phone-paint: gpu: composing with {}{on}", g.renderer());
                features.push("gpu");
                gpu = Some(g);
            }
            Err(e) => eprintln!("phone-paint: gpu: {e}; drawing on the CPU"),
        }
    }
    send(&serde_json::json!({
        "t": "ready",
        "proto": PROTO,
        "renderer": {
            "name": env!("CARGO_PKG_NAME"),
            "version": env!("CARGO_PKG_VERSION"),
            "license": env!("CARGO_PKG_LICENSE"),
            "toolkit": "tiny-skia + ab_glyph",
        },
        "features": features,
        "display": {"width": width, "height": height, "scale": scale},
    }));
    // PHONE_PAINT_PLAY with no input devices read (headless, paced) on a
    // board with a touchscreen: the touchscreen it plays is reported as the
    // phone reports its own, so the Shell lays the screen out as there (a
    // phone of no keyboard: the on-screen keypad under a field).
    if play.is_some() && inputs.is_none() && dev.touch {
        send(&serde_json::json!({"t": "input", "name": "played", "kind": "touchscreen", "added": true, "ok": false}));
    }
    let (events, rx) = mpsc::channel();
    let mut r = Renderer::new((width, height, scale), fonts, display, gpu, ask, rx, send);
    r.state.every_frame = features.contains(&"touch");
    (r.trace, r.stats_out, r.timing, r.report, r.dump) = (trace, stats_out, timing, report, dump);
    (r.panel, r.target, r.snap_dir, r.skin, r.keypad) = (panel, target.is_some(), snap_dir, skin, dev.keypad.clone());
    r.play_state = play_state;
    // PHONE_PAINT_PLAY's keys go through a keyboard's state machine too.
    if let Some(p) = play {
        let layer: &'static std::collections::HashMap<String, String> = Box::leak(Box::new(dev.fn_layer.clone()));
        let typist = kms::Keyboard::new(dev.keypad == "t9", layer, None);
        r.play = Some(play_on(p, typist, r.keytime, (width, height, scale), events.clone(), send));
    }
    if let Some(sock) = inputs {
        kms::read_inputs(sock, dev.keypad == "t9", dev.fn_layer.clone(), dev.ctrl.clone(), dev.keymap.clone(), touch_place, send, events.clone(), r.keytime);
    }
    std::thread::spawn(move || {
        for line in std::io::stdin().lines() {
            let Ok(line) = line else { break };
            if events.send(Event::Line(line)).is_err() {
                return;
            }
        }
        let _ = events.send(Event::Eof);
    });
    r.run();
}

/// PHONE_PAINT_PLAY on a thread of its own, as a keyboard's: its keys go
/// to the Shell when due, whatever the renderer is drawing; its fingers
/// come to the renderer as a touchscreen's would. It is given each frame
/// the renderer takes (what its waits wait for).
struct Played {
    frames: mpsc::Sender<serde_json::Value>,
    state: std::sync::Arc<std::sync::Mutex<serde_json::Value>>,
}

fn play_on(mut p: play::Play, mut kb: kms::Keyboard<'static>, keytime: &'static keygate::KeyTiming, (width, height, scale): (u32, u32, f32), events: mpsc::Sender<Event>, out: fn(&serde_json::Value)) -> Played {
    let (frames, rx) = mpsc::channel::<serde_json::Value>();
    let state = std::sync::Arc::new(std::sync::Mutex::new(p.state()));
    let shared = state.clone();
    std::thread::spawn(move || {
        let mut current = frame::Frame::default();
        while let Some(due) = p.due() {
            let mut doc = match rx.recv_timeout(due.saturating_duration_since(Instant::now())) {
                Ok(doc) => Some(doc),
                Err(mpsc::RecvTimeoutError::Timeout) => None,
                Err(mpsc::RecvTimeoutError::Disconnected) => return,
            };
            while let Ok(next) = rx.try_recv() {
                doc = Some(next);
            }
            if let Some(f) = doc.and_then(|d| serde_json::from_value(d).ok()) {
                current = f;
            }
            let s = zoomed(scale, &current);
            kb.set_timing(keytime.now());
            for act in p.step(Instant::now(), &current, (width as f32 / s, height as f32 / s), &perf::INPUTS, &mut kb) {
                match act {
                    play::Act::Key(m) => out(&m),
                    play::Act::Touch(phase, x, y, at) => {
                        let _ = events.send(Event::Played(phase, x, y, at));
                    }
                }
            }
            if let Ok(mut st) = shared.lock() {
                *st = p.state();
            }
        }
        let _ = events.send(Event::PlayEnd(p.state()));
    });
    Played { frames, state }
}

/// The renderer between messages: the panel it drives (none headless) and
/// what it shows, the frame and what is drawn of it, and where its
/// messages go (stdout; a test's list).
struct Renderer {
    width: u32,
    height: u32,
    scale: f32,
    fonts: &'static canvas::Fonts,
    out: fn(&serde_json::Value),
    inbox: Inbox,
    display: Option<kms::Display>,
    gpu: Option<gpu::Gpu>,
    ask: gpu::Ask,
    /// The live display's pictures (split for the GPU); whether their
    /// screen is what the panel shows (a transition starts from it), and
    /// its scale; the transition last run; whether the frame is to be
    /// drawn again (the GPU gave up).
    layers: layers::Layers,
    on_panel: bool,
    last_s: f32,
    last_tn: u64,
    redo: bool,
    ptr: Pointer,
    /// The transition running; whether a step of it is what the panel
    /// shows; when the next step of what moves is due (a transition's, or
    /// the frame drawn again for a scroll, a glide, a banner); the screen
    /// of the frame last taken (where a transition starting now leaves).
    run: Option<Run>,
    stepped: bool,
    due_at: Option<Instant>,
    screen: String,
    /// On the CPU path the memory of the pictures the last transition
    /// left, for the next: at a whole panel's size a fresh one costs a few
    /// ms of its pages before a pixel is drawn.
    spare: Vec<Vec<u8>>,
    /// What a step took lately to draw and hand over, at most (fading): the
    /// next is drawn that long before the panel takes it.
    cost: Duration,
    /// The rate the panel runs at, until the shell's "rate" changes it.
    pace: pace::Pace,
    /// On a panel: what its motion costs (PHONE_PAINT_TRACE,
    /// PHONE_PAINT_STEPS); the gate's numbers, to hello's file.
    trace: Trace,
    stats_out: perf::Out,
    /// Headless: the steps timed (timing.rs), and whether each frame's
    /// times are told ("drawn").
    timing: Option<timing::Timing>,
    report: bool,
    /// What the summaries say of the panel (its kind and size; none
    /// headless), and whether PHONE_PAINT_TARGET set the size.
    panel: Option<(&'static str, (u32, u32))>,
    target: bool,
    dump: Option<std::fs::File>,
    snap_dir: String,
    skin: bool,
    keypad: String,
    /// The keys' timing, as the shell sends it ("keys"); the keyboards'
    /// threads read it.
    keytime: &'static keygate::KeyTiming,
    play: Option<Played>,
    play_state: serde_json::Value,
    current: frame::Frame,
    doc: serde_json::Value,
    state: paint::State,
    /// Frames received ("frame" and "patch"), numbered as the Shell sends
    /// them.
    received: u64,
    /// Off, frames only update the document; the one current when the
    /// panel comes back is drawn then.
    lit: bool,
    stale: bool,
    touching: Touching,
    /// The loop's wake-ups with no message (a step, a blink, a flip's
    /// event), and when, where a test keeps them.
    wakes: u64,
    #[cfg(test)]
    woke: Vec<Instant>,
}

impl Renderer {
    #[allow(clippy::too_many_arguments)]
    fn new((width, height, scale): (u32, u32, f32), fonts: &'static canvas::Fonts, display: Option<kms::Display>, gpu: Option<gpu::Gpu>, ask: gpu::Ask, rx: mpsc::Receiver<Event>, out: fn(&serde_json::Value)) -> Renderer {
        let layers = if gpu.is_some() { gpu::layers(ask, width, height, fonts) } else { layers::Layers::new(width, height, fonts) };
        let mut pace = pace::Pace::default();
        if let Some(d) = display.as_ref() {
            pace.set(d.rate());
        }
        Renderer {
            width,
            height,
            scale,
            fonts,
            out,
            inbox: Inbox { rx, held: VecDeque::new() },
            display,
            gpu,
            ask,
            layers,
            on_panel: false,
            last_s: scale,
            last_tn: 0,
            redo: false,
            ptr: Pointer { x: width as f32 / 2.0, y: height as f32 / 2.0, shown: false, under: None, drawn: Instant::now(), due: false },
            run: None,
            stepped: false,
            due_at: None,
            screen: String::new(),
            spare: Vec::new(),
            cost: Duration::ZERO,
            pace,
            trace: Trace::new(false),
            stats_out: perf::Out::open(None),
            timing: None,
            report: false,
            panel: None,
            target: false,
            dump: None,
            snap_dir: ".".into(),
            skin: false,
            keypad: String::new(),
            keytime: Box::leak(Box::default()),
            play: None,
            play_state: serde_json::Value::Null,
            current: frame::Frame::default(),
            doc: serde_json::Value::Null,
            state: paint::State::default(),
            received: 0,
            lit: true,
            stale: false,
            touching: Touching::new(),
            wakes: 0,
            #[cfg(test)]
            woke: Vec::new(),
        }
    }

    /// Until the Shell is gone or says quit; then the numbers, to hello's
    /// file.
    fn run(&mut self) {
        while let Some(ev) = self.next() {
            if !self.handle(ev) {
                break;
            }
        }
        let sum = self.summary(&self.play_now());
        self.stats_out.write(&sum);
        eprintln!("phone-paint: at the end: {}", perf::line(&sum));
    }

    fn play_now(&self) -> serde_json::Value {
        self.play.as_ref().map_or_else(|| self.play_state.clone(), |p| p.state.lock().map(|s| s.clone()).unwrap_or_default())
    }

    fn summary(&self, play: &serde_json::Value) -> serde_json::Value {
        let mut sum = self.trace.perf.summary(about(gl_of(&self.gpu, &self.timing), self.ask, (self.width, self.height, self.scale), self.panel, self.target, &self.pace, play));
        sum["wakes"] = self.wakes.into();
        sum
    }

    /// The next event (those put aside first), drawing what is due
    /// meanwhile; None once the Shell is gone. An event waiting goes before
    /// a step due: steps that take a period never hold up input.
    fn next(&mut self) -> Option<Event> {
        loop {
            if self.due_at.is_some_and(|at| Instant::now() >= at) {
                match self.inbox.queued() {
                    Some(ev) => return Some(ev),
                    None => {
                        self.step();
                        continue;
                    }
                }
            }
            if let Some(d) = self.display.as_mut().filter(|d| !d.flipped.is_empty()) {
                flips_to_perf(d, &mut self.trace.perf, self.out);
            }
            // While something moves its steps draw the frame again anyway.
            let tick = self.display.as_ref().filter(|_| self.lit && self.on_panel && self.due_at.is_none() && self.current.motion != "off").and_then(|_| paint::next_tick(&self.state, Instant::now()));
            let tick = if self.redo && self.lit { Some(Instant::now()) } else { tick };
            // A page flip that shows what a frame named, read when it came;
            // one the panel will not complete (off, given up) wakes nothing.
            let flip = self.display.as_ref().filter(|d| self.trace.perf.awaiting() && d.awaits_flip()).map(|_| Instant::now() + self.pace.period());
            let ptr = self.ptr.due.then(|| self.ptr.drawn + self.pace.period()).filter(|_| self.run.is_none() && self.lit);
            let wake = [ptr, tick, flip, self.due_at].into_iter().flatten().min();
            if let Some(ev) = self.inbox.held.pop_front() {
                return Some(ev);
            }
            match wake {
                None => return self.inbox.rx.recv().ok(),
                Some(at) => match self.inbox.rx.recv_timeout(at.saturating_duration_since(Instant::now())) {
                    Ok(ev) => return Some(ev),
                    Err(mpsc::RecvTimeoutError::Timeout) => {
                        self.wakes += 1;
                        #[cfg(test)]
                        self.woke.push(Instant::now());
                        self.due(tick);
                    }
                    Err(mpsc::RecvTimeoutError::Disconnected) => return None,
                },
            }
        }
    }

    /// Due without a message: the pointer moved meanwhile, or the text
    /// cursor or a spinner changes (only that is painted again).
    fn due(&mut self, tick: Option<Instant>) {
        let Some(d) = self.display.as_mut() else { return };
        let s = zoomed(self.scale, &self.current);
        // Under a transition's steps the pointer waits for its end.
        if self.run.is_none() && self.ptr.due && self.ptr.drawn.elapsed() >= self.pace.period() {
            self.redo |= repoint(d, &mut self.gpu, &mut self.layers, &mut self.ptr, s, self.fonts);
        }
        if tick.is_some_and(|t| Instant::now() >= t) {
            let t0 = Instant::now();
            self.state.now = if self.current.motion == "off" { None } else { Some(t0) };
            self.redo = false;
            self.trace.puts = d.puts;
            let changed = redraw(&mut self.layers, self.width, self.height, s, self.fonts, &self.current, &mut self.state);
            let t1 = Instant::now();
            self.redo |= show(d, &mut self.gpu, &mut self.layers, &changed, std::mem::take(&mut self.stepped), self.width, self.height, s, self.fonts, &self.current, &mut self.state, &mut self.ptr);
            self.on_panel = !self.redo;
            self.trace.tick(t0, t1, d);
        }
        d.poll();
        flips_to_perf(d, &mut self.trace.perf, self.out);
    }

    /// One event; false: the Shell said quit or is gone.
    fn handle(&mut self, ev: Event) -> bool {
        let (width, height, scale, fonts) = (self.width, self.height, self.scale, self.fonts);
        let line = match ev {
            Event::Line(line) => line,
            Event::Eof => return false,
            Event::Move(dx, dy) => {
                let Some(d) = self.display.as_mut().filter(|_| self.lit) else { return true };
                let ptr = &mut self.ptr;
                ptr.x = (ptr.x + dx as f32).clamp(0.0, width as f32 - 1.0);
                ptr.y = (ptr.y + dy as f32).clamp(0.0, height as f32 - 1.0);
                if self.run.is_some() {
                    // Drawn with the transition's frame at its end.
                    ptr.shown = true;
                } else if !ptr.shown {
                    ptr.shown = true;
                    self.state.now = None;
                    let s = zoomed(scale, &self.current);
                    let changed = redraw(&mut self.layers, width, height, s, fonts, &self.current, &mut self.state);
                    self.redo |= show(d, &mut self.gpu, &mut self.layers, &changed, std::mem::take(&mut self.stepped), width, height, s, fonts, &self.current, &mut self.state, ptr);
                } else if ptr.drawn.elapsed() >= self.pace.period() {
                    self.redo |= repoint(d, &mut self.gpu, &mut self.layers, ptr, zoomed(scale, &self.current), fonts);
                } else {
                    ptr.due = true;
                }
                return true;
            }
            Event::Click(dev) => {
                let s = zoomed(scale, &self.current);
                let hit = if self.ptr.shown && self.lit { paint::click(&self.state, self.ptr.x / s, self.ptr.y / s) } else { paint::Click::Key("enter") };
                match hit {
                    paint::Click::Node(screen, node, tile) => (self.out)(&serde_json::json!({"t": "tap", "screen": screen, "node": node, "tile": tile})),
                    paint::Click::Key(key) => (self.out)(&serde_json::json!({"t": "key", "key": key, "text": "", "dev": dev})),
                    paint::Click::Nothing => {}
                }
                return true;
            }
            Event::Typed => {
                if self.ptr.shown {
                    self.ptr.shown = false;
                    if let Some(d) = self.display.as_mut().filter(|_| self.run.is_none()) {
                        self.redo |= repoint(d, &mut self.gpu, &mut self.layers, &mut self.ptr, zoomed(scale, &self.current), fonts);
                    }
                    self.ptr.under = None;
                }
                return true;
            }
            Event::Touch(dev, phase, fx, fy, at) => {
                let s = zoomed(scale, &self.current);
                let takes = self.lit && self.on_panel && look::Look::of(&self.current).zoom <= 0.0;
                if let Some(mut m) = touched(dev, phase, fx / s, fy / s, takes, &self.state, &mut self.touching) {
                    perf::INPUTS.stamp(&mut m, perf::Kind::Touch, at);
                    (self.out)(&m);
                }
                return true;
            }
            Event::Played(phase, x, y, at) => {
                if self.display.is_none() && phase == touch::Phase::Down {
                    // Headless, what is under the finger is known once drawn.
                    let live = self.state.now.take();
                    let mut cv = canvas::Canvas::new(width, height, zoomed(scale, &self.current), fonts);
                    paint::draw(&mut cv, &self.current, &mut self.state);
                    self.state.now = live;
                }
                let takes = self.lit && (self.on_panel || self.display.is_none()) && look::Look::of(&self.current).zoom <= 0.0;
                if let Some(mut m) = touched(0, phase, x, y, takes, &self.state, &mut self.touching) {
                    perf::INPUTS.stamp(&mut m, perf::Kind::Touch, at);
                    (self.out)(&m);
                }
                return true;
            }
            Event::PlayEnd(st) => {
                eprintln!("phone-paint: play: {}", if st["error"] == "" { "done".to_string() } else { st["error"].to_string() });
                (self.play, self.play_state) = (None, st);
                let sum = self.summary(&self.play_state);
                eprintln!("phone-paint: {}", perf::line(&sum));
                self.stats_out.write(&sum);
                return true;
            }
        };
        let Ok(m) = serde_json::from_str::<Msg>(&line) else { return true };
        match m.t.as_str() {
            "frame" | "patch" => self.frame(&m.t, &line),
            "snap" => self.snap(&m),
            "power" => self.power(&m),
            "rate" => set_rate(self.display.as_mut(), &mut self.pace, self.timing.as_mut(), m.hz, self.out),
            "stats" => {
                if let Some(d) = self.display.as_mut() {
                    d.poll();
                    flips_to_perf(d, &mut self.trace.perf, self.out);
                }
                let sum = self.summary(&self.play_now());
                self.stats_out.write(&sum);
            }
            // Headless, the Shell's touches are taken as from a touchscreen
            // of the frame's size (the selftest's touch steps) and answered
            // as the panel's renderer answers its own; on a panel only the
            // touchscreen touches.
            "touch" if self.display.is_none() && matches!(m.phase.as_str(), "down" | "move" | "up" | "cancel") => {
                let hit = (m.phase == "down").then(|| {
                    let live = self.state.now.take();
                    let mut cv = canvas::Canvas::new(width, height, zoomed(scale, &self.current), fonts);
                    paint::draw(&mut cv, &self.current, &mut self.state);
                    self.state.now = live;
                    paint::hit(&self.state, m.x, m.y)
                });
                (self.out)(&touch_msg(0, &m.phase, m.x, m.y, hit.as_ref()));
            }
            "keys" => {
                if let Ok(v) = serde_json::from_str::<serde_json::Value>(&line) {
                    self.keytime.set(&v);
                }
            }
            "quit" => return false,
            _ => {}
        }
        true
    }

    /// A frame or a patch: merged with those waiting right behind it (on a
    /// panel), drawn, and put on the panel, or headless timed.
    fn frame(&mut self, t: &str, line: &str) {
        self.received += 1;
        let t_in = Instant::now();
        let Ok(v) = serde_json::from_str::<serde_json::Value>(line) else { return };
        let mut marks = Marks::default();
        take_frame(&mut self.doc, t, v, self.dump.as_mut(), &mut marks);
        // On the panel, frames waiting already go into this one: no more
        // are drawn than it shows.
        if self.display.is_some() && self.lit {
            self.received += self.inbox.frames(&mut self.doc, self.dump.as_mut(), &mut marks);
        }
        self.state.frame = self.received;
        self.trace.perf.named(&marks.ids, &marks.stamps, marks.start, perf::mono());
        if let Some(p) = &self.play {
            let _ = p.frames.send(self.doc.clone());
        }
        if let Some(d) = self.display.as_ref() {
            self.trace.puts = d.puts;
        }
        match serde_json::from_value::<frame::Frame>(self.doc.clone()) {
            Ok(f) => {
                self.current = f;
                if self.display.is_none() {
                    self.timed(t_in);
                }
                let fresh = self.current.transition.as_ref().filter(|t| t.n != self.last_tn).map(|t| t.kind.clone());
                if let Some(t) = &self.current.transition {
                    self.last_tn = t.n;
                }
                if !self.lit {
                    self.stale = true;
                } else if self.display.is_some() {
                    self.show_frame(fresh);
                }
                self.screen.clone_from(&self.current.screen);
            }
            Err(e) => eprintln!("phone-paint: bad frame: {e}"),
        }
        // What it named reached nothing new on the panel (off, the same
        // picture, the frame unreadable).
        if self.trace.perf.naming() {
            self.trace.perf.photon(perf::Photon::Unchanged);
        }
        if let Some(d) = self.display.as_mut() {
            flips_to_perf(d, &mut self.trace.perf, self.out);
        } else {
            tell_shown(&mut self.trace.perf, self.out);
        }
        if let Some(m) = paint::layout_msg(&mut self.state) {
            (self.out)(&m);
        }
    }

    /// Headless: the frame laid out, and its steps timed as the panel would
    /// draw them (timing.rs).
    fn timed(&mut self, t_in: Instant) {
        let parsed = timing::ms(t_in);
        let t_layout = Instant::now();
        let mut cv = canvas::Canvas::new(self.width, self.height, zoomed(self.scale, &self.current), self.fonts);
        paint::layout(&mut cv, &self.current, &mut self.state);
        let laid_out = timing::ms(t_layout);
        let mut shown = None;
        if let Some(steps) = self.timing.as_mut().map(|t| t.frame(&self.current)) {
            shown = steps.shown;
            // Headless, drawn is on the panel.
            for (i, ms) in steps.draw.iter().chain(&steps.transition).enumerate() {
                self.trace.perf.drew(Duration::from_secs_f64(ms / 1000.0));
                self.trace.perf.handed(Duration::ZERO, i > 0, None);
            }
            if self.report {
                (self.out)(&serde_json::json!({"t": "drawn", "n": self.received, "parse_ms": parsed, "layout_ms": laid_out,
                    "draw_ms": steps.draw, "transition_ms": steps.transition}));
            }
        }
        self.trace.perf.photon(perf::Photon::At(shown.unwrap_or_else(perf::mono)));
    }

    /// The frame just taken, on the panel: drawn, then the first step of
    /// the transition it starts or of the one running, else the frame
    /// itself; what moves goes on from the loop (`step`), messages and
    /// input taken between its steps. A frame starting a transition while
    /// one runs turns that one round where it is if it goes Back to where
    /// that came from, else starts from the screen as shown
    /// (`motion::turn`): nothing jumps to its end, nothing waits for it.
    fn show_frame(&mut self, fresh: Option<String>) {
        let (width, height, scale, fonts) = (self.width, self.height, self.scale, self.fonts);
        let t0 = Instant::now();
        let still = self.current.motion == "off";
        // Not through the magnifier or a colour filter: a transition moves
        // the pictures as drawn.
        let plain = self.current.motion.is_empty() && look::Look::of(&self.current).plain();
        let kind = fresh.and_then(|k| motion::Kind::parse(&k)).filter(|_| plain && self.on_panel);
        let before = paint::overlay_panel(&self.state, self.last_s);
        let running = self.run.take().filter(|_| plain);
        // What a transition starting now leaves, kept before the frame is
        // drawn over it.
        let (start, carried) = match (kind, running) {
            (Some(k), Some(r)) => match motion::turn(r.progress.kind, &r.from, k, &self.current.screen) {
                motion::Turn::Back => {
                    let progress = r.progress.back(k, t0);
                    r.leave(&mut self.spare);
                    (Some((self.kept(None), progress)), None)
                }
                motion::Turn::Over => {
                    let progress = r.progress.after(k, t0);
                    (Some((self.kept(Some(r)), progress)), None)
                }
            },
            (Some(k), None) => (Some((self.kept(None), motion::Progress::new(k, t0))), None),
            (None, r) => (None, r),
        };
        let s = zoomed(scale, &self.current);
        self.state.now = if still { None } else { Some(t0) };
        let changed = redraw(&mut self.layers, width, height, s, fonts, &self.current, &mut self.state);
        let painted: usize = changed.iter().map(|r| (r.x1 - r.x0) * (r.y1 - r.y0)).sum();
        self.trace.drawn(t0, painted as f32 / (width * height) as f32);
        let look = looks(&mut self.gpu, &self.layers, width, height, s, fonts, &self.current, &mut self.state);
        self.last_s = s;
        let mut run = match (start, carried) {
            (Some((old, progress)), _) => self.begin(old, progress, before, s),
            (None, Some(r)) => Some(self.renew(r, s, &changed)),
            _ => None,
        };
        if !still && (run.is_some() || paint::animating(&self.state)) {
            if let Some(m) = self.pace.motion(true) {
                (self.out)(&m);
            }
        }
        let Some(d) = self.display.as_mut() else { return };
        let t1 = Instant::now();
        let moved = self.stepped;
        let gave_up = match look {
            Ok(Some(o)) => {
                run = None;
                show_cpu(d, &o, None, s, fonts, &mut self.ptr);
                false
            }
            Ok(None) if run.is_some() => match self.gpu.as_mut().map(|g| g.compose(&mut self.layers)) {
                Some(Err(e)) => give_up(d, &mut self.gpu, &mut self.layers, fonts, e),
                _ => false,
            },
            Ok(None) => present(d, &mut self.gpu, &mut self.layers, (!moved).then_some(&changed), s, fonts, &mut self.ptr, moved),
            Err(e) => give_up(d, &mut self.gpu, &mut self.layers, fonts, e),
        };
        self.on_panel = !gave_up;
        if gave_up {
            (self.redo, self.stepped) = (true, false);
            self.schedule(false);
            return;
        }
        if run.is_some() {
            self.run = run;
            self.trace.moving(true);
            self.step();
            return;
        }
        if moved || !changed.is_empty() {
            self.trace.shown(t1, d);
        }
        self.stepped = false;
        self.schedule(true);
    }

    /// The picture a transition starting now leaves: the step on the panel
    /// of the one running (shown, which it takes over from), else the frame
    /// on the panel; on the GPU kept as `gpu::Pic::Kept`, none returned.
    fn kept(&mut self, shown: Option<Run>) -> Option<tiny_skia::Pixmap> {
        let Some(g) = self.gpu.as_mut() else {
            return match shown {
                Some(mut r) => {
                    let pic = r.out.take().or(r.old.take());
                    r.leave(&mut self.spare);
                    pic
                }
                None => Some(spare_pixmap(&mut self.spare, self.layers.screen(), true)),
            };
        };
        let which = match shown {
            // No step of it shown: the picture it kept is on the panel.
            Some(r) if r.first => return None,
            Some(_) => gpu::Pic::Step,
            None => gpu::Pic::Screen(g.front()),
        };
        if let (Err(e), Some(d)) = (g.keep(which), self.display.as_mut()) {
            give_up(d, &mut self.gpu, &mut self.layers, self.fonts, e);
        }
        None
    }

    /// A transition from old (on the GPU, kept already) to the frame just
    /// drawn, at progress; none where the two make none.
    fn begin(&mut self, old: Option<tiny_skia::Pixmap>, progress: motion::Progress, before: Option<(motion::Panel, f32, bool)>, s: f32) -> Option<Run> {
        if self.gpu.is_none() && old.is_none() {
            return None;
        }
        let (w, h) = self.layers.size();
        let plan = motion::Plan::new(progress.kind, &self.state, before, s, h as usize)?;
        let new = self.layers.screen().data();
        let made = old.as_ref().map_or_else(Vec::new, |o| plan.made(spare(&mut self.spare, new.len()), o.data(), new, w as usize));
        let (top, bottom) = motion::moving_rows(progress.kind, &self.state, s, h as usize);
        let damage = vec![kms::Rect { x0: 0, y0: top, x1: w as usize, y1: bottom }];
        Some(Run { plan, progress, from: self.screen.clone(), before, old, made, out: None, damage, first: true, whole: true })
    }

    /// The transition running, on to the frame just drawn (one starting
    /// none), which changed `changed`: that frame its new picture, its rows
    /// as that frame has them.
    fn renew(&self, mut r: Run, s: f32, changed: &[kms::Rect]) -> Run {
        let (w, h) = self.layers.size();
        let (w, h) = (w as usize, h as usize);
        let plan = motion::Plan::new(r.progress.kind, &self.state, r.before, s, h).unwrap_or(r.plan);
        let (top, bottom) = motion::moving_rows(r.progress.kind, &self.state, s, h);
        let moving = kms::Rect { x0: 0, y0: top, x1: w, y1: bottom };
        let new = self.layers.screen().data();
        if plan != r.plan || moving != r.damage[0] {
            if let Some(old) = &r.old {
                r.made = plan.made(std::mem::take(&mut r.made), old.data(), new, w);
            }
            (r.plan, r.damage, r.whole) = (plan, vec![moving], true);
            return r;
        }
        for c in changed {
            if !r.made.is_empty() {
                plan.remade(&mut r.made, new, w, c.x0, c.y0, c.x1, c.y1);
            }
            for (y0, y1) in [(c.y0, c.y1.min(top)), (c.y0.max(bottom), c.y1)] {
                if y0 < y1 {
                    r.damage.push(kms::Rect { x0: c.x0, y0, x1: c.x1, y1 });
                }
            }
        }
        r
    }

    /// What moves, a step on: the transition's at its progress now, its
    /// frame at its end; an animation's (a scroll, a glide, a banner) the
    /// frame drawn again. Then when the next is due.
    fn step(&mut self) {
        let (width, height, scale, fonts) = (self.width, self.height, self.scale, self.fonts);
        let Some(d) = self.display.as_mut() else { return };
        let s = zoomed(scale, &self.current);
        let t0 = Instant::now();
        self.trace.puts = d.puts;
        if let Some(run) = self.run.as_mut().filter(|r| !r.progress.done(t0)) {
            let p = run.progress.at(t0);
            let res = match self.gpu.as_mut() {
                Some(g) => {
                    let new = gpu::Pic::Screen(g.front());
                    g.transition(&run.plan, p, gpu::Pic::Kept, new);
                    self.trace.step(t0);
                    let t1 = Instant::now();
                    g.show(d, gpu::Pic::Step, None).map(|()| t1)
                }
                None => {
                    let new = self.layers.screen();
                    let out = run.out.get_or_insert_with(|| spare_pixmap(&mut self.spare, new, false));
                    if let Some(old) = &run.old {
                        run.plan.step(out.data_mut(), old.data(), new.data(), &run.made, new.width() as usize, p);
                    }
                    self.trace.step(t0);
                    let t1 = Instant::now();
                    // After the first step only the rows that move change:
                    // the panel need not compare whole pictures to find them.
                    d.show(out, (!run.first && !run.whole).then_some(&run.damage[..]));
                    run.damage.truncate(1);
                    Ok(t1)
                }
            };
            match res {
                Ok(t1) => {
                    let wait = self.trace.shown(t1, d);
                    self.cost = t0.elapsed().saturating_sub(wait).max(self.cost * 7 / 8);
                    (run.first, run.whole) = (false, false);
                    self.stepped = true;
                }
                Err(e) => {
                    give_up(d, &mut self.gpu, &mut self.layers, fonts, e);
                    self.run = None;
                    (self.redo, self.on_panel, self.stepped) = (true, false, false);
                }
            }
            self.schedule(true);
            return;
        }
        // The transition ended, its frame back on the panel; or an
        // animation steps on.
        if let Some(r) = self.run.take() {
            r.leave(&mut self.spare);
        }
        let moved = std::mem::take(&mut self.stepped);
        let mut changed = Vec::new();
        if self.state.now.is_some() && paint::animating(&self.state) {
            self.state.now = Some(t0);
            changed = redraw(&mut self.layers, width, height, s, fonts, &self.current, &mut self.state);
            let painted: usize = changed.iter().map(|r| (r.x1 - r.x0) * (r.y1 - r.y0)).sum();
            self.trace.drawn(t0, painted as f32 / (width * height) as f32);
        }
        let t1 = Instant::now();
        if show(d, &mut self.gpu, &mut self.layers, &changed, moved, width, height, s, fonts, &self.current, &mut self.state, &mut self.ptr) {
            (self.redo, self.on_panel) = (true, false);
        }
        let shown = moved || !changed.is_empty();
        if shown {
            let wait = self.trace.shown(t1, d);
            self.cost = t0.elapsed().saturating_sub(wait).max(self.cost * 7 / 8);
        }
        self.schedule(shown);
    }

    /// After a step or a frame: while something moves the next step is due
    /// what steps take, and STEP_LEAD, before the panel takes the next
    /// picture, a period after this one (a period after one that showed
    /// nothing); the Shell is told when motion starts and stops (pace.rs),
    /// the steps' times are written at its end.
    fn schedule(&mut self, shown: bool) {
        let moves = self.lit && self.display.is_some() && (self.run.is_some() || (self.state.now.is_some() && paint::animating(&self.state)));
        self.trace.moving(self.run.is_some());
        if let Some(m) = self.pace.motion(moves) {
            (self.out)(&m);
        }
        if !moves {
            self.due_at = None;
            self.trace.end();
            return;
        }
        let period = self.pace.period();
        self.due_at = Some(Instant::now() + if shown { period.saturating_sub(self.cost + STEP_LEAD) } else { period });
    }

    /// A snapshot: the settled picture, as the protocol asks.
    fn snap(&mut self, m: &Msg) {
        let live = self.state.now.take();
        let s = zoomed(self.scale, &self.current);
        let mut cv = canvas::Canvas::new(self.width, self.height, s, self.fonts);
        paint::draw(&mut cv, &self.current, &mut self.state);
        if let Some(out) = looked(&cv.pm, self.width, self.height, s, self.fonts, &self.current, &mut self.state, false) {
            cv.pm = out;
        }
        self.state.now = live;
        let path = std::path::Path::new(&self.snap_dir).join(format!("{}.png", m.name));
        let res = cv.png().and_then(|png| {
            std::fs::create_dir_all(&self.snap_dir).map_err(|e| e.to_string())?;
            std::fs::write(&path, png).map_err(|e| e.to_string())?;
            if self.skin {
                let body = skin::skinned(&cv.pm, &self.keypad, cv.s, self.fonts);
                std::fs::write(path.with_extension("skin.png"), body.png()?).map_err(|e| e.to_string())?;
            }
            Ok(())
        });
        let mut reply = serde_json::json!({"t": "snapped", "name": m.name, "err": res.err().unwrap_or_default()});
        if m.echo {
            reply["frame"] = self.doc.clone();
        }
        (self.out)(&reply);
    }

    /// The panel on or off, as the last "power" waiting says; each answered.
    fn power(&mut self, m: &Msg) {
        let (on, more) = self.inbox.powers(m.on.unwrap_or(true));
        let (was, t0) = (self.lit, Instant::now());
        let res = self.display.as_mut().map_or(Ok(None), |d| d.power(on));
        let ms = t0.elapsed().as_millis() as u64;
        let warn = res.as_ref().ok().cloned().flatten();
        if self.display.is_some() && (on != was || res.is_err()) {
            match (&res, &warn) {
                (Err(e), _) => eprintln!("phone-paint: panel {}: {e} ({ms} ms)", if on { "on" } else { "off" }),
                (Ok(_), Some(w)) => eprintln!("phone-paint: panel {} in {ms} ms, but {w}", if on { "on" } else { "off" }),
                (Ok(_), None) => eprintln!("phone-paint: panel {} in {ms} ms", if on { "on" } else { "off" }),
            }
        }
        if res.is_ok() {
            self.lit = on;
        }
        if !self.lit {
            (self.on_panel, self.run, self.stepped) = (false, None, false);
            if let Some(d) = self.display.as_mut() {
                flips_to_perf(d, &mut self.trace.perf, self.out);
            }
            self.trace.perf.unseen();
            self.ptr.due = false;
            self.schedule(false);
            for (dev, (x, y)) in std::mem::take(&mut self.touching) {
                (self.out)(&touch_msg(dev, touch::Phase::Cancel.name(), x, y, None));
            }
        }
        if self.lit && self.stale {
            self.stale = false;
            if let Some(d) = self.display.as_mut() {
                self.state.now = None;
                let s = zoomed(self.scale, &self.current);
                let changed = redraw(&mut self.layers, self.width, self.height, s, self.fonts, &self.current, &mut self.state);
                self.redo |= show(d, &mut self.gpu, &mut self.layers, &changed, false, self.width, self.height, s, self.fonts, &self.current, &mut self.state, &mut self.ptr);
                self.on_panel = !self.redo;
            }
        }
        let mut reply = serde_json::json!({"t": "power", "on": self.lit, "err": res.err().unwrap_or_default(), "ms": ms});
        if let Some(w) = warn {
            reply["warn"] = w.into();
        }
        // Each "power" is answered, those taken with it too.
        for _ in 0..=more {
            (self.out)(&reply);
        }
    }
}

/// The page flips completed since last asked, to perf.rs, and the app
/// starts they showed to the Shell.
fn flips_to_perf(d: &mut kms::Display, p: &mut perf::Perf, out: fn(&serde_json::Value)) {
    let (period, blanks) = (d.period(), d.counts_blanks());
    for (n, t, f) in d.flipped.drain(..) {
        p.flipped(n, t, period);
        p.flip_times(t, f, blanks);
    }
    tell_shown(p, out);
}

/// An app's first page reached the panel this long after its start, in
/// whole ms (23-renderer-protocol.md §3 `shown`).
fn tell_shown(p: &mut perf::Perf, out: fn(&serde_json::Value)) {
    for (app, ms) in p.take_shown() {
        out(&serde_json::json!({"t": "shown", "app": app, "ms": ms.round() as u64}));
    }
}

/// The GL renderer drawing, on the panel or (headless) timing the steps;
/// None on the CPU path.
fn gl_of(gpu: &Option<gpu::Gpu>, timing: &Option<timing::Timing>) -> Option<String> {
    gpu.as_ref().map(gpu::Gpu::renderer).or_else(|| timing.as_ref().and_then(timing::Timing::gl))
}

/// What a summary of perf.rs says of the renderer: drawn on a panel or
/// headless (or paced, or vblank), the GPU path and its GL renderer, the frame's size
/// and scale, the panel's, whether PHONE_PAINT_TARGET set the size, the
/// rate, PHONE_PAINT_PLAY's state.
#[allow(clippy::too_many_arguments)]
fn about(gl: Option<String>, ask: gpu::Ask, (w, h, s): (u32, u32, f32), panel: Option<(&str, (u32, u32))>, target: bool, pace: &pace::Pace, play: &serde_json::Value) -> serde_json::Value {
    let path = match (gl.is_some(), ask) {
        (false, _) | (_, gpu::Ask::Cpu) => "cpu",
        (true, gpu::Ask::Compose) => "compose",
        (true, gpu::Ask::Raster) => "raster",
        (true, gpu::Ask::Soft) => "soft",
    };
    let mut v = serde_json::json!({
        "renderer": format!("{} {}", env!("CARGO_PKG_NAME"), env!("CARGO_PKG_VERSION")),
        "panel": panel.map_or("headless", |(kind, _)| kind),
        "gpu": path,
        "size": [w, h],
        "scale": s,
        "screen": panel.map_or([w, h], |(_, (pw, ph))| [pw, ph]),
        "target": target,
        "hz": (1.0 / pace.period().as_secs_f64()).round(),
    });
    if let Some(gl) = gl {
        v["gl"] = gl.into();
    }
    if !play.is_null() {
        v["play"] = play.clone();
    }
    v
}

/// PHONE_PAINT_TARGET's size: "480x640", or with the scale, "480x640@2"
/// (2 unless given).
fn target_size(v: &str) -> Option<(u32, u32, f32)> {
    let (size, s) = v.split_once('@').map_or((v, Some(2.0)), |(a, b)| (a, b.parse::<f32>().ok()));
    let (w, h) = size.split_once('x')?;
    let (w, h, s) = (w.parse::<u32>().ok()?, h.parse::<u32>().ok()?, s?);
    (w > 0 && h > 0 && s > 0.0).then_some((w, h, s))
}

/// What frames name for perf.rs (23-renderer-protocol.md §3, feature
/// "latency"): the inputs whose effect they first show (`in`) and the
/// Shell's stamps of each (`in_t`), an app's first page and when its
/// process started (`start`, CLOCK_MONOTONIC µs).
#[derive(Default, Debug, PartialEq)]
struct Marks {
    ids: Vec<u64>,
    stamps: Vec<(u64, perf::ShellStamps)>,
    start: Option<(String, Duration)>,
}

impl Marks {
    /// The marks of a frame message, taken out of it: the frame held is
    /// the screen alone (a snapshot's echo is compared with the Shell's).
    fn take(&mut self, v: &mut serde_json::Value) {
        let Some(o) = v.as_object_mut() else { return };
        let stamps = o.remove("in_t");
        if let Some(ids) = o.remove("in") {
            for (i, id) in ids.as_array().into_iter().flatten().filter_map(|i| i.as_u64()).enumerate() {
                self.ids.push(id);
                let st = stamps.as_ref().and_then(|s| s.get(i)).and_then(|s| s.as_array()).filter(|s| s.len() == 4);
                if let Some(st) = st {
                    let at = |k: usize| st[k].as_u64().unwrap_or(0);
                    self.stamps.push((id, [at(0), at(1), at(2), at(3)]));
                }
            }
        }
        if let Some(st) = o.remove("start") {
            if let (Some(app), Some(at)) = (st["app"].as_str(), st["at"].as_u64()) {
                self.start = Some((app.to_string(), Duration::from_micros(at)));
            }
        }
    }
}

/// A frame or a patch of one into doc (its marks into marks), the frame as
/// merged into the dump.
fn take_frame(doc: &mut serde_json::Value, t: &str, mut v: serde_json::Value, dump: Option<&mut std::fs::File>, marks: &mut Marks) {
    marks.take(&mut v);
    if t == "frame" {
        *doc = v;
    } else if let Some(p) = v.get("patch") {
        frame::merge(doc, p);
    }
    if let Some(f) = dump {
        let _ = writeln!(f, "{doc}");
    }
}

#[cfg(test)]
#[global_allocator]
static COUNTED: tests::Counted = tests::Counted;

#[cfg(test)]
mod tests {
    use super::*;

    /// The test allocator: the system's, counting each thread's
    /// allocations (tests run side by side on threads of their own).
    pub struct Counted;

    thread_local! {
        static ALLOCS: std::cell::Cell<(u64, u64)> = const { std::cell::Cell::new((0, 0)) };
    }

    fn counted(bytes: usize) {
        let _ = ALLOCS.try_with(|c| {
            let (n, b) = c.get();
            c.set((n + 1, b + bytes as u64));
        });
    }

    // SAFETY: the system allocator's, as asked.
    unsafe impl std::alloc::GlobalAlloc for Counted {
        unsafe fn alloc(&self, l: std::alloc::Layout) -> *mut u8 {
            counted(l.size());
            std::alloc::System.alloc(l)
        }
        unsafe fn alloc_zeroed(&self, l: std::alloc::Layout) -> *mut u8 {
            counted(l.size());
            std::alloc::System.alloc_zeroed(l)
        }
        unsafe fn realloc(&self, p: *mut u8, l: std::alloc::Layout, size: usize) -> *mut u8 {
            counted(size);
            std::alloc::System.realloc(p, l, size)
        }
        unsafe fn dealloc(&self, p: *mut u8, l: std::alloc::Layout) {
            std::alloc::System.dealloc(p, l)
        }
    }

    /// What f returns, and the allocations it made on this thread and
    /// their bytes.
    pub fn allocs<T>(f: impl FnOnce() -> T) -> (T, u64, u64) {
        let (n0, b0) = ALLOCS.with(|c| c.get());
        let out = f();
        let (n1, b1) = ALLOCS.with(|c| c.get());
        (out, n1 - n0, b1 - b0)
    }

    fn inbox(lines: &[&str]) -> (Inbox, mpsc::Sender<Event>) {
        let (tx, rx) = mpsc::channel();
        for l in lines {
            tx.send(Event::Line(l.to_string())).unwrap();
        }
        (Inbox { rx, held: VecDeque::new() }, tx)
    }

    fn rest(inbox: &mut Inbox) -> Vec<String> {
        let mut out = Vec::new();
        while let Some(ev) = inbox.queued() {
            out.push(match ev {
                Event::Line(l) => l,
                _ => "?".into(),
            });
        }
        out
    }

    // An arrow key held: the frames queued behind the one taken are drawn
    // as one, and counted each (the layout's number is the Shell's); a
    // snapshot asked for in between stays where it was, before the frames
    // after it.
    #[test]
    fn queued_frames_are_drawn_as_one() {
        let (mut ib, _tx) = inbox(&[
            r#"{"t":"patch","patch":{"focus":2}}"#,
            r#"{"t":"patch","patch":{"focus":3,"title":"B"}}"#,
            r#"{"t":"snap","name":"x"}"#,
            r#"{"t":"patch","patch":{"focus":4}}"#,
        ]);
        let mut doc = serde_json::json!({"t": "frame", "title": "A", "focus": 1});
        assert_eq!(ib.frames(&mut doc, None, &mut Marks::default()), 2);
        assert_eq!((doc["focus"].as_i64(), doc["title"].as_str()), (Some(3), Some("B")));
        assert_eq!(rest(&mut ib), [r#"{"t":"snap","name":"x"}"#, r#"{"t":"patch","patch":{"focus":4}}"#]);
    }

    // The inputs frames name (feature "latency") are not part of the frame
    // held (a snapshot's echo is compared with the Shell's); frames drawn
    // as one name the inputs of each, and the last start.
    #[test]
    fn the_inputs_frames_name_are_taken_out_and_gathered() {
        let (mut ib, _tx) = inbox(&[
            r#"{"t":"patch","patch":{"focus":2},"in":[7]}"#,
            r#"{"t":"patch","patch":{"focus":3},"in":[8,9],"in_t":[[10,20,0,30],[11,21,25,31]],"start":{"app":"com.phone.contacts","at":2500000}}"#,
            r#"{"t":"snap","name":"x"}"#,
        ]);
        let mut doc = serde_json::Value::Null;
        let mut marks = Marks::default();
        take_frame(&mut doc, "frame", serde_json::json!({"t": "frame", "focus": 1, "in": [5, 6]}), None, &mut marks);
        assert_eq!(doc, serde_json::json!({"t": "frame", "focus": 1}));
        ib.frames(&mut doc, None, &mut marks);
        assert_eq!(doc, serde_json::json!({"t": "frame", "focus": 3}));
        let stamps = vec![(8, [10, 20, 0, 30]), (9, [11, 21, 25, 31])];
        assert_eq!(marks, Marks { ids: vec![5, 6, 7, 8, 9], stamps, start: Some(("com.phone.contacts".into(), Duration::from_millis(2500))) });
    }

    #[test]
    fn a_target_size_is_wxh_and_a_scale() {
        assert_eq!(target_size("480x640"), Some((480, 640, 2.0)));
        assert_eq!(target_size("640x480@1.5"), Some((640, 480, 1.5)));
        assert_eq!(target_size("480"), None);
        assert_eq!(target_size("0x640"), None);
        assert_eq!(target_size("480x640@x"), None);
    }

    // The panel turned off, on, off by a renderer behind on its messages:
    // it goes off once, not on and off again; the frame between keeps its
    // place, and every "power" is answered.
    #[test]
    fn queued_powers_go_as_the_last() {
        let (mut ib, tx) = inbox(&[r#"{"t":"power","on":true}"#, r#"{"t":"patch","patch":{"focus":2}}"#]);
        tx.send(Event::Line(r#"{"on":false,"t":"power"}"#.into())).unwrap();
        assert_eq!(ib.powers(false), (false, 2));
        assert_eq!(rest(&mut ib), [r#"{"t":"patch","patch":{"focus":2}}"#]);
        let (mut ib, _tx) = inbox(&[r#"{"t":"snap","name":"x"}"#]);
        assert_eq!(ib.powers(true), (true, 0));
        assert_eq!(rest(&mut ib), [r#"{"t":"snap","name":"x"}"#]);
    }


    // Each touch names its touchscreen, so that the Shell can drop those of
    // one plugged in while the phone is locked, and each touchscreen's
    // finger is followed on its own: one coming down and lifting on
    // another meanwhile leaves the first's moves and lifting to be told. A
    // played finger names none, as touches did before.
    #[test]
    fn each_touchscreens_finger_is_its_own() {
        let st = paint::State::default();
        let mut touching = Touching::new();
        let mut t = |dev, phase, x, y| touched(dev, phase, x, y, true, &st, &mut touching);
        assert_eq!(t(1, touch::Phase::Down, 10.0, 10.0).map(|m| m["dev"].clone()), Some(1.into()));
        assert_eq!(t(2, touch::Phase::Down, 50.0, 50.0).map(|m| m["dev"].clone()), Some(2.into()));
        assert_eq!(t(2, touch::Phase::Up, 50.0, 50.0), Some(touch_msg(2, "up", 50.0, 50.0, None)));
        assert_eq!(t(1, touch::Phase::Move, 10.5, 10.0), None, "less than a pixel from where the first one was");
        assert_eq!(t(1, touch::Phase::Move, 20.0, 10.0), Some(touch_msg(1, "move", 20.0, 10.0, None)));
        assert_eq!(t(1, touch::Phase::Up, 20.0, 10.0), Some(touch_msg(1, "up", 20.0, 10.0, None)));
        assert_eq!(t(1, touch::Phase::Up, 20.0, 10.0), None);
        let played = t(0, touch::Phase::Down, 5.0, 5.0).unwrap();
        assert!(played.get("dev").is_none(), "{played}");
        assert_eq!(touch_msg(3, "cancel", 1.0, 2.0, None), serde_json::json!({"t": "touch", "phase": "cancel", "x": 1.0, "y": 2.0, "dev": 3}));
    }

    // Settings › Accessibility's look stays on the GPU path: the filters
    // in its present pass recolour the composed screen as the CPU path's
    // filter does (within a level), the magnifier's picture is the CPU
    // path's byte for byte, and with every look off the composed screen
    // goes to the panel as it is.
    #[test]
    fn the_gpu_shows_a_look_as_the_cpu_path() {
        let Ok(fonts) = canvas::Fonts::load() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let fonts: &'static canvas::Fonts = Box::leak(Box::new(fonts));
        let (w, h, s) = (240, 320, 1.0);
        let Ok(g) = gpu::Gpu::headless(w, h) else {
            eprintln!("no GPU: skipped");
            return;
        };
        let mut gpu = Some(g);
        let frame = |extra: serde_json::Value| -> frame::Frame {
            let mut v = serde_json::json!({"screen": "a/list", "title": "Settings", "focus": 5, "body": (0..8).map(|i| serde_json::json!({"kind": "item", "title": format!("Row {i}"), "focused": i == 5})).collect::<Vec<_>>()});
            frame::merge(&mut v, &extra);
            serde_json::from_value(v).unwrap()
        };
        let mut st = paint::State::default();
        let mut layers = gpu::layers(gpu::Ask::Compose, w, h, fonts);
        let plain = frame(serde_json::json!({}));
        redraw(&mut layers, w, h, s, fonts, &plain, &mut st);
        let g = gpu.as_mut().unwrap();
        g.compose(&mut layers).unwrap();
        let screen = g.read(gpu::Pic::Screen(g.front()));
        let shown = |gpu: &mut Option<gpu::Gpu>, layers: &layers::Layers, f: &frame::Frame, st: &mut paint::State| {
            assert!(looks(gpu, layers, w, h, s, fonts, f, st).unwrap().is_none(), "nothing for the CPU to show");
            let g = gpu.as_mut().unwrap();
            g.present_into(g.shown(), None, (w, h), false, (0, 0), false)
        };
        let near = |a: &[u8], b: &[u8]| a.iter().zip(b).map(|(x, y)| x.abs_diff(*y)).max().unwrap_or(0);
        assert_eq!(shown(&mut gpu, &layers, &plain, &mut st), screen, "no look: the composed screen");
        for extra in [serde_json::json!({"invert": true}), serde_json::json!({"daltonize": "protanomaly"}), serde_json::json!({"invert": true, "daltonize": "tritanomaly"})] {
            let f = frame(extra.clone());
            let mut want = tiny_skia::Pixmap::from_vec(screen.clone(), tiny_skia::IntSize::from_wh(w, h).unwrap()).unwrap();
            look::Look::of(&f).filter(&mut want);
            assert!(near(&shown(&mut gpu, &layers, &f, &mut st), want.data()) <= 1, "{extra}");
        }
        let zoomed = frame(serde_json::json!({"magnify": 2}));
        let want = looked(layers.screen(), w, h, s, fonts, &zoomed, &mut st, true).expect("magnified");
        assert_eq!(shown(&mut gpu, &layers, &zoomed, &mut st), want.data(), "the CPU path's magnified picture");
        let both = frame(serde_json::json!({"magnify": 2, "invert": true}));
        let want = looked(layers.screen(), w, h, s, fonts, &both, &mut st, true).expect("magnified and inverted");
        assert!(near(&shown(&mut gpu, &layers, &both, &mut st), want.data()) <= 1);
        assert_eq!(shown(&mut gpu, &layers, &plain, &mut st), screen, "all off again");
    }

    // A burst's line on a panel says how many page flips it asked for and
    // saw complete so far, also when the burst was a single frame and
    // PHONE_PAINT_TRACE reports none of it (yocto/qemu-gui-drive.py).
    #[test]
    fn a_steps_line_counts_the_page_flips() {
        let b = Times { draws: vec![1.5], shown: vec![30.0], ..Times::default() };
        let line = steps_line(&b, (7, 6));
        assert_eq!(line["flips"], serde_json::json!([7, 6]));
        assert_eq!(line["draw"], serde_json::json!([1.5]));
        assert_eq!(line["present"], serde_json::json!([30.0]));
    }

    // With Settings › Accessibility's look off a frame's picture is the
    // frame as drawn (snapshots stay byte for byte); the magnifier draws
    // it again twice the size around the focus; the filters recolour.
    #[test]
    fn the_look_of_a_frame() {
        let Ok(fonts) = canvas::Fonts::load() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let fonts: &'static canvas::Fonts = Box::leak(Box::new(fonts));
        let frame = |extra: serde_json::Value| -> frame::Frame {
            let mut v = serde_json::json!({"screen": "a/list", "title": "Settings", "focus": 5, "body": (0..8).map(|i| serde_json::json!({"kind": "item", "title": format!("Row {i}"), "focused": i == 5})).collect::<Vec<_>>()});
            frame::merge(&mut v, &extra);
            serde_json::from_value(v).unwrap()
        };
        let (w, h, s) = (240, 320, 1.0);
        let mut st = paint::State::default();
        let mut cv = canvas::Canvas::new(w, h, s, fonts);
        let plain = frame(serde_json::json!({}));
        paint::draw(&mut cv, &plain, &mut st);
        assert!(looked(&cv.pm, w, h, s, fonts, &plain, &mut st, false).is_none(), "nothing to do: the drawn picture goes out");
        let zoomed = frame(serde_json::json!({"magnify": 2}));
        let out = looked(&cv.pm, w, h, s, fonts, &zoomed, &mut st, false).expect("magnified");
        let mut big = canvas::Canvas::new(2 * w, 2 * h, 2.0 * s, fonts);
        paint::draw(&mut big, &plain, &mut st);
        let at = look::window((w, h), s, 2.0, big.focus_box);
        assert!(at.1 > 0, "the focused row is low on the screen: the window moved down");
        assert_eq!(out.data(), look::crop(&big.pm, at, w, h).data());
        let inverted = looked(&cv.pm, w, h, s, fonts, &frame(serde_json::json!({"invert": true})), &mut st, false).expect("inverted");
        let (a, b) = (cv.pm.pixel(2, h - 2).unwrap(), inverted.pixel(2, h - 2).unwrap());
        assert!(a.red() < 40 && b.red() > 215, "the dark soft key bar turned light: {} → {}", a.red(), b.red());
    }

    thread_local! {
        static SENT: std::cell::RefCell<Vec<(Instant, serde_json::Value)>> = const { std::cell::RefCell::new(Vec::new()) };
    }

    fn kept(v: &serde_json::Value) {
        SENT.with(|s| s.borrow_mut().push((Instant::now(), v.clone())));
    }

    const LIVE: (u32, u32, f32) = (240, 320, 1.0);

    /// A page in a theme (its background tells it apart), as a frame
    /// message following the one before by a transition of kind numbered n
    /// ("": none).
    fn page(screen: &str, theme: &str, kind: &str, n: u64) -> Event {
        let mut v = serde_json::json!({"t": "frame", "screen": screen, "title": screen, "theme": theme, "body": [{"kind": "item", "title": "One"}]});
        if !kind.is_empty() {
            v["transition"] = serde_json::json!({"kind": kind, "n": n});
        }
        Event::Line(v.to_string())
    }

    /// What a renderer on a panel of no device at 60 Hz did with events fed
    /// to it, each so many ms after the start: each picture handed over and
    /// when, the messages it sent and when, when each event went in, and
    /// its gate's numbers (perf.rs).
    struct Seen {
        shown: Vec<(Instant, Vec<u8>)>,
        sent: Vec<(Instant, serde_json::Value)>,
        fed: Vec<Instant>,
        perf: serde_json::Value,
        spare: Vec<Vec<u8>>,
        woke: Vec<Instant>,
    }

    fn live(fonts: &'static canvas::Fonts, feed: Vec<(u64, Event)>, snaps: &str, prep: fn(&mut Renderer)) -> Seen {
        live_on(kms::Display::paced(LIVE.0, LIVE.1).unwrap(), fonts, feed, snaps, prep)
    }

    fn live_on(mut d: kms::Display, fonts: &'static canvas::Fonts, feed: Vec<(u64, Event)>, snaps: &str, prep: fn(&mut Renderer)) -> Seen {
        d.log = Some(Vec::new());
        let (tx, rx) = mpsc::channel();
        SENT.with(|s| s.borrow_mut().clear());
        let mut r = Renderer::new(LIVE, fonts, Some(d), None, gpu::Ask::Cpu, rx, kept);
        r.snap_dir = snaps.into();
        prep(&mut r);
        let t0 = Instant::now();
        let end = feed.last().map_or(0, |(ms, _)| *ms) + 500;
        let feeder = std::thread::spawn(move || {
            let mut fed = Vec::new();
            for (ms, ev) in feed.into_iter().chain([(end, Event::Eof)]) {
                std::thread::sleep((t0 + Duration::from_millis(ms)).saturating_duration_since(Instant::now()));
                fed.push(Instant::now());
                let _ = tx.send(ev);
            }
            fed
        });
        r.run();
        let fed = feeder.join().unwrap();
        let shown = r.display.as_mut().and_then(|d| d.log.take()).unwrap_or_default();
        Seen { shown, sent: SENT.with(|s| s.take()), fed, perf: r.summary(&r.play_now()), spare: std::mem::take(&mut r.spare), woke: std::mem::take(&mut r.woke) }
    }

    /// A page with a field being typed in (its cursor blinks), and more.
    fn typing(extra: serde_json::Value) -> Event {
        let mut v = serde_json::json!({"t": "frame", "screen": "t/note", "title": "Note", "status": {"time": "10:00", "battery": 50},
            "focus": 0, "body": [{"kind": "input", "label": "Text", "value": "abc", "focused": true}]});
        frame::merge(&mut v, &extra);
        Event::Line(v.to_string())
    }

    fn incoming() -> serde_json::Value {
        serde_json::json!({"overlay": {"kind": "incoming", "title": "Zhang San", "lines": ["Mobile"], "choices": ["Answer", "Decline"], "phase": 0.0, "period": 1500}})
    }

    /// A frame of v's JSON.
    fn framed(v: serde_json::Value) -> frame::Frame {
        serde_json::from_value(v).unwrap()
    }

    // What each kind of step allocates on the heap, at the product's
    // screen and the 6T's (37-motion.md §2.7): a transition's step and its
    // handing over next to nothing; an idle tick (the cursor, a spinner,
    // the pulse) its display list's recording, the same at either size,
    // never a picture of the screen; a scroll step at most the body band
    // it first reaches.
    #[test]
    fn what_a_step_allocates() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let list = |focus: i32| framed(serde_json::json!({"screen": "t/list", "title": "Settings", "status": {"time": "10:00", "battery": 50}, "focus": focus,
            "body": (0..40).map(|i| serde_json::json!({"kind": "item", "title": format!("Row {i}"), "subtitle": "Subtitle", "focused": i == focus})).collect::<Vec<_>>()}));
        let note = |extra: serde_json::Value| {
            let Event::Line(l) = typing(extra) else { unreachable!() };
            framed(serde_json::from_str(&l).unwrap())
        };
        for (w, h, s) in [(480, 640, 2.0), (1080, 2340, 4.5)] {
            let t0 = Instant::now();
            let at = |ms: u64| Some(t0 + Duration::from_millis(ms));
            let step = |a: &frame::Frame, b: &frame::Frame, ms: u64| {
                let mut layers = layers::Layers::new(w, h, fonts);
                let mut st = paint::State::default();
                st.now = at(0);
                redraw(&mut layers, w, h, s, fonts, a, &mut st);
                st.now = at(0);
                redraw(&mut layers, w, h, s, fonts, b, &mut st);
                st.now = at(ms);
                let (changed, n, bytes) = allocs(|| redraw(&mut layers, w, h, s, fonts, b, &mut st));
                (n, bytes, changed.len())
            };
            let typed = note(serde_json::json!({}));
            let row = |(n, b, c): (u64, u64, usize)| format!("{n} allocations, {:.1} KB, {c} rectangles", b as f64 / 1024.0);
            let idle = |what: &str, (n, b, c): (u64, u64, usize)| {
                eprintln!("{w}x{h}: {what}: {}", row((n, b, c)));
                assert!(n <= 200 && b <= 96 << 10, "{w}x{h}: {what}: {}", row((n, b, c)));
            };
            idle("the cursor blinks", step(&typed, &typed, 500));
            idle("nothing changed", step(&typed, &typed, 0));
            let busy = note(serde_json::json!({"busy": true}));
            idle("a spinner steps", step(&busy, &busy, 125));
            let call = note(incoming());
            idle("the pulse grows", step(&call, &call, 400));
            let band = (w * h * 4) as u64;
            for (what, a, b) in [("a scroll step", list(0), list(20)), ("a focus glide step", list(0), list(1))] {
                let (n, bytes, c) = step(&a, &b, 50);
                eprintln!("{w}x{h}: {what}: {}", row((n, bytes, c)));
                assert!(n <= 1000 && bytes <= band + (512 << 10), "{w}x{h}: {what}: {}", row((n, bytes, c)));
            }
            // A push, a step half-way.
            let mut layers = layers::Layers::new(w, h, fonts);
            let mut st = paint::State::default();
            redraw(&mut layers, w, h, s, fonts, &list(0), &mut st);
            let old = layers.screen().clone();
            redraw(&mut layers, w, h, s, fonts, &typed, &mut st);
            let plan = motion::Plan::new(motion::Kind::Push, &st, None, s, h as usize).unwrap();
            let new = layers.screen();
            let made = plan.made(Vec::new(), old.data(), new.data(), w as usize);
            let mut out = new.clone();
            let ((), n, b) = allocs(|| plan.step(out.data_mut(), old.data(), new.data(), &made, w as usize, 0.5));
            eprintln!("{w}x{h}: a push steps: {}", row((n, b, 0)));
            assert_eq!(n, 0, "{w}x{h}: a push's step allocates");
            let mut d = kms::Display::paced(w, h).unwrap();
            d.show(&old, None);
            let damage = [kms::Rect { x0: 0, y0: 0, x1: w as usize, y1: h as usize }];
            let ((), n, b) = allocs(|| d.show(&out, Some(&damage)));
            eprintln!("{w}x{h}: a step handed over: {}", row((n, b, 0)));
            assert!(n <= 4 && b <= 1024, "{w}x{h}: a step handed over: {}", row((n, b, 0)));
        }
    }

    // The panel off, nothing wakes the renderer but a message: not the
    // text cursor, a spinner, the charging battery or an overlay's phase,
    // nor a page flip the panel never completed (its event lost, or the
    // panel turned off first) of a frame that named an app's start; the
    // frames that come meanwhile wait for the panel to come on.
    #[test]
    fn the_panel_off_wakes_nothing() {
        timed(the_panel_off_wakes_nothing_once)
    }

    fn the_panel_off_wakes_nothing_once() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let start = serde_json::json!({"start": {"app": "com.phone.notes", "at": perf::mono().as_micros() as u64}, "busy": true, "status": {"charging": true}});
        let off = Event::Line(r#"{"t":"power","on":false}"#.into());
        let feed = vec![(0, typing(start.clone())), (400, off), (600, typing(incoming())), (900, typing(serde_json::json!({"status": {"time": "10:01", "charging": true}})))];
        let run = live_on(kms::Display::flipping(LIVE.0, LIVE.1).unwrap(), fonts, feed, "", |r| r.display.as_mut().unwrap().stall_flips());
        let (answered, _) = run.sent.iter().find(|(_, m)| m["t"] == "power").expect("the power answered");
        assert_eq!(run.sent.iter().find(|(_, m)| m["t"] == "power").unwrap().1["on"], false);
        let lit = run.woke.iter().filter(|t| **t < run.fed[1]).count();
        assert!(lit >= 3, "lit, the cursor, the spinner and the battery woke it: {lit} times");
        let off: Vec<u128> = run.woke.iter().filter(|t| *t > answered).map(|t| t.duration_since(*answered).as_millis()).collect();
        assert!(off.is_empty(), "the panel off, it woke {} times (ms after the power was answered): {off:?}", off.len());
    }

    // Lit and idle, the renderer wakes for the next change the panel
    // shows and for nothing else: the cursor's blink every CARET_MS; the
    // ringing pulse each time it grows a panel pixel, not each phase step.
    #[test]
    fn idle_it_wakes_only_to_show_a_change() {
        timed(idle_it_wakes_only_to_show_a_change_once)
    }

    fn idle_it_wakes_only_to_show_a_change_once() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let feed = vec![(0, typing(serde_json::json!({}))), (2000, typing(incoming())), (3600, typing(incoming()))];
        let run = live(fonts, feed, "", |_| {});
        let period = Duration::from_millis(2 * PERIOD_MS);
        for w in &run.woke {
            assert!(run.shown.iter().any(|(t, _)| t >= w && *t <= *w + period), "woke at {} ms and showed nothing new", w.duration_since(run.fed[0]).as_millis());
        }
        let within = |from: Instant, ms: u64| run.woke.iter().filter(|t| **t > from && **t <= from + Duration::from_millis(ms)).count();
        let blinks = within(run.fed[0] + Duration::from_millis(250), 1500);
        assert!((2..=4).contains(&blinks), "1.5 s of a blinking cursor: {blinks} wake-ups");
        // At scale 1 the pulse grows 10 panel pixels a cycle (1.5 s).
        let pulse = within(run.fed[1] + Duration::from_millis(50), 1500);
        assert!((8..=14).contains(&pulse), "a cycle of the ringing pulse: {pulse} wake-ups");
    }

    /// A row of the moving rows where each theme's page is its background
    /// alone, and those backgrounds.
    fn plain_row(fonts: &'static canvas::Fonts, themes: &[&str]) -> (usize, Vec<[u8; 4]>) {
        // A page's pixels and its moving rows.
        type Drawn = (Vec<[u8; 4]>, (usize, usize));
        let w = LIVE.0 as usize;
        let rows: Vec<Drawn> = themes
            .iter()
            .map(|t| {
                let Event::Line(l) = page("t/x", t, "", 0) else { unreachable!() };
                let f: frame::Frame = serde_json::from_str(&l).unwrap();
                let mut st = paint::State::default();
                let mut cv = canvas::Canvas::new(LIVE.0, LIVE.1, LIVE.2, fonts);
                paint::draw(&mut cv, &f, &mut st);
                (cv.pm.data().chunks_exact(4).map(|p| [p[0], p[1], p[2], p[3]]).collect(), paint::page_rows(&st, LIVE.2))
            })
            .collect();
        let (top, bottom) = rows[0].1;
        let y = (top..bottom).rev().find(|&y| rows.iter().all(|(px, _)| px[y * w..(y + 1) * w].iter().all(|p| *p == px[y * w]))).expect("a row of background");
        (y, rows.iter().map(|(px, _)| px[y * w]).collect())
    }

    fn dim(c: [u8; 4]) -> [u8; 4] {
        let d = |v: u8| ((v as u32 * 184) >> 8) as u8;
        [d(c[0]), d(c[1]), d(c[2]), c[3]]
    }

    /// Row y of a picture's pixels.
    fn row_of(pic: &[u8], y: usize) -> Vec<[u8; 4]> {
        let w = LIVE.0 as usize;
        pic[y * w * 4..(y + 1) * w * 4].chunks_exact(4).map(|p| [p[0], p[1], p[2], p[3]]).collect()
    }

    /// The first column of row y whose pixel is one of cs.
    fn first(pic: &[u8], y: usize, cs: &[[u8; 4]]) -> Option<usize> {
        row_of(pic, y).iter().position(|p| cs.contains(p))
    }

    fn fonts() -> Option<&'static canvas::Fonts> {
        canvas::Fonts::load().ok().map(|f| &*Box::leak(Box::new(f)))
    }

    const PERIOD_MS: u64 = 17;

    // The live tests run renderers at the panel's pace on real threads: one
    // at a time, and a crowded machine (a chain beside QEMU) gets three tries
    // at their bounds; input held back behind a motion fails every try.
    fn timed(test: fn()) {
        static ONE: std::sync::Mutex<()> = std::sync::Mutex::new(());
        let _one = ONE.lock().unwrap_or_else(|e| e.into_inner());
        for _ in 0..2 {
            if std::panic::catch_unwind(test).is_ok() {
                return;
            }
        }
        test();
    }

    // Back while a page is still sliding in: the page turns round where
    // the panel shows it and slides back out from there, in the share of
    // the time the way back is; it does not first finish coming in.
    #[test]
    fn a_frame_mid_transition_takes_over_from_what_shows() {
        timed(a_frame_mid_transition_takes_over_from_what_shows_once)
    }

    fn a_frame_mid_transition_takes_over_from_what_shows_once() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let (y, bg) = plain_row(fonts, &["retro", "light"]);
        let run = live(fonts, vec![(0, page("t/a", "retro", "", 0)), (300, page("t/b", "light", "push", 1)), (360, page("t/a", "retro", "pop", 2))], "", |_| {});
        let back = run.fed[2];
        // The step on its way when Back came may still show.
        let taken = back + Duration::from_millis(PERIOD_MS + 3);
        let edge = |pic: &[u8]| first(pic, y, &[bg[1]]).unwrap_or(LIVE.0 as usize);
        let at_back = run.shown.iter().filter(|(t, _)| *t <= taken).map(|(_, p)| edge(p)).min().unwrap();
        assert!((20..220).contains(&at_back), "the push was half-way when Back came: its page's edge at {at_back}");
        let after: Vec<(u64, usize)> = run.shown.iter().filter(|(t, _)| *t > taken).map(|(t, p)| (t.duration_since(back).as_millis() as u64, edge(p))).collect();
        assert!(after.iter().all(|&(_, e)| e + 1 >= at_back), "the page went on coming in after Back (edge at Back {at_back}): {after:?}");
        assert!(after.windows(2).all(|w| w[1].1 >= w[0].1), "it slides back out without stopping or turning: {after:?}");
        assert!(after.iter().filter(|&&(_, e)| e > at_back && e < LIVE.0 as usize).count() >= 2, "it slides, not jumps: {after:?}");
        let (last_ms, last) = run.shown.last().map(|(t, p)| (t.saturating_duration_since(back).as_millis() as u64, p)).unwrap();
        assert!(row_of(last, y).iter().all(|p| *p == bg[0]), "it ends on the page under it");
        assert!(last_ms <= 150 + 3 * PERIOD_MS, "the way back took {last_ms} ms: {after:?}");
    }

    /// A page of `rows` rows (none: its theme's background alone), coming
    /// in by kind.
    fn rows_page(screen: &str, theme: &str, rows: usize, kind: &str, n: u64) -> Event {
        let body: Vec<_> = (0..rows).map(|i| serde_json::json!({"kind": "item", "title": format!("Row {i}")})).collect();
        let mut v = serde_json::json!({"t": "frame", "screen": screen, "theme": theme, "body": body});
        if !kind.is_empty() {
            v["transition"] = serde_json::json!({"kind": kind, "n": n});
        }
        Event::Line(v.to_string())
    }

    /// A frame's picture drawn at once, and its moving rows.
    fn picture(fonts: &'static canvas::Fonts, ev: Event) -> (Vec<u8>, (usize, usize)) {
        let Event::Line(l) = ev else { unreachable!() };
        let f: frame::Frame = serde_json::from_str(&l).unwrap();
        let mut st = paint::State::default();
        let mut cv = canvas::Canvas::new(LIVE.0, LIVE.1, LIVE.2, fonts);
        paint::draw(&mut cv, &f, &mut st);
        (cv.pm.data().to_vec(), paint::page_rows(&st, LIVE.2))
    }

    // Back while the notification centre still comes down from under the
    // status bar: it turns round where the panel shows it and goes back up
    // from there, in the share of the time the way back is; its bottom
    // edge leads both ways, and the page under it stays put, dimmed (taken
    // over from the screen instead, the page under it would go up with it).
    #[test]
    fn a_page_from_the_top_turns_round_where_it_shows() {
        timed(a_page_from_the_top_turns_round_where_it_shows_once)
    }

    fn a_page_from_the_top_turns_round_where_it_shows_once() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let (centre, (top, bottom)) = picture(fonts, rows_page("t/n", "light", 0, "", 0));
        let (under, _) = picture(fonts, rows_page("t/a", "retro", 12, "", 0));
        let x = (0..LIVE.0 as usize).rev().find(|&x| (top..bottom).all(|y| row_of(&centre, y)[x] == row_of(&centre, top)[x])).expect("a column of background");
        let bg = row_of(&centre, top)[x];
        let mut dimmed = Vec::new();
        motion::dimmed(&mut dimmed, &under);
        let feed = vec![(0, rows_page("t/a", "retro", 12, "", 0)), (300, rows_page("t/n", "light", 0, "drop", 1)), (360, rows_page("t/a", "retro", 12, "lift", 2))];
        let run = live(fonts, feed, "", |_| {});
        let (came, back) = (run.fed[1], run.fed[2]);
        let rows = |pic: &[u8], ys: std::ops::Range<usize>| ys.map(|y| row_of(pic, y)).collect::<Vec<_>>();
        // How far down the centre shows: its rows, then the page under it.
        let edge = |pic: &[u8]| (top..bottom).find(|&y| row_of(pic, y)[x] != bg).unwrap_or(bottom);
        let moving: Vec<&(Instant, Vec<u8>)> = run.shown.iter().filter(|(t, p)| *t > came && rows(p, top..bottom) != rows(&under, top..bottom)).collect();
        for (t, p) in &moving {
            let e = edge(p);
            assert!(rows(p, e..bottom) == rows(&dimmed, e..bottom), "{} ms in: under the centre's edge at {e}, the page under it, dimmed where it was", t.saturating_duration_since(came).as_millis());
        }
        let taken = back + Duration::from_millis(PERIOD_MS + 3);
        let down: Vec<usize> = moving.iter().filter(|(t, _)| *t <= taken).map(|(_, p)| edge(p)).collect();
        assert!(down.windows(2).all(|w| w[1] >= w[0]), "it came down: {down:?}");
        let at_back = down.iter().copied().max().unwrap_or(top);
        assert!(at_back > top + 4 && at_back + 4 < bottom, "it was part way down when Back came: {at_back} in {top}..{bottom}: {down:?}");
        let after: Vec<(u64, usize)> = moving.iter().filter(|(t, _)| *t > taken).map(|(t, p)| (t.duration_since(back).as_millis() as u64, edge(p))).collect();
        assert!(after.iter().all(|&(_, e)| e <= at_back + 1), "it went on coming down after Back (edge at Back {at_back}): {after:?}");
        assert!(after.windows(2).all(|w| w[1].1 <= w[0].1), "it goes back up without stopping or turning: {after:?}");
        assert!(after.iter().filter(|&&(_, e)| e > top && e < at_back).count() >= 2, "it slides, not jumps: {after:?}");
        let (last_ms, last) = run.shown.last().map(|(t, p)| (t.saturating_duration_since(back).as_millis() as u64, p)).unwrap();
        assert!(rows(last, top..bottom) == rows(&under, top..bottom), "it ends on the page under it, not dimmed");
        assert!(last_ms <= 150 + 3 * PERIOD_MS, "the way back took {last_ms} ms: {after:?}");
    }

    // Back twice in a row: the second takes over from what the panel shows
    // at the speed it moves, the page in between leaving with the one on
    // top; it never rests on the screen, and the whole is a Back's time
    // after the second, not two Backs' one after the other.
    #[test]
    fn two_backs_in_a_row_are_one_motion_at_the_speed_shown() {
        timed(two_backs_in_a_row_are_one_motion_at_the_speed_shown_once)
    }

    fn two_backs_in_a_row_are_one_motion_at_the_speed_shown_once() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let (y, bg) = plain_row(fonts, &["", "retro", "light"]);
        let feed = vec![
            (0, page("t/h", "", "", 0)),
            (250, page("t/a", "retro", "push", 1)),
            (600, page("t/b", "light", "push", 2)),
            (950, page("t/a", "retro", "pop", 3)),
            (995, page("t/h", "", "pop", 4)),
        ];
        let run = live(fonts, feed, "", |_| {});
        let (back, again) = (run.fed[3], run.fed[4]);
        let ms = |t: Instant| t.saturating_duration_since(back).as_secs_f32() * 1000.0;
        let top_edge = |pic: &[u8]| first(pic, y, &[bg[2]]).unwrap_or(LIVE.0 as usize) as f32;
        let mid_edge = |pic: &[u8]| first(pic, y, &[bg[1], dim(bg[1])]).unwrap_or(LIVE.0 as usize) as f32;
        let before: Vec<(f32, f32)> = run.shown.iter().filter(|(t, _)| *t > back && *t <= again).map(|(t, p)| (ms(*t), top_edge(p))).collect();
        assert!(before.len() >= 2, "the first Back showed steps: {before:?}");
        let [(t0, e0), (t1, e1)] = [before[before.len() - 2], before[before.len() - 1]];
        let speed = (e1 - e0) / (t1 - t0);
        assert!(speed > 0.5, "the page on top slid out at {speed} px/ms: {before:?}");
        let after: Vec<(f32, f32, &[u8])> = run.shown.iter().filter(|(t, _)| *t > again).map(|(t, p)| (ms(*t) - ms(again), mid_edge(p), p.as_slice())).collect();
        let mids: Vec<(f32, f32)> = after.iter().map(|&(t, e, _)| (t, e)).collect();
        assert!(mids.iter().any(|&(t, e)| e > 0.0 && t <= 3.0 * PERIOD_MS as f32), "the page in between did not start leaving at once: {mids:?}");
        let moving: Vec<(f32, f32)> = mids.iter().copied().filter(|&(_, e)| e > 0.0).take(2).collect();
        let [(a0, m0), (a1, m1)] = [moving[0], moving[1]];
        let moved = (m1 - m0) / (a1 - a0);
        assert!(moved >= 0.5 * speed && moved <= 1.6 * speed, "the page in between left at {moved} px/ms, the one on top had {speed}: {mids:?}");
        assert!(mids.windows(2).all(|w| w[1].1 >= w[0].1), "it leaves without stopping or turning: {mids:?}");
        assert!(after.iter().all(|(_, _, p)| !row_of(p, y).iter().all(|c| *c == bg[1])), "the page in between rested on the screen: {mids:?}");
        let (last_ms, last) = run.shown.last().map(|(t, p)| (t.saturating_duration_since(again).as_millis() as u64, p)).unwrap();
        assert!(row_of(last, y).iter().all(|p| *p == bg[0]), "it ends on the first page");
        assert!(last_ms <= 150 + 3 * PERIOD_MS, "the second Back took {last_ms} ms more: {mids:?}");
    }

    // A finger on the touchscreen while a page slides in goes to the Shell
    // at once, not after the motion, and so does the answer to a "rate"; a
    // snapshot asked for meanwhile is the page settled.
    #[test]
    fn input_during_a_transition_goes_to_the_shell_at_once() {
        timed(input_during_a_transition_goes_to_the_shell_at_once_once)
    }

    fn input_during_a_transition_goes_to_the_shell_at_once_once() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let dir = std::env::temp_dir().join(format!("paint-live-{}", std::process::id()));
        let stamp = || perf::Stamp::now(perf::Source::Kernel);
        let feed = vec![
            (0, page("t/a", "retro", "", 0)),
            (300, page("t/b", "light", "push", 1)),
            (330, Event::Touch(1, touch::Phase::Down, 120.0, 200.0, stamp())),
            (345, Event::Touch(1, touch::Phase::Move, 140.0, 200.0, stamp())),
            (360, Event::Touch(1, touch::Phase::Up, 140.0, 200.0, stamp())),
            (370, Event::Line(r#"{"t":"snap","name":"mid"}"#.into())),
            (380, Event::Line(r#"{"t":"rate","hz":120}"#.into())),
        ];
        let run = live(fonts, feed, &dir.to_string_lossy(), |_| {});
        let push_ends = run.fed[1] + Duration::from_millis(180);
        let rated = run.sent.iter().find(|(_, m)| m["t"] == "rate").map(|(t, m)| (t.saturating_duration_since(run.fed[6]).as_millis() as u64, m.clone())).unwrap();
        assert!(rated.0 <= 2 * PERIOD_MS && rated.1["hz"] == 120, "the rate answered {} ms after it came: {}", rated.0, rated.1);
        let touches: Vec<(String, u64)> = run.sent.iter().filter(|(_, m)| m["t"] == "touch").map(|(t, m)| (m["phase"].as_str().unwrap_or("").to_string(), t.saturating_duration_since(run.fed[2]).as_millis() as u64)).collect();
        assert_eq!(touches.iter().map(|(p, _)| p.as_str()).collect::<Vec<_>>(), ["down", "move", "up"]);
        for ((phase, ms), fed) in touches.iter().zip(&run.fed[2..5]) {
            let late = ms.saturating_sub(fed.duration_since(run.fed[2]).as_millis() as u64);
            assert!(late <= 2 * PERIOD_MS, "the finger's {phase} went to the Shell {late} ms after it came: {touches:?}");
        }
        assert!(run.sent.iter().any(|(t, m)| m["t"] == "touch" && *t < push_ends), "all after the push");
        let snapped = run.sent.iter().find(|(_, m)| m["t"] == "snapped").map(|(_, m)| m.clone()).unwrap();
        assert_eq!(snapped["err"], "", "{snapped}");
        let png = tiny_skia::Pixmap::load_png(dir.join("mid.png")).unwrap();
        let Event::Line(l) = page("t/b", "light", "", 0) else { unreachable!() };
        let mut cv = canvas::Canvas::new(LIVE.0, LIVE.1, LIVE.2, fonts);
        paint::draw(&mut cv, &serde_json::from_str(&l).unwrap(), &mut paint::State::default());
        assert!(png.data() == cv.pm.data(), "the snapshot is the page settled");
        let _ = std::fs::remove_dir_all(&dir);
    }

    // A finger that comes down while a list scrolls goes to the Shell at
    // once, on the row the panel shows under it then: neither the one under
    // it before the scroll nor the one the scroll ends with.
    #[test]
    fn a_touch_during_a_scroll_is_on_what_shows() {
        timed(a_touch_during_a_scroll_is_on_what_shows_once)
    }

    fn a_touch_during_a_scroll_is_on_what_shows_once() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let list = |focus: i32| serde_json::json!({"t": "frame", "screen": "a/list", "title": "Settings", "focus": focus, "body": (0..30).map(|i| serde_json::json!({"kind": "item", "title": format!("Row {i}"), "focused": i == focus})).collect::<Vec<_>>()});
        let (x, y) = (120.0, 160.0);
        let settled = |focus| {
            let mut st = paint::State::default();
            paint::draw(&mut canvas::Canvas::new(LIVE.0, LIVE.1, LIVE.2, fonts), &serde_json::from_value(list(focus)).unwrap(), &mut st);
            paint::hit(&st, x, y).json()
        };
        let stamp = || perf::Stamp::now(perf::Source::Kernel);
        let feed = vec![
            (0, Event::Line(list(0).to_string())),
            (300, Event::Line(list(29).to_string())),
            (330, Event::Touch(1, touch::Phase::Down, x, y, stamp())),
            (345, Event::Touch(1, touch::Phase::Up, x, y, stamp())),
        ];
        let run = live(fonts, feed, ".", |_| {});
        let (at, down) = run.sent.iter().find(|(_, m)| m["t"] == "touch" && m["phase"] == "down").unwrap();
        let late = at.saturating_duration_since(run.fed[2]).as_millis() as u64;
        assert!(late <= 2 * PERIOD_MS, "the finger went to the Shell {late} ms after it came");
        assert_ne!(down["hit"], settled(0), "on the row before the scroll");
        assert_ne!(down["hit"], settled(29), "on the row the scroll ends with");
    }

    // Steps that take a period or more (a big screen, a busy CPU: each is
    // due as soon as the one before is handed over) still let what comes
    // in through between two of them.
    #[test]
    fn slow_steps_do_not_hold_up_input() {
        timed(slow_steps_do_not_hold_up_input_once)
    }

    fn slow_steps_do_not_hold_up_input_once() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let stamp = || perf::Stamp::now(perf::Source::Kernel);
        let feed = vec![
            (0, page("t/a", "retro", "", 0)),
            (300, page("t/b", "light", "push", 1)),
            (340, Event::Touch(1, touch::Phase::Down, 120.0, 200.0, stamp())),
            (360, Event::Touch(1, touch::Phase::Up, 120.0, 200.0, stamp())),
        ];
        let run = live(fonts, feed, ".", |r| r.cost = Duration::from_millis(200));
        let moved = run.shown.iter().filter(|(t, _)| *t > run.fed[1]).count();
        assert!(moved >= 5, "the push did not step: {moved} pictures");
        let at = run.sent.iter().find(|(_, m)| m["t"] == "touch").map(|(t, _)| *t).unwrap();
        let late = at.saturating_duration_since(run.fed[2]).as_millis() as u64;
        assert!(late <= 2 * PERIOD_MS, "the finger went to the Shell {late} ms after it came");
    }

    // A frame without a transition of its own while a page slides in (the
    // clock moving on) is on the panel at the next step, the status bar
    // beside the moving rows too, and the page slides on.
    #[test]
    fn a_frame_carried_mid_transition_shows_at_the_next_step() {
        timed(a_frame_carried_mid_transition_shows_at_the_next_step_once)
    }

    fn a_frame_carried_mid_transition_shows_at_the_next_step_once() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let (y, bg) = plain_row(fonts, &["retro", "light"]);
        let Event::Line(l) = page("t/b", "light", "", 0) else { unreachable!() };
        let mut ticked: serde_json::Value = serde_json::from_str(&l).unwrap();
        ticked["status"] = serde_json::json!({"time": "12:34"});
        let run = live(fonts, vec![(0, page("t/a", "retro", "", 0)), (300, page("t/b", "light", "push", 1)), (330, Event::Line(ticked.to_string()))], "", |_| {});
        let mut cv = canvas::Canvas::new(LIVE.0, LIVE.1, LIVE.2, fonts);
        let mut st = paint::State::default();
        paint::draw(&mut cv, &serde_json::from_value(ticked).unwrap(), &mut st);
        let bar = paint::page_rows(&st, LIVE.2).0 * LIVE.0 as usize * 4;
        let has_clock = |p: &[u8]| p[..bar] == cv.pm.data()[..bar];
        let (at, pic) = run.shown.iter().find(|(_, p)| has_clock(p)).expect("the clock never showed");
        // Counted in pictures, not ms: on a crowded machine a step takes longer, the order stays.
        let before = run.shown.iter().filter(|(t, _)| *t > run.fed[2] && t < at).count();
        assert!(before <= 1, "the clock showed {before} pictures after its frame came");
        assert!(!row_of(pic, y).iter().all(|p| *p == bg[1]), "the push had ended by then");
        assert!(run.shown.iter().filter(|(t, _)| t > at).all(|(_, p)| has_clock(p)), "the clock went away again");
        assert!(run.shown.last().is_some_and(|(_, p)| p[..] == cv.pm.data()[..]), "it ends on the frame carried");
    }

    // Back pressed while a page slides in reaches the panel a period or two
    // later, not after the push, and the gate (perf.rs) counts it as a key
    // made during a transition.
    #[test]
    fn a_key_during_a_transition_reaches_the_panel_at_once() {
        timed(a_key_during_a_transition_reaches_the_panel_at_once_once)
    }

    fn a_key_during_a_transition_reaches_the_panel_at_once_once() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let Event::Line(l) = page("t/a", "retro", "pop", 2) else { unreachable!() };
        let mut back: serde_json::Value = serde_json::from_str(&l).unwrap();
        let (now, mono) = (Instant::now(), perf::mono());
        let made = perf::Stamp { at: mono + Duration::from_millis(355), src: perf::Source::Play };
        back["in"] = serde_json::json!([perf::INPUTS.add(perf::Kind::Key, made)]);
        let run = live(fonts, vec![(0, page("t/a", "retro", "", 0)), (300, page("t/b", "light", "push", 1)), (360, Event::Line(back.to_string()))], "", |_| {});
        let k = &run.perf["key_in_transition"];
        assert_eq!(k["n"].as_u64(), Some(1), "{}", run.perf);
        // From when its frame came (the renderer's start-up comes between).
        let came = (mono + run.fed[2].duration_since(now)).saturating_sub(made.at).as_secs_f64() * 1000.0;
        let late = k["max"].as_f64().unwrap_or(f64::MAX) - came;
        assert!(late <= (2 * PERIOD_MS) as f64, "on the panel {late:.1} ms after its frame came: {}", run.perf);
    }

    // A transition on the CPU path draws in the memory the last one left
    // (`Renderer::spare`; a fresh picture's pages cost a few ms at a whole
    // panel's size), whatever was in it, and gives it back at its end.
    #[test]
    fn a_transition_draws_in_the_memory_the_last_one_left() {
        timed(a_transition_draws_in_the_memory_the_last_one_left_once)
    }

    const LEFT: [u8; 4] = [1, 2, 3, 4];

    thread_local! {
        static LEFT_AT: std::cell::RefCell<Vec<usize>> = const { std::cell::RefCell::new(Vec::new()) };
    }

    fn a_transition_draws_in_the_memory_the_last_one_left_once() {
        let Some(fonts) = fonts() else {
            eprintln!("no fonts: skipped");
            return;
        };
        let run = live(fonts, vec![(0, page("t/a", "retro", "", 0)), (300, page("t/b", "light", "push", 1))], "", |r| {
            r.spare = (0..SPARE).map(|_| LEFT.repeat((LIVE.0 * LIVE.1) as usize)).collect();
            LEFT_AT.with(|a| *a.borrow_mut() = r.spare.iter().map(|b| b.as_ptr() as usize).collect());
        });
        let left = |b: &[u8]| b.chunks_exact(4).filter(|p| *p == LEFT).count();
        assert!(run.shown.len() > 4, "the push stepped: {} pictures", run.shown.len());
        assert!(run.shown.iter().all(|(_, p)| left(p) == 0), "nothing of what was in the memory shows");
        let mut at: Vec<usize> = run.spare.iter().map(|b| b.as_ptr() as usize).collect();
        let mut want = LEFT_AT.with(|a| a.borrow().clone());
        at.sort();
        want.sort();
        assert_eq!(at, want, "the same memory, given back");
        assert!(run.spare.iter().all(|b| left(b) == 0), "each held a picture of the push");
    }
}
