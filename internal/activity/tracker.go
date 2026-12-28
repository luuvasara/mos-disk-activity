package activity

import (
	"slices"
	"strings"
	"time"
)

// What was done with a file; several can be true.
const (
	Opened = 1 << iota
	Read
	Wrote
	Listed
)

// Entry is one line of the history: one actor and one file of one disk. More of
// the same raises Count and Last.
type Entry struct {
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
	Count  int       `json:"count"`
	Disk   string    `json:"disk"`          // mount point of the disk
	Path   string    `json:"path"`          // the file or folder on it
	Via    string    `json:"via,omitempty"` // the pool path the actor used
	What   int       `json:"what"`
	Who    Actor     `json:"who"`
	Inside bool      `json:"inside,omitempty"` // Path is only known inside a private mount
	Shared bool      `json:"shared,omitempty"` // more than one program used the pool file
}

// Event is one notice of the kernel, already named.
type Event struct {
	Time   time.Time
	Path   string
	What   int
	Who    Actor
	Inside bool
	Disk   string // set when Inside: the disk the file is on
}

type seen struct {
	who  Actor
	what int
	at   time.Time
}

type leaf struct {
	disk, path string
	what       int
	at         time.Time
	who        Actor    // mergerfs
	passed     bool     // handed on to the pool above
	named      *[]named // who was named for this disk file, at any pool level
}

// named is a history line written for one disk file, and whose it is.
type named struct{ entry, who string }

// How long the two halves of an access through a pool wait for each other. The
// kernel is asked to stay quiet about a busy file for up to Quiet, so a program
// that asked must be remembered longer than that.
const (
	Quiet      = 10 * time.Second
	rememberBy = Quiet + 5*time.Second
	waitFor    = 3 * time.Second
	maxWaiting = 4000
)

// Tracker joins events and keeps the history. It is not safe for two callers.
type Tracker struct {
	Limit   int
	Mounts  []Mount // watched, with branches
	entries map[string]*Entry
	// by pool path: who asked for it, and which disk files were opened for it
	asked   map[string]map[string]seen
	waiting map[string]map[string]*leaf
	// by path of an inner pool: the outer pool paths it was opened for
	through map[string]link
}

type link struct {
	up []string
	at time.Time
}

func NewTracker(limit int) *Tracker {
	return &Tracker{Limit: limit, entries: map[string]*Entry{}, asked: map[string]map[string]seen{}, waiting: map[string]map[string]*leaf{}, through: map[string]link{}}
}

func (t *Tracker) record(disk, p, via string, what int, who Actor, at time.Time, inside bool) string {
	key := disk + "\x00" + p + "\x00" + via + "\x00" + who.key()
	e := t.entries[key]
	if e == nil {
		e = &Entry{First: at, Disk: disk, Path: p, Via: via, Inside: inside}
		t.entries[key] = e
	}
	e.Last, e.Who = at, who
	e.Count++
	e.What |= what
	// Trimmed in steps, so that a full history does not sort on every event.
	if len(t.entries) > t.Limit+t.Limit/10 {
		t.trim()
	}
	return key
}

// credit writes the line for a program that used the pool path of the disk file
// l. mergerfs does not say for whom it reads or writes: a program is shown with
// what it was itself seen doing, and when more than one used the file every line
// says so.
func (t *Tracker) credit(l *leaf, via string, s seen, at time.Time) {
	what := s.what
	if l.what&Listed != 0 && what&Wrote == 0 { // a folder is listed, not read
		what = what&^Read | Listed
	}
	who := s.who.key()
	*l.named = append(*l.named, named{t.record(l.disk, l.path, via, what, s.who, at, false), who})
	if !slices.ContainsFunc(*l.named, func(n named) bool { return n.who != who }) {
		return
	}
	for _, n := range *l.named {
		if e := t.entries[n.entry]; e != nil {
			e.Shared = true
		}
	}
}

func (t *Tracker) trim() {
	keys := make([]string, 0, len(t.entries))
	for k := range t.entries {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return t.entries[b].Last.Compare(t.entries[a].Last) })
	for _, k := range keys[min(t.Limit, len(keys)):] {
		delete(t.entries, k)
	}
}

// Add takes one event.
//
// A file of a mergerfs pool is opened twice: by the program on the pool path,
// and by mergerfs on one disk. The first says who, the second says which disk.
// mergerfs comes first in time (the pool's open ends after its own), but both
// orders are taken. Pools of pools repeat the step.
func (t *Tracker) Add(ev Event) {
	if ev.Inside {
		t.record(ev.Disk, ev.Path, "", ev.What, ev.Who, ev.Time, true)
		return
	}
	m, ok := mountOf(ev.Path, t.Mounts)
	if !ok {
		return
	}
	if ev.Who.mergerfs {
		if up := uppers(ev.Path, t.Mounts); len(up) > 0 {
			var leaves []*leaf
			for _, l := range t.waiting[ev.Path] { // a pool of a pool
				l.passed = true
				leaves = append(leaves, l)
			}
			if m.Mergerfs() && (len(t.through) < maxWaiting || t.through[ev.Path].up != nil) {
				// The notice of the disk underneath may still come.
				t.through[ev.Path] = link{up, ev.Time}
			}
			if len(leaves) == 0 {
				if m.Mergerfs() {
					return // no disk has been seen for it
				}
				leaves = []*leaf{{disk: m.Point, path: ev.Path, what: ev.What, at: ev.Time, who: ev.Who, named: &[]named{}}}
			}
			for _, pp := range up {
				for _, l := range leaves {
					t.wait(pp, *l, ev.Time, 0)
				}
			}
			return
		}
	}
	if !m.Mergerfs() {
		t.record(m.Point, ev.Path, "", ev.What, ev.Who, ev.Time, false)
		return
	}
	if len(t.asked) < maxWaiting || t.asked[ev.Path] != nil {
		if t.asked[ev.Path] == nil {
			t.asked[ev.Path] = map[string]seen{}
		}
		s := t.asked[ev.Path][ev.Who.key()]
		t.asked[ev.Path][ev.Who.key()] = seen{ev.Who, s.what | ev.What, ev.Time}
	}
	for _, l := range t.waiting[ev.Path] {
		t.credit(l, ev.Path, seen{ev.Who, ev.What, ev.Time}, ev.Time)
	}
}

// wait notes that mergerfs opened the disk file l for the pool path pp.
func (t *Tracker) wait(pp string, l leaf, at time.Time, depth int) {
	l.at, l.passed = at, false
	for _, s := range t.asked[pp] {
		if at.Sub(s.at) <= rememberBy {
			t.credit(&l, pp, s, at)
		}
	}
	// pp is an inner pool that was opened for outer ones: pass the file on.
	if k := t.through[pp]; len(k.up) > 0 && at.Sub(k.at) <= rememberBy && depth < 4 {
		for _, higher := range k.up {
			t.wait(higher, l, at, depth+1)
		}
		return
	}
	if len(t.waiting) >= maxWaiting && t.waiting[pp] == nil {
		t.record(l.disk, l.path, "", l.what, l.who, at, false)
		return
	}
	if t.waiting[pp] == nil {
		t.waiting[pp] = map[string]*leaf{}
	}
	if old := t.waiting[pp][l.path]; old != nil {
		l.what |= old.what
		if old.named != l.named {
			*l.named = append(*l.named, *old.named...)
		}
	}
	t.waiting[pp][l.path] = &l
}

// Tick forgets what is old. A disk file that nobody asked for through the pool
// is recorded as mergerfs's own.
func (t *Tracker) Tick(now time.Time) {
	for pp, leaves := range t.waiting {
		for k, l := range leaves {
			if now.Sub(l.at) < waitFor {
				continue
			}
			if !l.passed && len(*l.named) == 0 {
				who := Actor{Kind: "pool", Name: "mergerfs", Note: "who asked through the pool was not seen"}
				t.record(l.disk, l.path, "", l.what, who, l.at, false)
			}
			delete(leaves, k)
		}
		if len(leaves) == 0 {
			delete(t.waiting, pp)
		}
	}
	for p, k := range t.through {
		if now.Sub(k.at) > rememberBy {
			delete(t.through, p)
		}
	}
	for pp, users := range t.asked {
		for k, s := range users {
			if now.Sub(s.at) > rememberBy {
				delete(users, k)
			}
		}
		if len(users) == 0 {
			delete(t.asked, pp)
		}
	}
}

// Entries gives the history, newest first.
func (t *Tracker) Entries() []Entry {
	t.trim()
	out := make([]Entry, 0, len(t.entries))
	for _, e := range t.entries {
		out = append(out, *e)
	}
	slices.SortFunc(out, func(a, b Entry) int {
		if c := b.Last.Compare(a.Last); c != 0 {
			return c
		}
		return strings.Compare(a.Path+a.Who.Name, b.Path+b.Who.Name)
	})
	return out
}

// Load puts saved entries back.
func (t *Tracker) Load(saved []Entry) {
	for _, e := range saved {
		t.entries[e.Disk+"\x00"+e.Path+"\x00"+e.Via+"\x00"+e.Who.key()] = &e
	}
	t.trim()
}

func (t *Tracker) Clear() {
	clear(t.entries)
	clear(t.asked)
	clear(t.waiting)
	clear(t.through)
}
