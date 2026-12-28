// Package activity says which container, virtual machine or program touches
// the files on a disk. It listens to the kernel (fanotify, /proc) and never
// looks into a watched file system itself.
package activity

import (
	"path"
	"strconv"
	"strings"
)

// Mount is one line of a mountinfo file.
type Mount struct {
	ID       int
	Dev      string // major:minor
	Root     string // the folder of the file system that is mounted here
	Point    string
	FSType   string
	Source   string
	Branches []string // mergerfs only: the folders the pool is made of
}

func (m Mount) Mergerfs() bool { return m.FSType == "fuse.mergerfs" }

// unescape undoes the octal escapes of mountinfo (space is \040).
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// ParseMounts reads the text of /proc/PID/mountinfo (proc_pid_mountinfo(5)).
func ParseMounts(text string) []Mount {
	var out []Mount
	for _, line := range strings.Split(text, "\n") {
		left, right, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		f, g := strings.Fields(left), strings.Fields(right)
		if len(f) < 5 || len(g) < 2 {
			continue
		}
		id, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		out = append(out, Mount{ID: id, Dev: f[2], Root: unescape(f[3]), Point: unescape(f[4]), FSType: g[0], Source: unescape(g[1])})
	}
	return out
}

// File systems that hold files on disks of this server. Network file systems and
// memory file systems are left out on purpose.
var diskTypes = map[string]bool{
	"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "zfs": true, "bcachefs": true,
	"f2fs": true, "vfat": true, "exfat": true, "ntfs": true, "ntfs3": true, "fuseblk": true, "reiserfs": true,
	"fuse.mergerfs": true,
}

// Where MOS mounts pools and disks.
var roots = []string{"/mnt/", "/var/mergerfs/", "/var/snapraid/"}

// Watched picks the mounts to listen to. A later mount on the same folder
// covers the earlier one, whatever its type: what is covered is not watched.
func Watched(all []Mount) []Mount {
	top := map[string]int{}
	for i, m := range all {
		top[m.Point] = i
	}
	var out []Mount
	for i, m := range all {
		if top[m.Point] != i || !diskTypes[m.FSType] {
			continue
		}
		for _, r := range roots {
			if strings.HasPrefix(m.Point, r) {
				out = append(out, m)
				break
			}
		}
	}
	return out
}

// Branches reads the folders of a mergerfs pool from its command line:
// mergerfs [-o options] branch1:branch2 mountpoint. Globs are matched against
// the mount points, not against the disks.
func Branches(args []string, point string, all []Mount) []string {
	var free []string
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-o":
			i++
		case a == "" || strings.HasPrefix(a, "-"):
		default:
			free = append(free, a)
		}
	}
	if len(free) < 2 || path.Clean(free[len(free)-1]) != point {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(b string) {
		if !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	for _, b := range strings.Split(free[len(free)-2], ":") {
		b, _, _ = strings.Cut(b, "=") // =RW, =RO, =NC
		if !strings.HasPrefix(b, "/") {
			continue
		}
		b = path.Clean(b)
		if !strings.ContainsAny(b, "*?[") {
			add(b)
			continue
		}
		for _, m := range all {
			if ok, _ := path.Match(b, m.Point); ok {
				add(m.Point)
			}
		}
	}
	return out
}

// under gives the path of p inside dir: "" for dir itself.
func under(p, dir string) (string, bool) {
	if p == dir {
		return "", true
	}
	if dir == "/" {
		return p, strings.HasPrefix(p, "/")
	}
	if strings.HasPrefix(p, dir+"/") {
		return p[len(dir):], true
	}
	return "", false
}

// mountOf finds the mount that holds p: the longest mount point above it.
func mountOf(p string, mounts []Mount) (Mount, bool) {
	var best Mount
	found := false
	for _, m := range mounts {
		if _, ok := under(p, m.Point); ok && (!found || len(m.Point) >= len(best.Point)) {
			best, found = m, true
		}
	}
	return best, found
}

// uppers gives the pool paths under which the file p of a branch is also seen.
func uppers(p string, mounts []Mount) []string {
	var out []string
	for _, m := range mounts {
		for _, b := range m.Branches {
			if rel, ok := under(p, b); ok {
				out = append(out, m.Point+rel)
			}
		}
	}
	return out
}

// hostPath turns a path inside another mount namespace (a container's) into
// this server's path. theirs is that namespace's mount of the file.
func hostPath(p string, theirs Mount, mounts []Mount) (string, bool) {
	rel, ok := under(p, theirs.Point)
	if !ok {
		return "", false
	}
	inFS := path.Join("/", theirs.Root, rel)
	for _, m := range mounts {
		if m.Dev != theirs.Dev {
			continue
		}
		if r, ok := under(inFS, m.Root); ok {
			return path.Clean(m.Point + r), true
		}
	}
	return "", false
}
