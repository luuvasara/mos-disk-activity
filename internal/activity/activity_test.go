package activity

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const table = `21 1 0:20 / / rw - tmpfs tmpfs rw
30 21 8:1 / /var/mergerfs/p/disk1 rw,noatime - ext4 /dev/sda1 rw
31 21 8:17 / /var/mergerfs/p/disk2 rw,noatime - xfs /dev/sdb1 rw
32 21 0:50 / /mnt/p rw - fuse.mergerfs 1:2 rw
33 21 259:1 / /mnt/fast rw - btrfs /dev/nvme0n1p1 rw
34 21 0:60 / /mnt/remotes/nas rw - nfs4 nas:/x rw
35 21 0:61 / /mnt/ram rw - tmpfs tmpfs rw
36 21 8:33 / /mnt/a\040b rw - ext4 /dev/sdc1 rw
37 21 8:49 / /srv/other rw - ext4 /dev/sdd1 rw
garbage
`

func watched(t *testing.T) []Mount {
	t.Helper()
	all := ParseMounts(table)
	w := Watched(all)
	for i := range w {
		if w[i].Mergerfs() {
			w[i].Branches = Branches([]string{"mergerfs", "-o", "defaults,allow_other", "/var/mergerfs/p/disk1=RW:/var/mergerfs/p/disk2", "/mnt/p"}, w[i].Point, all)
		}
	}
	return w
}

func TestWatchedMounts(t *testing.T) {
	var points []string
	for _, m := range watched(t) {
		points = append(points, m.Point)
	}
	// Network, memory and foreign file systems stay out.
	want := "/var/mergerfs/p/disk1 /var/mergerfs/p/disk2 /mnt/p /mnt/fast /mnt/a b"
	if got := strings.Join(points, " "); got != want {
		t.Fatalf("watched %q, want %q", got, want)
	}
}

func TestBranches(t *testing.T) {
	all := ParseMounts(table)
	got := Branches([]string{"/usr/bin/mergerfs", "/var/mergerfs/p/disk*", "/mnt/p", "-o", "ro"}, "/mnt/p", all)
	if fmt.Sprint(got) != "[/var/mergerfs/p/disk1 /var/mergerfs/p/disk2]" {
		t.Fatal(got)
	}
	// Control: the command line of another pool says nothing about this one.
	if got := Branches([]string{"mergerfs", "/a:/b", "/mnt/q"}, "/mnt/p", all); got != nil {
		t.Fatal(got)
	}
}

func TestContainerPathIsTranslated(t *testing.T) {
	w := watched(t)
	// docker run -v /mnt/p/media:/data
	theirs := Mount{Dev: "0:50", Root: "/media", Point: "/data"}
	if got, ok := hostPath("/data/film.mkv", theirs, w); !ok || got != "/mnt/p/media/film.mkv" {
		t.Fatal(got, ok)
	}
	if got, ok := hostPath("/data/x", Mount{Dev: "9:9", Root: "/", Point: "/data"}, w); ok {
		t.Fatal("a file system that is not watched was placed:", got)
	}
}

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func ev(path string, who Actor, at time.Duration) Event {
	return Event{Time: t0.Add(at), Path: path, What: Read, Who: who}
}

var (
	app    = Actor{Kind: "container", Name: "plex", Program: "Plex"}
	merger = Actor{Kind: "program", Name: "mergerfs", mergerfs: true}
)

func lines(tr *Tracker) string {
	var out []string
	for _, e := range tr.Entries() {
		out = append(out, e.Who.Name+" "+e.Disk+" "+e.Path+" via="+e.Via)
	}
	return strings.Join(out, ";")
}

const (
	disk2Line = "plex /var/mergerfs/p/disk2 /var/mergerfs/p/disk2/f via=/mnt/p/f"
)

func TestPoolIsMatchedInBothOrders(t *testing.T) {
	for name, events := range map[string][]Event{
		"mergerfs first": {ev("/var/mergerfs/p/disk2/f", merger, 0), ev("/mnt/p/f", app, time.Millisecond)},
		"program first":  {ev("/mnt/p/f", app, 0), ev("/var/mergerfs/p/disk2/f", merger, time.Millisecond)},
	} {
		tr := NewTracker(100)
		tr.Mounts = watched(t)
		for _, e := range events {
			tr.Add(e)
		}
		tr.Tick(t0.Add(time.Minute))
		if got := lines(tr); got != disk2Line {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Controls: what does not belong together is not put together.
func TestPoolIsNotMatchedWrongly(t *testing.T) {
	for name, events := range map[string][]Event{
		"another file":  {ev("/var/mergerfs/p/disk2/f", merger, 0), ev("/mnt/p/g", app, time.Millisecond)},
		"an hour later": {ev("/mnt/p/f", app, -time.Hour), ev("/var/mergerfs/p/disk2/f", merger, 0)},
	} {
		tr := NewTracker(100)
		tr.Mounts = watched(t)
		for _, e := range events {
			tr.Add(e)
		}
		tr.Tick(t0.Add(time.Minute))
		if got := lines(tr); got != "mergerfs /var/mergerfs/p/disk2 /var/mergerfs/p/disk2/f via=" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestPoolAloneIsNotDiskActivity(t *testing.T) {
	tr := NewTracker(100)
	tr.Mounts = watched(t)
	tr.Add(ev("/mnt/p/cached", app, 0))
	tr.Tick(t0.Add(time.Minute))
	if got := lines(tr); got != "" {
		t.Fatal(got)
	}
}

func TestPoolOfPools(t *testing.T) {
	tr := NewTracker(100)
	tr.Mounts = append(watched(t), Mount{Point: "/mnt/all", FSType: "fuse.mergerfs", Branches: []string{"/mnt/p/media", "/mnt/fast"}})
	tr.Add(ev("/var/mergerfs/p/disk1/media/f", merger, 0))
	tr.Add(ev("/mnt/p/media/f", merger, time.Millisecond)) // the lower pool, asked by the upper
	tr.Add(ev("/mnt/all/f", app, 2*time.Millisecond))
	tr.Tick(t0.Add(time.Minute))
	want := "plex /var/mergerfs/p/disk1 /var/mergerfs/p/disk1/media/f via=/mnt/all/f"
	if got := lines(tr); got != want {
		t.Fatal(got)
	}
}

func TestDiskWithoutPoolAndRepeats(t *testing.T) {
	tr := NewTracker(100)
	tr.Mounts = watched(t)
	tr.Add(ev("/mnt/fast/db", app, 0))
	again := ev("/mnt/fast/db", app, time.Second)
	again.What = Wrote
	tr.Add(again)
	e := tr.Entries()
	if len(e) != 1 || e[0].Count != 2 || e[0].What != Read|Wrote || e[0].Last != t0.Add(time.Second) {
		t.Fatalf("%+v", e)
	}
}

func TestHistoryIsBounded(t *testing.T) {
	tr := NewTracker(100)
	tr.Mounts = watched(t)
	for i := range 5000 {
		tr.Add(ev(fmt.Sprintf("/mnt/fast/%d", i), app, time.Duration(i)*time.Millisecond))
		if len(tr.entries) > 111 {
			t.Fatal("held", len(tr.entries))
		}
	}
	e := tr.Entries()
	if len(e) != 100 || e[0].Path != "/mnt/fast/4999" || e[99].Path != "/mnt/fast/4900" {
		t.Fatal(len(e), e[0].Path, e[len(e)-1].Path)
	}
	tr.Clear()
	if len(tr.Entries()) != 0 {
		t.Fatal("not cleared")
	}
}

// fakeProc makes a /proc with one process.
func fakeProc(t *testing.T, pid int, comm, cgroup string, args ...string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, fmt.Sprint(pid))
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "cgroup"), []byte(cgroup+"\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644)
	return root
}

func TestWho(t *testing.T) {
	id := strings.Repeat("ab", 32)
	sock := filepath.Join(t.TempDir(), "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go http.Serve(l, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/containers/"+id+"/json" {
			http.NotFound(rw, r)
			return
		}
		fmt.Fprint(rw, `{"Name":"/jellyfin"}`)
	}))
	for _, c := range []struct {
		comm, cgroup string
		args         []string
		kind, name   string
	}{
		{"ffmpeg", "0::/docker/" + id, nil, "container", "jellyfin"},
		{"ffmpeg", "0::/system.slice/docker-" + id + ".scope", nil, "container", "jellyfin"},
		{"cat", "0::/docker/" + strings.Repeat("cd", 32), nil, "container", "cdcdcdcdcdcd"},
		{"postgres", "0::/lxc.payload.db1/system.slice", nil, "lxc", "db1"},
		{"qemu-system-x86", "0::/machine/x", []string{"/usr/bin/qemu-system-x86_64", "-name", "guest=win11,debug-threads=on"}, "vm", "win11"},
		{"virtiofsd", `0::/machine/qemu-3-my\x2dvm.libvirt-qemu/libvirt/emulator`, nil, "vm", "my-vm"},
		{"virtiofsd", `0::/machine.slice/machine-qemu\x2d1\x2dhaos.scope/libvirt`, nil, "vm", "haos"},
		// Controls: a name alone makes no virtual machine and no container.
		{"qemu-img", "0::/", nil, "program", "qemu-img"},
		{"docker-backup", "0::/", nil, "program", "docker-backup"},
	} {
		w := Who{Proc: fakeProc(t, 7, c.comm, c.cgroup, c.args...), Docker: sock}
		if a := w.Of(7, "/mnt/p/f"); a.Kind != c.kind || a.Name != c.name {
			t.Errorf("%s in %s: %s %q, want %s %q", c.comm, c.cgroup, a.Kind, a.Name, c.kind, c.name)
		}
	}
	w := Who{Proc: t.TempDir(), Docker: sock}
	if a := w.Of(7, "/x"); a.Kind != "gone" {
		t.Error("a process that is not there:", a)
	}
	// One that was named a moment ago keeps its name after it ends.
	root := fakeProc(t, 7, "cat", "0::/")
	w = Who{Proc: root, Docker: sock}
	w.Of(7, "/x")
	os.RemoveAll(root + "/7")
	if a := w.Of(7, "/x"); a.Name != "cat" {
		t.Error("lost the name:", a)
	}
	if a := w.Of(8, "/x"); a.Kind != "gone" {
		t.Error("another process took its name:", a)
	}
	w = Who{Proc: fakeProc(t, 7, "dockerd", "0::/"), Docker: sock}
	if a := w.Of(7, "/mnt/fast/docker/containers/"+id+"/"+id+"-json.log"); a.Note != "Docker itself, for container jellyfin" {
		t.Error(a.Note)
	}
}

func TestSMBClientAddress(t *testing.T) {
	root := fakeProc(t, 7, "smbd[10.0.0.5]", "0::/")
	os.MkdirAll(root+"/7/fd", 0o755)
	os.MkdirAll(root+"/7/net", 0o755)
	os.Symlink("socket:[4242]", root+"/7/fd/5")
	head := "  sl  local_address rem_address   st tx rx tr tm retr uid timeout inode\n"
	// 192.168.1.20:50000 to port 445; a second line of another process's socket.
	os.WriteFile(root+"/7/net/tcp", []byte(head+
		"   0: 0100007F:01BD 6301A8C0:C350 01 0:0 0:0 0 0 0 9999 1\n"+
		"   1: 0100007F:01BD 1401A8C0:C350 01 0:0 0:0 0 0 0 4242 1\n"), 0o644)
	w := Who{Proc: root}
	if a := w.Of(7, "/x"); a.Note != "Windows file sharing (SMB), client 192.168.1.20" {
		t.Fatal(a.Note)
	}
}

func TestIOCounters(t *testing.T) {
	io := IO(" 8 1 sda1 10 0 80 1 5 0 40 1 0 2 2\n 8 17 sdb1 bad\n")
	if io["8:1"] != 15 || io["sda1"] != 15 || len(io) != 2 {
		t.Fatal(io)
	}
}

func TestCoveredMountIsNotWatched(t *testing.T) {
	all := ParseMounts(table + "38 30 0:70 / /var/mergerfs/p/disk1 rw - tmpfs tmpfs rw\n")
	for _, m := range Watched(all) {
		if m.Point == "/var/mergerfs/p/disk1" {
			t.Fatal("the hidden file system is watched:", m.FSType, m.Dev)
		}
	}
}

func TestPoolOfPoolsDiskNoticeLast(t *testing.T) {
	tr := NewTracker(100)
	tr.Mounts = append(watched(t), Mount{Point: "/mnt/all", FSType: "fuse.mergerfs", Branches: []string{"/mnt/p/media", "/mnt/fast"}})
	tr.Add(ev("/mnt/all/f", app, 0))
	tr.Add(ev("/mnt/p/media/f", merger, time.Millisecond))
	tr.Add(ev("/var/mergerfs/p/disk1/media/f", merger, 2*time.Millisecond))
	tr.Tick(t0.Add(time.Minute))
	want := "plex /var/mergerfs/p/disk1 /var/mergerfs/p/disk1/media/f via=/mnt/all/f"
	if got := lines(tr); got != want {
		t.Fatal(got)
	}
}

// mergerfs does not say for whom it reads or writes.
func TestSharedPoolFileCreditsNobodyWithAnothersWork(t *testing.T) {
	other := Actor{Kind: "container", Name: "backup"}
	disk := ev("/var/mergerfs/p/disk2/f", merger, 2*time.Millisecond)
	disk.What = Wrote
	looks := ev("/mnt/p/f", other, time.Millisecond)
	looks.What = Opened
	late := looks
	late.Time = t0.Add(3 * time.Millisecond)
	for name, events := range map[string][]Event{
		"both before the disk": {ev("/mnt/p/f", app, 0), looks, disk},
		"one after the disk":   {ev("/mnt/p/f", app, 0), disk, late},
	} {
		tr := NewTracker(100)
		tr.Mounts = watched(t)
		for _, e := range events {
			tr.Add(e)
		}
		got := map[string]Entry{}
		for _, e := range tr.Entries() {
			got[e.Who.Name] = e
		}
		if name == "both before the disk" && (got["plex"].What != Read || got["backup"].What != Opened) {
			t.Errorf("%s: plex %d, backup %d", name, got["plex"].What, got["backup"].What)
		}
		if got["backup"].What != Opened || got["plex"].What&Read == 0 {
			t.Errorf("%s: plex %d, backup %d", name, got["plex"].What, got["backup"].What)
		}
		if !got["plex"].Shared || !got["backup"].Shared {
			t.Errorf("%s: not marked as shared: %+v", name, got)
		}
	}
	// Control: one program alone is certain.
	tr := NewTracker(100)
	tr.Mounts = watched(t)
	tr.Add(ev("/mnt/p/f", app, 0))
	tr.Add(disk)
	if e := tr.Entries(); len(e) != 1 || e[0].Shared {
		t.Fatalf("%+v", e)
	}
}

func TestListedPoolFolder(t *testing.T) {
	tr := NewTracker(100)
	tr.Mounts = watched(t)
	d := ev("/var/mergerfs/p/disk2/b", merger, 0)
	d.What = Listed
	tr.Add(d)
	tr.Add(ev("/mnt/p/b", app, time.Millisecond))
	if e := tr.Entries(); len(e) != 1 || e[0].What != Listed {
		t.Fatalf("%+v", e)
	}
}

// A ZFS pool's mount has an anonymous device number and no line in diskstats.
func TestMountWithoutALineIsSaidNotMeasured(t *testing.T) {
	proc := t.TempDir()
	stats := func(text string) {
		if err := os.WriteFile(filepath.Join(proc, "diskstats"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := Mount{Point: "/mnt/tank", Dev: "0:55", FSType: "zfs", Source: "tank"}
	w := Watcher{Proc: proc, tracker: NewTracker(100), disks: map[string]*Disk{m.Point: describe(m)}, counters: map[string]uint64{}}
	w.tracker.Mounts = []Mount{m}
	stats("8 0 sda 1 0 0 0 1 0 0 0\n")
	w.Count()
	if why := w.Status().Disks[0].Unmeasured; !strings.Contains(why, "zfs") || !strings.Contains(why, "/proc/diskstats") {
		t.Errorf("not said why it is not measured: %q", why)
	}
	stats("0 55 tank 1 0 0 0 1 0 0 0\n")
	w.Count()
	if why := w.Status().Disks[0].Unmeasured; why != "" {
		t.Errorf("counted, but still said not measured: %q", why)
	}
}
