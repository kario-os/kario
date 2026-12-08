package media

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/unix"
)

// A Surface is a stream's frames in shared memory (a memfd), so pixels go
// from the media service to the renderer without passing through the
// shell, which forwards the fd once and then only a sequence number per
// frame. Two slots: the writer fills the one not shown, then flips.
//
//	header (32 bytes, little endian): "PHSURF1\x00", width, height,
//	latest slot (0 or 1), the two slots' frame numbers
//	slot 0, slot 1: width × height × 3 bytes of RGB
//
// A reader takes the latest slot and checks its frame number did not change
// while it copied (the writer would have to flip twice in that time).
const (
	SurfaceMagic  = "PHSURF1\x00"
	surfaceHeader = 32
	// surfaceSide bounds a side a reader takes from the header (the
	// writer's, which may be another's to write any time), so the size
	// it computes cannot overflow.
	surfaceSide = 1 << 15
)

type Surface struct {
	W, H int
	file *os.File
	mem  []byte
}

func surfaceSize(w, h int) int { return surfaceHeader + 2*w*h*3 }

// NewSurface makes a w×h surface (the writer's side).
func NewSurface(w, h int) (*Surface, error) {
	if w <= 0 || h <= 0 || w > surfaceSide || h > surfaceSide || w*h > 1920*1080 {
		return nil, fmt.Errorf("bad surface size %dx%d", w, h)
	}
	fd, err := unix.MemfdCreate("phone-surface", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "phone-surface")
	if err := f.Truncate(int64(surfaceSize(w, h))); err != nil {
		f.Close()
		return nil, err
	}
	// The size is fixed from now on, so a reader's mapping stays valid.
	_, _ = unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_SEAL)
	mem, err := unix.Mmap(int(f.Fd()), 0, surfaceSize(w, h), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		f.Close()
		return nil, err
	}
	copy(mem, SurfaceMagic)
	binary.LittleEndian.PutUint32(mem[8:], uint32(w))
	binary.LittleEndian.PutUint32(mem[12:], uint32(h))
	return &Surface{W: w, H: h, file: f, mem: mem}, nil
}

// File is the memfd to hand to readers.
func (s *Surface) File() *os.File { return s.file }

func (s *Surface) word(at int) *uint32 { return (*uint32)(unsafe.Pointer(&s.mem[at])) }

// Publish writes a frame into the slot not shown and makes it the latest.
func (s *Surface) Publish(f *Frame) {
	if f.W != s.W || f.H != s.H {
		return
	}
	next := 1 - atomic.LoadUint32(s.word(16))
	copy(s.mem[surfaceHeader+int(next)*s.W*s.H*3:], f.Pix)
	atomic.StoreUint32(s.word(20+4*int(next)), f.Seq)
	atomic.StoreUint32(s.word(16), next)
}

func (s *Surface) Close() {
	_ = unix.Munmap(s.mem)
	_ = s.file.Close()
}

// OpenSurface maps a surface someone handed over (the reader's side).
func OpenSurface(f *os.File) (*Surface, error) {
	st, err := f.Stat()
	if err != nil || st.Size() < surfaceHeader {
		return nil, errors.New("not a surface")
	}
	mem, err := unix.Mmap(int(f.Fd()), 0, int(st.Size()), unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	w, h := int(binary.LittleEndian.Uint32(mem[8:])), int(binary.LittleEndian.Uint32(mem[12:]))
	if string(mem[:8]) != SurfaceMagic || w > surfaceSide || h > surfaceSide || surfaceSize(w, h) > len(mem) {
		_ = unix.Munmap(mem)
		return nil, errors.New("not a surface")
	}
	return &Surface{W: w, H: h, file: f, mem: mem}, nil
}

// SealedSurface checks that f, which another process made, is a w×h
// surface whose size is sealed: a mapping of it stays valid whatever its
// maker does (one it could shrink would crash the reader).
func SealedSurface(f *os.File, w, h int) error {
	if w <= 0 || h <= 0 || w > surfaceSide || h > surfaceSide {
		return fmt.Errorf("bad surface size %dx%d", w, h)
	}
	seals, err := unix.FcntlInt(f.Fd(), unix.F_GET_SEALS, 0)
	if err != nil || seals&unix.F_SEAL_SHRINK == 0 {
		return errors.New("the surface can shrink")
	}
	var head [16]byte
	if _, err := f.ReadAt(head[:], 0); err != nil || string(head[:8]) != SurfaceMagic ||
		binary.LittleEndian.Uint32(head[8:]) != uint32(w) || binary.LittleEndian.Uint32(head[12:]) != uint32(h) {
		return fmt.Errorf("not a %dx%d surface", w, h)
	}
	if st, err := f.Stat(); err != nil || st.Size() < int64(surfaceSize(w, h)) {
		return fmt.Errorf("not a %dx%d surface", w, h)
	}
	return nil
}

// Seq is the newest frame's number, 0 before the first.
func (s *Surface) Seq() uint32 {
	return atomic.LoadUint32(s.word(20 + 4*int(atomic.LoadUint32(s.word(16))&1)))
}

// View calls fn with the newest frame in place: its pixels are the shared
// memory's, for fn to read and not keep. It reports whether the frame
// stayed whole meanwhile (the writer would have to flip twice).
func (s *Surface) View(fn func(f *Frame)) bool {
	slot := atomic.LoadUint32(s.word(16)) & 1
	seq := atomic.LoadUint32(s.word(20 + 4*int(slot)))
	n := s.W * s.H * 3
	fn(&Frame{W: s.W, H: s.H, Seq: seq, Pix: s.mem[surfaceHeader+int(slot)*n : surfaceHeader+int(slot+1)*n : surfaceHeader+int(slot+1)*n]})
	return atomic.LoadUint32(s.word(20+4*int(slot))) == seq
}

// Latest copies the newest complete frame out.
func (s *Surface) Latest() *Frame {
	for try := 0; try < 3; try++ {
		slot := atomic.LoadUint32(s.word(16)) & 1
		seq := atomic.LoadUint32(s.word(20 + 4*int(slot)))
		f := NewFrame(s.W, s.H)
		copy(f.Pix, s.mem[surfaceHeader+int(slot)*s.W*s.H*3:])
		if atomic.LoadUint32(s.word(20+4*int(slot))) == seq {
			f.Seq = seq
			return f
		}
	}
	return nil
}

// SurfaceSub is a subscription by surface: the fd once, then a frame
// number per frame (the pixels are in the shared memory).
type SurfaceSub struct {
	Stream string
	W, H   int
	File   *os.File
	conn   *net.UnixConn
	mu     sync.Mutex
	seq    uint32
	frames int
	closed bool
}

func SubscribeSurface(sock, stream string, w, h int, onFrame func()) (*SurfaceSub, error) {
	nc, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(SubscribeReq{T: "surface", Stream: stream, W: w, H: h})
	if _, err := nc.Write(append(b, '\n')); err != nil {
		nc.Close()
		return nil, err
	}
	buf, oob := make([]byte, 64), make([]byte, unix.CmsgSpace(4))
	n, oobn, _, _, err := nc.ReadMsgUnix(buf, oob)
	fds := receivedFds(oob[:oobn])
	if err != nil || n == 0 {
		closeFds(fds)
		nc.Close()
		return nil, fmt.Errorf("surface: %v", err)
	}
	if len(fds) != 1 {
		closeFds(fds)
		nc.Close()
		return nil, errors.New("surface: no fd from the media service")
	}
	f := os.NewFile(uintptr(fds[0]), "surface:"+stream)
	// The Shell maps it and hands it to the renderer, which maps it too.
	if err := SealedSurface(f, w, h); err != nil {
		f.Close()
		nc.Close()
		return nil, fmt.Errorf("surface %s: %v", stream, err)
	}
	s := &SurfaceSub{Stream: stream, W: w, H: h, File: f, conn: nc}
	go func() {
		br := bufio.NewReader(nc)
		var b [4]byte
		for {
			if _, err := io.ReadFull(br, b[:]); err != nil {
				s.mu.Lock()
				s.closed = true
				s.mu.Unlock()
				return
			}
			s.mu.Lock()
			s.seq = binary.LittleEndian.Uint32(b[:])
			s.frames++
			s.mu.Unlock()
			if onFrame != nil {
				onFrame()
			}
		}
	}()
	return s, nil
}

// receivedFds are the descriptors a message carried, every one: those the
// receiver does not keep are its to close.
func receivedFds(oob []byte) []int {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil
	}
	var fds []int
	for i := range msgs {
		if got, err := unix.ParseUnixRights(&msgs[i]); err == nil {
			fds = append(fds, got...)
		}
	}
	return fds
}

func closeFds(fds []int) {
	for _, fd := range fds {
		_ = unix.Close(fd)
	}
}

// Seq is the latest frame's number and how many frames came.
func (s *SurfaceSub) Seq() (uint32, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq, s.frames
}

func (s *SurfaceSub) Ended() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *SurfaceSub) Close() {
	_ = s.conn.Close()
	_ = s.File.Close()
}

// ServeSurface is the media service's side: it sends the surface's fd,
// then for each frame publishes it and sends its number.
func ServeSurface(nc *net.UnixConn, surf *Surface) error {
	_, _, err := nc.WriteMsgUnix([]byte("surface"), unix.UnixRights(int(surf.File().Fd())), nil)
	return err
}

// Notify tells the subscriber a frame is in the surface.
func Notify(w io.Writer, seq uint32) error {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], seq)
	_, err := w.Write(b[:])
	return err
}
