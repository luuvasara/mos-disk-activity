//go:build linux

package activity

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// fanotify(7), fanotify_init(2), fanotify_mark(2).
const (
	fanCloexec      = 0x1
	fanAccess       = 0x1
	fanModify       = 0x2
	fanOpen         = 0x20
	fanQOverflow    = 0x4000
	fanOnDir        = 0x40000000
	markAdd         = 0x1
	markIgnoredMask = 0x20
	markSurvModify  = 0x40
	markFlush       = 0x80
	markFilesystem  = 0x100
	metadataLen     = 24
)

// Disk is what is known about one watched mount.
type Disk struct {
	Point  string `json:"point"`
	Kind   string `json:"kind"` // disk or pool (mergerfs)
	Pool   string `json:"pool,omitempty"`
	Slot   int    `json:"slot,omitempty"`
	Parity bool   `json:"parity,omitempty"`
	FSType string `json:"fstype"`
	Device string `json:"device,omitempty"`
	Error  string `json:"error,omitempty"`

	// Why the disk's I/O is not counted; empty when it is.
	Unmeasured string `json:"io_unmeasured,omitempty"`

	LastEvent *time.Time `json:"last_event,omitempty"`
	LastIO    *time.Time `json:"last_io,omitempty"`
	Unnamed   *time.Time `json:"unnamed_io,omitempty"` // I/O with no file access seen near it
}

// Watcher listens and keeps the history.
type Watcher struct {
	Proc string
	Who  Who

	fd      int
	mu      sync.Mutex
	tracker *Tracker
	since   time.Time
	events  uint64
	lost    uint64 // queue overflows and failed reads
	unknown uint64 // events whose file could not be placed

	theirs   map[asker]placed // mounts read from a process's own table
	disks    map[string]*Disk
	counters map[string]uint64
}

func sysMark(fd int, flags uint, mask uint64, p string) error {
	b, err := syscall.BytePtrFromString(p)
	if err != nil {
		return err
	}
	cwd := -100 // AT_FDCWD
	_, _, e := syscall.Syscall6(syscall.SYS_FANOTIFY_MARK, uintptr(fd), uintptr(flags), uintptr(mask), uintptr(cwd), uintptr(unsafe.Pointer(b)), 0)
	if e != 0 {
		return e
	}
	return nil
}

// New opens the listener. It needs to be root.
func New(limit int, proc, docker string) (*Watcher, error) {
	// Notification only: nothing waits for this program.
	fd, _, e := syscall.Syscall(syscall.SYS_FANOTIFY_INIT, fanCloexec, uintptr(syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOATIME), 0)
	if e != 0 {
		return nil, fmt.Errorf("the kernel refused to report file accesses (fanotify): %w. It needs root", e)
	}
	return &Watcher{
		Proc: proc, Who: Who{Proc: proc, Docker: docker}, fd: int(fd), tracker: NewTracker(limit), since: time.Now(),
		disks: map[string]*Disk{}, counters: map[string]uint64{},
	}, nil
}

var slotRe = regexp.MustCompile(`^/var/(mergerfs|snapraid)/([^/]+)/(disk|parity)(\d+)$`)

func describe(m Mount) *Disk {
	d := &Disk{Point: m.Point, Kind: "disk", FSType: m.FSType}
	if m.Mergerfs() {
		d.Kind = "pool"
	}
	if strings.HasPrefix(m.Source, "/dev/") {
		d.Device = m.Source
	}
	if s := slotRe.FindStringSubmatch(m.Point); s != nil {
		d.Pool, d.Parity = s[2], s[3] == "parity"
		d.Slot, _ = strconv.Atoi(s[4])
	} else if rest, ok := strings.CutPrefix(m.Point, "/mnt/"); ok && !strings.Contains(rest, "/") {
		d.Pool = rest
	}
	return d
}

// mergerfsArgs finds the command line of the mergerfs that serves point. After
// a mount over a pool the older program still runs; the newest one counts.
func (w *Watcher) mergerfsArgs(point string) []string {
	files, _ := filepath.Glob(w.Proc + "/[0-9]*/comm")
	var found []string
	newest := uint64(0)
	for _, f := range files {
		if b, err := os.ReadFile(f); err != nil || strings.TrimSpace(string(b)) != "mergerfs" {
			continue
		}
		// A container may call a program anything; it does not serve our pools.
		if b, err := os.ReadFile(filepath.Join(filepath.Dir(f), "cgroup")); err == nil && (dockerRe.Match(b) || lxcRe.Match(b)) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(filepath.Dir(f), "cmdline"))
		args := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
		if err != nil || !slices.ContainsFunc(args[1:], func(a string) bool { return filepath.Clean(a) == point }) {
			continue
		}
		if t := started(filepath.Join(filepath.Dir(f), "stat")); found == nil || t > newest {
			found, newest = args, t
		}
	}
	return found
}

// started reads when a process began, field 22 of proc_pid_stat(5).
func started(file string) uint64 {
	b, _ := os.ReadFile(file)
	s := string(b)
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	if len(f) < 20 {
		return 0
	}
	n, _ := strconv.ParseUint(f[19], 10, 64)
	return n
}

// branches asks which folders a pool is made of now: disks can be added while it
// runs. The answer comes from mergerfs's control file, out of its memory; no disk
// is asked. Without it, the command line says what the pool was started with.
func (w *Watcher) branches(point string, all []Mount) []string {
	buf := make([]byte, 64<<10)
	if n, err := syscall.Getxattr(point+"/.mergerfs", "user.mergerfs.branches", buf); err == nil && n > 0 {
		if b := Branches([]string{"mergerfs", string(buf[:n]), point}, point, all); b != nil {
			return b
		}
	}
	return Branches(w.mergerfsArgs(point), point, all)
}

const noBranches = "the disks of this pool could not be read from mergerfs, so who uses the pool cannot be matched to a disk"

const notWatched = "not watched: "

// mark asks to hear about the file system mounted at point.
func (w *Watcher) mark(point string, d *Disk) {
	err := sysMark(w.fd, markAdd|markFilesystem, fanOpen|fanAccess|fanModify|fanOnDir, point)
	switch {
	case err != nil:
		d.Error = notWatched + err.Error()
	case strings.HasPrefix(d.Error, notWatched):
		d.Error = ""
	}
}

// Rescan reads the mount table and listens to what is mounted. Only the roots of
// mounted file systems are named to the kernel; those are in memory. Every look
// asks again for all of them: an unmount and mount between two looks can leave
// the table as it was.
func (w *Watcher) Rescan() error {
	b, err := os.ReadFile(w.Proc + "/self/mountinfo")
	if err != nil {
		return err
	}
	all := ParseMounts(string(b))
	watched := Watched(all)
	// Asked before the lock is taken: a pool that does not answer must not hold
	// up the rest.
	for i := range watched {
		if m := &watched[i]; m.Mergerfs() {
			m.Branches = w.branches(m.Point, all)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := map[string]bool{}
	for i := range watched {
		m := &watched[i]
		now[m.Point] = true
		d := w.disks[m.Point]
		if d == nil || d.FSType != m.FSType || d.Device != describe(*m).Device {
			d = describe(*m)
			w.disks[m.Point] = d
			delete(w.counters, m.Point)
		}
		w.mark(m.Point, d)
		if m.Mergerfs() {
			switch {
			case m.Branches == nil && d.Error == "":
				d.Error = noBranches
			case m.Branches != nil && d.Error == noBranches:
				d.Error = ""
			}
		}
	}
	for p := range w.disks {
		if !now[p] {
			delete(w.disks, p)
			delete(w.counters, p)
		}
	}
	w.tracker.Mounts = watched
	return nil
}

// mountID reads which mount an open file came through, proc_pid_fdinfo(5).
func (w *Watcher) mountID(fd int) int {
	b, err := os.ReadFile(fmt.Sprintf("%s/self/fdinfo/%d", w.Proc, fd))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(v))
			return n
		}
	}
	return 0
}

func devName(dev uint64) string {
	major := (dev>>8)&0xfff | (dev>>32)&^uint64(0xfff)
	minor := dev&0xff | (dev>>12)&^uint64(0xff)
	return fmt.Sprintf("%d:%d", major, minor)
}

// asker is a process and the number of a mount it opened a file through.
type asker struct{ pid, id int }

type placed struct {
	m  Mount
	at time.Time
}

// mountLine finds the mount with number id in the text of a mountinfo file.
func mountLine(text string, id int) (Mount, bool) {
	start := strconv.Itoa(id) + " "
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, start) {
			if m := ParseMounts(line); len(m) == 1 {
				return m[0], true
			}
		}
	}
	return Mount{}, false
}

// mountAs gives the mount id as the process pid has it. A number is used again
// once its mount is gone, so the process's own table is read every time; it is
// held in memory. Only for a process that has just ended is the last answer
// about it taken.
func (w *Watcher) mountAs(pid, id int) (Mount, bool) {
	k := asker{pid, id}
	b, err := os.ReadFile(fmt.Sprintf("%s/%d/mountinfo", w.Proc, pid))
	if err != nil || len(b) == 0 {
		old, ok := w.theirs[k]
		return old.m, ok && time.Since(old.at) < Quiet
	}
	m, ok := mountLine(string(b), id)
	if ok {
		if w.theirs == nil || len(w.theirs) > 4000 {
			w.theirs = map[asker]placed{}
		}
		w.theirs[k] = placed{m, time.Now()}
	}
	return m, ok
}

// place turns what the kernel gave for an open file into a path of this server.
// A container has its own mount table, so its paths are translated.
func (w *Watcher) place(fd, pid int, p string, ev *Event) bool {
	id := w.mountID(fd)
	w.mu.Lock()
	defer w.mu.Unlock()
	watched := w.tracker.Mounts
	for _, m := range watched {
		// The path must fit too: the number may have gone to another mount
		// since the table was read.
		if _, fits := under(p, m.Point); m.ID == id && fits {
			ev.Path = p
			return true
		}
	}
	if m, ok := w.mountAs(pid, id); ok {
		if h, ok := hostPath(p, m, watched); ok {
			ev.Path = h
			return true
		}
	}
	// A private mount (an overlay's lower layer, a process that is gone): the
	// disk is still known from the file system's device number.
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil {
		return false
	}
	for _, m := range watched {
		if m.Dev == devName(uint64(st.Dev)) && !m.Mergerfs() {
			ev.Path, ev.Disk, ev.Inside = p, m.Point, true
			return true
		}
	}
	return false
}

func (w *Watcher) handle(mask uint64, fd, pid int) {
	if fd < 0 {
		w.mu.Lock()
		w.lost++
		w.mu.Unlock()
		return
	}
	defer syscall.Close(fd)
	if pid == os.Getpid() {
		return
	}
	if done := mask & (fanAccess | fanModify); done != 0 {
		// Quiet about this file until the next flush, so that a busy file
		// costs a few events and not one per read or write. Opens are still
		// reported, and so is the first write after reads.
		_ = sysMark(w.fd, markAdd|markIgnoredMask|markSurvModify, done, fmt.Sprintf("%s/self/fd/%d", w.Proc, fd))
	}
	p, err := os.Readlink(fmt.Sprintf("%s/self/fd/%d", w.Proc, fd))
	if err != nil {
		return
	}
	// The kernel adds this to the name of a removed file. A file can also just
	// be called that, so the mark is taken off only when no name is left.
	if name, ok := strings.CutSuffix(p, " (deleted)"); ok {
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) == nil && st.Nlink == 0 {
			p = name
		}
	}
	ev := Event{Time: time.Now()}
	// The kernel may merge several happenings to one file into one notice.
	if mask&fanAccess != 0 {
		ev.What |= Read
	}
	if mask&fanModify != 0 {
		ev.What |= Wrote
	}
	if ev.What == 0 {
		ev.What = Opened
	}
	placed := w.place(fd, pid, p, &ev)
	if placed && ev.What&Wrote == 0 && w.isDir(fd, ev) {
		ev.What = Listed
	}
	if placed {
		ev.Who = w.Who.Of(pid, ev.Path)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !placed {
		w.unknown++
		return
	}
	w.events++
	w.tracker.Add(ev)
	disk := ev.Disk
	if m, ok := mountOf(ev.Path, w.tracker.Mounts); ok && !ev.Inside {
		disk = m.Point
	}
	if d := w.disks[disk]; d != nil {
		t := ev.Time
		d.LastEvent = &t
	}
}

// isDir says whether the event is about a folder; the notice itself does not.
// Pool paths are not asked: that would be a question to mergerfs, and the event
// of the disk underneath answers it.
func (w *Watcher) isDir(fd int, ev Event) bool {
	w.mu.Lock()
	m, ok := mountOf(ev.Path, w.tracker.Mounts)
	w.mu.Unlock()
	if ok && m.Mergerfs() && !ev.Inside {
		return false
	}
	var st syscall.Stat_t // what the kernel holds about an open file
	return syscall.Fstat(fd, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFDIR
}

// Shorten cuts long names for showing. The history itself keeps them whole:
// they say which pool and disk a file is on, and tell two files apart.
func Shorten(e []Entry) []Entry {
	for i := range e {
		e[i].Path, e[i].Via = clip(e[i].Path), clip(e[i].Via)
	}
	return e
}

func clip(p string) string {
	if len(p) > 400 {
		return "..." + strings.ToValidUTF8(p[len(p)-397:], "")
	}
	return p
}

// Listen reads events until the descriptor fails for good.
func (w *Watcher) Listen() error {
	buf := make([]byte, 64*metadataLen)
	failures := 0
	for {
		n, err := syscall.Read(w.fd, buf)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			// The kernel could not open one event's file; the rest go on.
			w.mu.Lock()
			w.lost++
			w.mu.Unlock()
			if failures++; failures > 1000 {
				return fmt.Errorf("reading file access events failed: %w", err)
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		failures = 0
		for off := 0; off+metadataLen <= n; {
			l := int(binary.LittleEndian.Uint32(buf[off:]))
			if l < metadataLen || off+l > n {
				break
			}
			mask := binary.LittleEndian.Uint64(buf[off+8:])
			fd := int(int32(binary.LittleEndian.Uint32(buf[off+16:])))
			pid := int(int32(binary.LittleEndian.Uint32(buf[off+20:])))
			off += l
			if mask&fanQOverflow != 0 {
				fd = -1
			}
			w.handle(mask, fd, pid)
		}
	}
}

// Housekeep runs every second: it forgets what is old, and every Quiet seconds
// asks to hear about busy files again, reads the mount table and the counters.
func (w *Watcher) Housekeep() {
	for i := 0; ; i++ {
		time.Sleep(time.Second)
		w.mu.Lock()
		w.tracker.Tick(time.Now())
		w.mu.Unlock()
		if i%int(Quiet/time.Second) != 0 {
			continue
		}
		_ = sysMark(w.fd, markFlush, 0, "/")
		if err := w.Rescan(); err != nil {
			fmt.Fprintln(os.Stderr, "mount table:", err)
		}
		w.Count()
	}
}

// Count looks at the kernel's I/O counters.
func (w *Watcher) Count() {
	b, err := os.ReadFile(w.Proc + "/diskstats")
	if err != nil {
		return
	}
	io := IO(string(b))
	now := time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range w.tracker.Mounts {
		d := w.disks[m.Point]
		if d == nil || d.Kind != "disk" {
			continue
		}
		n, ok := io[m.Dev]
		if !ok && d.Device != "" {
			// btrfs has no device number of its own; /dev/mapper names are links.
			target, err := filepath.EvalSymlinks(d.Device)
			if err != nil {
				target = d.Device
			}
			n, ok = io[filepath.Base(target)]
		}
		if !ok {
			d.Unmeasured = fmt.Sprintf("This file system (%s) has no line of its own in /proc/diskstats, where the kernel counts reads and writes. File accesses are listed as usual; I/O with no file access cannot be shown.", d.FSType)
			continue
		}
		d.Unmeasured = ""
		old, had := w.counters[m.Point]
		w.counters[m.Point] = n
		if !had || n == old {
			continue
		}
		t := now
		d.LastIO = &t
		// Writes reach the disk up to about 30 seconds after the program wrote.
		if d.LastEvent == nil || now.Sub(*d.LastEvent) > 45*time.Second {
			d.Unnamed = &t
		}
	}
}

// Status is what the page shows.
type Status struct {
	Running bool      `json:"running"`
	Since   time.Time `json:"since"`
	Limit   int       `json:"limit"`
	Events  uint64    `json:"events"`
	Lost    uint64    `json:"lost"`
	Unknown uint64    `json:"unplaced"`
	Disks   []Disk    `json:"disks"`
	Entries []Entry   `json:"entries"`
}

func (w *Watcher) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := Status{Running: true, Since: w.since, Limit: w.tracker.Limit, Events: w.events, Lost: w.lost, Unknown: w.unknown, Disks: []Disk{}, Entries: Shorten(w.tracker.Entries())}
	for _, d := range w.disks {
		s.Disks = append(s.Disks, *d)
	}
	slices.SortFunc(s.Disks, func(a, b Disk) int { return strings.Compare(a.Point, b.Point) })
	return s
}

// History gives every line with its whole names, for saving.
func (w *Watcher) History() []Entry {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.tracker.Entries()
}

func (w *Watcher) Load(e []Entry) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tracker.Load(e)
}

// Resize changes how many lines of history are kept.
func (w *Watcher) Resize(limit int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tracker.Limit = limit
	w.tracker.trim()
}

func (w *Watcher) Clear() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tracker.Clear()
}
