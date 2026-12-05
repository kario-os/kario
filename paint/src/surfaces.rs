//! Media surfaces (feature "shm"): the shell hands over shared memory, one
//! memfd per media stream, on the side channel (a socket it passes as a
//! file descriptor at start). mediad writes the frames there; a frame names
//! the surface and the pixels never travel through the shell.
//!
//! A frame that stops naming a surface is followed by {"t":"drop","id"}
//! (no descriptor): the mapping goes, so photo thumbnails scrolled away
//! cost nothing.
//!
//! Layout as media/surface.go writes it: a 32-byte header ("PHSURF1\0",
//! width, height, latest slot, the two slots' frame numbers, little
//! endian), then two slots of width × height × 3 bytes of RGB.

use std::collections::HashMap;
use std::sync::atomic::{AtomicI32, AtomicU32, Ordering};
use std::sync::{Mutex, OnceLock};

use serde::Deserialize;

const MAGIC: &[u8; 8] = b"PHSURF1\0";
const HEADER: usize = 32;
// MAX_SIDE bounds a side as media/surface.go's surfaceSide does, so the
// size computed from it cannot overflow.
const MAX_SIDE: u32 = 1 << 15;

struct Surface {
    base: usize, // the mapping's address (read-only, shared)
    len: usize,
    w: u32,
    h: u32,
}

fn table() -> &'static Mutex<HashMap<String, Surface>> {
    static T: OnceLock<Mutex<HashMap<String, Surface>>> = OnceLock::new();
    T.get_or_init(Default::default)
}

#[derive(Deserialize)]
struct Hello {
    t: String,
    id: String,
    w: u32,
    h: u32,
}

static SIDE: AtomicI32 = AtomicI32::new(-1);

// Held while messages are taken off the side channel and registered, so a
// pump finds each one either still queued or registered.
fn reading() -> &'static Mutex<()> {
    static R: OnceLock<Mutex<()>> = OnceLock::new();
    R.get_or_init(Default::default)
}

/// Receives surfaces on fd until the shell closes the channel.
pub fn listen(fd: i32) {
    SIDE.store(fd, Ordering::Release);
    std::thread::spawn(move || loop {
        let mut p = libc::pollfd { fd, events: libc::POLLIN, revents: 0 };
        // SAFETY: one pollfd, alive for the call.
        if unsafe { libc::poll(&mut p, 1, -1) } < 0 {
            if std::io::Error::last_os_error().kind() == std::io::ErrorKind::Interrupted {
                continue;
            }
            return;
        }
        if !drain(fd) {
            return;
        }
    });
}

/// Registers what the side channel holds now: a frame names a surface
/// that is not registered yet. The shell sends a surface before the first
/// frame that names it, so it is queued there or being registered; without
/// this the frame (or a snapshot right after it) shows the tile without it,
/// and nothing draws it again.
fn pump() {
    let fd = SIDE.load(Ordering::Acquire);
    if fd >= 0 {
        drain(fd);
    }
}

// drain takes every message queued on fd; false once the shell closed it.
fn drain(fd: i32) -> bool {
    let _g = reading().lock().unwrap();
    loop {
        match recv(fd) {
            Recv::Msg(msg, fds) => match fds.as_slice() {
                [] => drop_surface(&msg),
                [sfd] => register(&msg, *sfd),
                // The shell sends one surface a message: this one is none of its.
                more => more.iter().for_each(|&f| unsafe {
                    libc::close(f);
                }),
            },
            Recv::Empty => return true,
            Recv::Closed => return false,
        }
    }
}

enum Recv {
    // Every descriptor the message carried, to keep or close.
    Msg(Vec<u8>, Vec<i32>),
    Empty,
    Closed,
}

fn recv(fd: i32) -> Recv {
    let mut buf = [0u8; 512];
    let mut ctl = [0u64; 8];
    let mut iov = libc::iovec { iov_base: buf.as_mut_ptr().cast(), iov_len: buf.len() };
    // SAFETY: msghdr points at the buffers above, alive for the call.
    unsafe {
        let mut m: libc::msghdr = std::mem::zeroed();
        m.msg_iov = &mut iov;
        m.msg_iovlen = 1;
        m.msg_control = ctl.as_mut_ptr().cast();
        m.msg_controllen = std::mem::size_of_val(&ctl) as _;
        let n = loop {
            let n = libc::recvmsg(fd, &mut m, libc::MSG_CMSG_CLOEXEC | libc::MSG_DONTWAIT);
            if n >= 0 {
                break n;
            }
            match std::io::Error::last_os_error().kind() {
                std::io::ErrorKind::Interrupted => continue,
                std::io::ErrorKind::WouldBlock => return Recv::Empty,
                _ => return Recv::Closed,
            }
        };
        if n == 0 {
            return Recv::Closed;
        }
        let mut got = Vec::new();
        let mut c = libc::CMSG_FIRSTHDR(&m);
        while !c.is_null() {
            if (*c).cmsg_level == libc::SOL_SOCKET && (*c).cmsg_type == libc::SCM_RIGHTS {
                let n = ((*c).cmsg_len as usize - libc::CMSG_LEN(0) as usize) / std::mem::size_of::<i32>();
                for i in 0..n {
                    got.push(std::ptr::read_unaligned((libc::CMSG_DATA(c) as *const i32).add(i)));
                }
            }
            c = libc::CMSG_NXTHDR(&m, c);
        }
        Recv::Msg(buf[..n as usize].to_vec(), got)
    }
}

fn register(msg: &[u8], fd: i32) {
    let close = || unsafe { libc::close(fd) };
    let Ok(h) = serde_json::from_slice::<Hello>(msg) else {
        close();
        return;
    };
    if h.w > MAX_SIDE || h.h > MAX_SIDE {
        close();
        return;
    }
    let len = HEADER + 2 * (h.w as usize) * (h.h as usize) * 3;
    // SAFETY: a fresh read-only shared mapping of the memfd; its size is
    // sealed, so the mapping stays valid after the fd is closed.
    let base = unsafe {
        let mut st: libc::stat = std::mem::zeroed();
        if h.t != "surface" || libc::fstat(fd, &mut st) != 0 || (st.st_size as usize) < len {
            close();
            return;
        }
        // Its maker could shrink an unsealed one under the mapping: SIGBUS.
        let seals = libc::fcntl(fd, libc::F_GET_SEALS);
        if seals < 0 || seals & libc::F_SEAL_SHRINK == 0 {
            eprintln!("phone-paint: surface {}: its size is not sealed, not shown", h.id);
            close();
            return;
        }
        let p = libc::mmap(std::ptr::null_mut(), len, libc::PROT_READ, libc::MAP_SHARED, fd, 0);
        close();
        if p == libc::MAP_FAILED {
            return;
        }
        p as usize
    };
    let head = unsafe { std::slice::from_raw_parts(base as *const u8, 16) };
    if &head[..8] != MAGIC || u32::from_le_bytes(head[8..12].try_into().unwrap()) != h.w || u32::from_le_bytes(head[12..16].try_into().unwrap()) != h.h {
        unsafe { libc::munmap(base as *mut _, len) };
        return;
    }
    let old = table().lock().unwrap().insert(h.id, Surface { base, len, w: h.w, h: h.h });
    if let Some(o) = old {
        unsafe { libc::munmap(o.base as *mut _, o.len) };
    }
}

#[derive(Deserialize)]
struct Drop {
    t: String,
    id: String,
}

fn drop_surface(msg: &[u8]) {
    let Ok(d) = serde_json::from_slice::<Drop>(msg) else { return };
    if d.t != "drop" {
        return;
    }
    if let Some(o) = table().lock().unwrap().remove(&d.id) {
        unsafe { libc::munmap(o.base as *mut _, o.len) };
    }
}

/// The newest complete frame of the surface a frame names, registering
/// what the side channel holds first if it is not registered yet.
pub fn get(id: &str) -> Option<(u32, u32, Vec<u8>)> {
    rgb(id).or_else(|| {
        pump();
        rgb(id)
    })
}

/// The newest complete frame of a surface: width, height, RGB.
pub fn rgb(id: &str) -> Option<(u32, u32, Vec<u8>)> {
    let mut out = None;
    view(id, |w, h, px| out = Some((w, h, px.to_vec())))?;
    out
}

/// A surface's size, registering what the side channel holds first if it
/// is not registered yet.
pub fn size(id: &str) -> Option<(u32, u32)> {
    let of = || table().lock().unwrap().get(id).map(|s| (s.w, s.h));
    of().or_else(|| {
        pump();
        of()
    })
}

/// Calls f with the newest frame of a surface where it is (width, height,
/// RGB rows: to read, not keep) until f read one whole, the writer not
/// having written its slot meanwhile; returns its frame number, None
/// without the surface or a whole frame in three tries.
pub fn view(id: &str, mut f: impl FnMut(u32, u32, &[u8])) -> Option<u32> {
    let t = table().lock().unwrap();
    let s = t.get(id)?;
    let word = |at: usize| unsafe { &*((s.base + at) as *const AtomicU32) };
    let size = (s.w as usize) * (s.h as usize) * 3;
    for _ in 0..3 {
        let slot = (word(16).load(Ordering::Acquire) & 1) as usize;
        let seq = word(20 + 4 * slot).load(Ordering::Acquire);
        // SAFETY: the slot is inside the mapping, whose size was checked.
        f(s.w, s.h, unsafe { std::slice::from_raw_parts((s.base + HEADER + slot * size) as *const u8, size) });
        if word(20 + 4 * slot).load(Ordering::Acquire) == seq {
            return Some(seq);
        }
    }
    None
}

/// A surface registered as the shell hands one over, written as mediad
/// writes one (media/surface.go's Publish): for other modules' tests.
#[cfg(test)]
pub struct Fake {
    mem: *mut u8,
    len: usize,
    size: usize,
}

#[cfg(test)]
impl Fake {
    pub fn new(id: &str, w: u32, h: u32) -> Fake {
        let size = (w * h * 3) as usize;
        let len = HEADER + 2 * size;
        // SAFETY: a fresh memfd of len bytes, sealed, mapped once for
        // writing; the descriptor goes to register, which maps it and closes it.
        unsafe {
            let fd = libc::memfd_create(c"surface-fake".as_ptr(), libc::MFD_CLOEXEC | libc::MFD_ALLOW_SEALING);
            assert!(fd >= 0 && libc::ftruncate(fd, len as i64) == 0);
            assert_eq!(libc::fcntl(fd, libc::F_ADD_SEALS, libc::F_SEAL_SHRINK | libc::F_SEAL_GROW), 0);
            let mem = libc::mmap(std::ptr::null_mut(), len, libc::PROT_READ | libc::PROT_WRITE, libc::MAP_SHARED, fd, 0);
            assert_ne!(mem, libc::MAP_FAILED);
            let mem = mem as *mut u8;
            let head = std::slice::from_raw_parts_mut(mem, 16);
            head[..8].copy_from_slice(MAGIC);
            head[8..12].copy_from_slice(&w.to_le_bytes());
            head[12..16].copy_from_slice(&h.to_le_bytes());
            register(format!(r#"{{"t":"surface","id":"{id}","w":{w},"h":{h}}}"#).as_bytes(), fd);
            Fake { mem, len, size }
        }
    }

    /// Frame seq (w × h × 3 bytes of RGB) into the slot not shown, made the
    /// newest.
    pub fn publish(&self, seq: u32, rgb: &[u8]) {
        // SAFETY: the header's words and the slots are inside the mapping.
        unsafe {
            let word = |at: usize| &*(self.mem.add(at) as *const AtomicU32);
            let next = 1 - (word(16).load(Ordering::Acquire) & 1) as usize;
            std::ptr::copy_nonoverlapping(rgb.as_ptr(), self.mem.add(HEADER + next * self.size), self.size.min(rgb.len()));
            word(20 + 4 * next).store(seq, Ordering::Release);
            word(16).store(next as u32, Ordering::Release);
        }
    }
}

#[cfg(test)]
impl std::ops::Drop for Fake {
    fn drop(&mut self) {
        // SAFETY: mapped in new, unmapped once.
        unsafe { libc::munmap(self.mem.cast(), self.len) };
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn pair() -> (i32, i32) {
        let mut fds = [0i32; 2];
        // SAFETY: fds has room for the two descriptors.
        assert_eq!(unsafe { libc::socketpair(libc::AF_UNIX, libc::SOCK_SEQPACKET | libc::SOCK_CLOEXEC, 0, fds.as_mut_ptr()) }, 0);
        (fds[0], fds[1])
    }

    // memfd is a surface as media/surface.go lays one out: len bytes, the
    // header saying w × h, its size sealed or not.
    fn memfd(name: &std::ffi::CStr, w: u32, h: u32, len: usize, seal: bool) -> i32 {
        let mut head = [0u8; 16];
        head[..8].copy_from_slice(MAGIC);
        head[8..12].copy_from_slice(&w.to_le_bytes());
        head[12..16].copy_from_slice(&h.to_le_bytes());
        // SAFETY: a fresh memfd, written through its descriptor; head outlives the call.
        unsafe {
            let fd = libc::memfd_create(name.as_ptr(), libc::MFD_CLOEXEC | libc::MFD_ALLOW_SEALING);
            assert!(fd >= 0 && libc::ftruncate(fd, len as i64) == 0);
            assert_eq!(libc::pwrite(fd, head.as_ptr().cast(), head.len(), 0), head.len() as isize);
            if seal {
                assert_eq!(libc::fcntl(fd, libc::F_ADD_SEALS, libc::F_SEAL_SHRINK | libc::F_SEAL_GROW), 0);
            }
            fd
        }
    }

    // send_fds sends msg with fds on the side channel and closes them.
    fn send_fds(sock: i32, msg: &[u8], fds: &[i32]) {
        let n = std::mem::size_of_val(fds) as u32;
        // SAFETY: the buffers outlive the calls; the control buffer has room for the fds.
        unsafe {
            let mut iov = libc::iovec { iov_base: msg.as_ptr() as *mut _, iov_len: msg.len() };
            let space = libc::CMSG_SPACE(n) as usize;
            let mut ctl = vec![0u8; space];
            let mut m: libc::msghdr = std::mem::zeroed();
            m.msg_iov = &mut iov;
            m.msg_iovlen = 1;
            m.msg_control = ctl.as_mut_ptr().cast();
            m.msg_controllen = space as _;
            let c = libc::CMSG_FIRSTHDR(&m);
            (*c).cmsg_level = libc::SOL_SOCKET;
            (*c).cmsg_type = libc::SCM_RIGHTS;
            (*c).cmsg_len = libc::CMSG_LEN(n) as _;
            std::ptr::copy_nonoverlapping(fds.as_ptr(), libc::CMSG_DATA(c).cast::<i32>(), fds.len());
            assert!(libc::sendmsg(sock, &m, libc::MSG_NOSIGNAL) > 0);
            fds.iter().for_each(|&fd| {
                libc::close(fd);
            });
        }
    }

    fn hello(id: &str, w: u32, h: u32) -> Vec<u8> {
        format!(r#"{{"t":"surface","id":"{id}","w":{w},"h":{h}}}"#).into_bytes()
    }

    // send is the shell's side: a sealed surface, slot 0 filled with v, and its hello.
    fn send(sock: i32, id: &str, w: u32, h: u32, v: u8) {
        let size = (w * h * 3) as usize;
        let fd = memfd(c"surface-test", w, h, HEADER + 2 * size, true);
        let slot = vec![v; size];
        // SAFETY: slot outlives the call; the slot is inside the memfd's size.
        assert_eq!(unsafe { libc::pwrite(fd, slot.as_ptr().cast(), size, HEADER as i64) }, size as isize);
        send_fds(sock, &hello(id, w, h), &[fd]);
    }

    // fds_named counts this process's descriptors on memfds called name.
    fn fds_named(name: &str) -> usize {
        let prefix = format!("/memfd:{name} ");
        std::fs::read_dir("/proc/self/fd")
            .unwrap()
            .filter_map(|e| std::fs::read_link(e.ok()?.path()).ok())
            .filter(|l| l.to_string_lossy().starts_with(&prefix))
            .count()
    }

    // The renderer maps only a surface its maker can no longer shrink (a
    // mapping of one shrunk afterwards faults) and whose size fits in a
    // word, and closes every descriptor it does not keep: it relied on the
    // shell for the first two and kept the first descriptor of a message
    // with more, leaving the others open.
    #[test]
    fn only_a_sealed_surface_is_mapped() {
        let (shell, side) = pair();
        let len = HEADER + 2 * 4 * 2 * 3;
        let sealed = || memfd(c"surface-seal", 4, 2, len, true);
        send_fds(shell, &hello("s-unsealed", 4, 2), &[memfd(c"surface-seal", 4, 2, len, false)]);
        // 2 × w × h × 3 wraps to 196608 in 64 bits.
        let (w, h) = ((1 << 31) + (1 << 15), u32::MAX - 65534);
        send_fds(shell, &hello("s-wraps", w, h), &[memfd(c"surface-seal", w, h, HEADER + 196608, true)]);
        send_fds(shell, &hello("s-two", 4, 2), &[sealed(), sealed()]);
        send_fds(shell, &hello("s-sealed", 4, 2), &[sealed()]);
        assert!(drain(side));
        let mapped = |id: &str| table().lock().unwrap().contains_key(id);
        for id in ["s-unsealed", "s-wraps", "s-two"] {
            assert!(!mapped(id), "{id} mapped");
        }
        assert!(mapped("s-sealed"), "a sealed surface of its size is mapped");
        assert_eq!(fds_named("surface-seal"), 0, "descriptors sent to the renderer still open");
        // SAFETY: both ends, not used after.
        unsafe {
            libc::close(shell);
            libc::close(side);
        }
    }

    // A frame drawn right after the shell sent the surface it names finds
    // it, whether or not the listener got to it yet (the snapshot of a
    // picker row whose thumbnail had just been made showed its icon).
    #[test]
    fn a_surface_sent_before_the_frame_is_there_for_it() {
        let (shell, side) = pair();
        SIDE.store(side, Ordering::Release);
        send(shell, "t-before", 4, 2, 7);
        let (w, h, px) = get("t-before").expect("the surface the shell sent first");
        assert_eq!((w, h, px.len(), px[0]), (4, 2, 24, 7));

        let (shell, side) = pair();
        listen(side);
        for i in 0..200 {
            let id = format!("t-{i}");
            send(shell, &id, 2, 2, i as u8);
            assert_eq!(get(&id).map(|(_, _, px)| px[0]), Some(i as u8), "surface {id} right after it was sent");
        }
        let drop = br#"{"t":"drop","id":"t-0"}"#;
        // SAFETY: the buffer outlives the call.
        assert!(unsafe { libc::send(shell, drop.as_ptr().cast(), drop.len(), libc::MSG_NOSIGNAL) } > 0);
        pump();
        assert!(rgb("t-0").is_none(), "a dropped surface is gone");
        // SAFETY: the shell's ends, not used after.
        unsafe { libc::close(shell) };
    }
}
