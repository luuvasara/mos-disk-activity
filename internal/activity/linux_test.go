//go:build linux

package activity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPoolBranchesAreNotTakenFromAContainer(t *testing.T) {
	args := []string{"mergerfs", "/var/mergerfs/p/disk1", "/mnt/p"}
	host := Watcher{Proc: fakeProc(t, 5, "mergerfs", "0::/", args...)}
	if host.mergerfsArgs("/mnt/p") == nil {
		t.Error("the server's own mergerfs was not found")
	}
	inside := Watcher{Proc: fakeProc(t, 5, "mergerfs", "0::/docker/"+strings.Repeat("ab", 32), args...)}
	if a := inside.mergerfsArgs("/mnt/p"); a != nil {
		t.Error("taken from a container:", a)
	}
}

// realFile opens a file below a temporary folder that stands for a watched disk.
func realFile(t *testing.T, names ...string) (*Watcher, string, func() int) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(append([]string{dir}, names...)...)
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("x"), 0o644)
	open := func() int {
		fd, err := syscall.Open(p, syscall.O_RDONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		return fd
	}
	w := &Watcher{Proc: "/proc", fd: -1, tracker: NewTracker(100), disks: map[string]*Disk{}}
	fd := open()
	w.tracker.Mounts = []Mount{{ID: w.mountID(fd), Point: dir, FSType: "ext4"}}
	syscall.Close(fd)
	return w, p, open
}

func TestReadAndWriteInOneNotice(t *testing.T) {
	w, _, open := realFile(t, "f")
	w.handle(fanAccess|fanModify, open(), os.Getppid())
	if e := w.tracker.Entries(); len(e) != 1 || e[0].What != Read|Wrote {
		t.Fatalf("%+v", e)
	}
}

func TestLongPathIsKeptAndShownShort(t *testing.T) {
	long := strings.Repeat("d", 100)
	w, p, open := realFile(t, long, long, long, long, "f")
	w.handle(fanOpen, open(), os.Getppid())
	if e := w.tracker.Entries(); len(e) != 1 || e[0].Path != p {
		t.Fatalf("not recorded with its whole path: %d lines", len(e))
	}
	if e := w.Status().Entries; len(e) != 1 || len(e[0].Path) > 400 || !strings.HasSuffix(e[0].Path, "/f") {
		t.Fatalf("not shown short: %+v", e)
	}
}

// Mount ids are used again once a mount is gone.
func TestReusedMountID(t *testing.T) {
	fd, err := syscall.Open("/dev/null", syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	proc := t.TempDir()
	os.MkdirAll(proc+"/self/fdinfo", 0o755)
	os.WriteFile(fmt.Sprintf("%s/self/fdinfo/%d", proc, fd), []byte("pos:\t0\nmnt_id:\t99\n"), 0o644)
	table := func(pid int, root, point string) {
		os.MkdirAll(fmt.Sprintf("%s/%d", proc, pid), 0o755)
		os.WriteFile(fmt.Sprintf("%s/%d/mountinfo", proc, pid), []byte("99 1 8:1 "+root+" "+point+" rw - ext4 /dev/sda1 rw\n"), 0o644)
	}
	w := &Watcher{Proc: proc, tracker: NewTracker(100), disks: map[string]*Disk{}}
	w.tracker.Mounts = []Mount{{ID: 30, Dev: "8:1", Root: "/", Point: "/var/mergerfs/p/disk1", FSType: "ext4"}}
	place := func(pid int, p string) string {
		e := Event{Time: time.Now()}
		w.place(fd, pid, p, &e)
		return e.Path
	}
	for _, root := range []string{"/a", "/b"} { // a container goes, another gets the number
		table(5, root, "/data")
		if got, want := place(5, "/data/f"), "/var/mergerfs/p/disk1"+root+"/f"; got != want {
			t.Fatalf("%q, want %q", got, want)
		}
	}
	// A program that just ended is placed as it was a moment ago; another one is not.
	os.RemoveAll(proc + "/5")
	if got := place(5, "/data/f"); got != "/var/mergerfs/p/disk1/b/f" {
		t.Fatal("lost:", got)
	}
	if got := place(6, "/data/f"); got == "/var/mergerfs/p/disk1/b/f" {
		t.Fatal("another program's table was used:", got)
	}
	// The number of a watched mount that went is given to a container's mount.
	w.tracker.Mounts[0].ID = 99
	table(7, "/c", "/data")
	if got := place(7, "/data/f"); got != "/var/mergerfs/p/disk1/c/f" {
		t.Fatal("taken for the watched mount:", got)
	}
}

// After a mount over a pool both mergerfs programs run; the newer one serves it.
func TestNewestMergerfsServesTheMountPoint(t *testing.T) {
	proc := t.TempDir()
	for pid, p := range map[int]struct {
		start  int
		branch string
	}{5: {100, "/old"}, 9: {200, "/new"}} {
		dir := fmt.Sprintf("%s/%d", proc, pid)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(dir+"/comm", []byte("mergerfs\n"), 0o644)
		os.WriteFile(dir+"/cmdline", []byte("mergerfs\x00"+p.branch+"\x00/mnt/p\x00"), 0o644)
		os.WriteFile(dir+"/stat", []byte(fmt.Sprintf("%d (mergerfs) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0\n", pid, p.start)), 0o644)
	}
	w := Watcher{Proc: proc}
	if a := w.mergerfsArgs("/mnt/p"); len(a) < 2 || a[1] != "/new" {
		t.Fatal(a)
	}
}

func TestFileNamedDeletedKeepsItsName(t *testing.T) {
	w, p, open := realFile(t, "notes (deleted)")
	w.handle(fanOpen, open(), os.Getppid())
	if e := w.tracker.Entries(); len(e) != 1 || e[0].Path != p {
		t.Fatalf("%+v", e)
	}
	// Control: a file that really is gone is named without the kernel's mark.
	w, p, open = realFile(t, "gone")
	fd := open()
	os.Remove(p)
	w.handle(fanOpen, fd, os.Getppid())
	if e := w.tracker.Entries(); len(e) != 1 || e[0].Path != p {
		t.Fatalf("%+v", e)
	}
}
