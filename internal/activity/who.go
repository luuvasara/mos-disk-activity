package activity

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Actor is the one that touched a file.
type Actor struct {
	Kind    string `json:"kind"` // container, lxc, vm, program, pool, gone
	Name    string `json:"name"`
	Program string `json:"program,omitempty"`
	Note    string `json:"note,omitempty"`
	Pid     int    `json:"pid,omitempty"`

	mergerfs bool
}

func (a Actor) key() string { return a.Kind + "\x00" + a.Name + "\x00" + a.Program + "\x00" + a.Note }

var (
	dockerRe = regexp.MustCompile(`(?:/docker/|/docker-)([0-9a-f]{64})`)
	lxcRe    = regexp.MustCompile(`(?m)/lxc(?:\.payload\.|/)([^/\n]+)`)
	vmRe     = regexp.MustCompile(`(?m)/machine[^\n]*?qemu(?:-|\\x2d)\d+(?:-|\\x2d)([^/\n]+?)(?:\.libvirt-qemu|\.scope)`)
	idInPath = regexp.MustCompile(`/containers/([0-9a-f]{64})/`)
)

// Who finds out what a process is, from /proc and from Docker's own API.
type Who struct {
	Proc   string // "/proc"
	Docker string // Docker's socket
	names  map[string]dockerName
	known  map[int]knownActor
}

type knownActor struct {
	a  Actor
	at time.Time
}

type dockerName struct {
	name string
	at   time.Time
}

func (w *Who) read(pid int, file string) string {
	b, err := os.ReadFile(fmt.Sprintf("%s/%d/%s", w.Proc, pid, file))
	if err != nil {
		return ""
	}
	return string(b)
}

// container gives the name of a Docker container, or its short id.
func (w *Who) container(id string) string {
	if n, ok := w.names[id]; ok && time.Since(n.at) < time.Minute {
		return n.name
	}
	name := id[:12]
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", w.Docker)
		}}}
	if res, err := client.Get("http://docker/containers/" + id + "/json"); err == nil {
		var v struct{ Name string }
		if res.StatusCode == http.StatusOK && json.NewDecoder(res.Body).Decode(&v) == nil && v.Name != "" {
			name = strings.TrimPrefix(v.Name, "/")
		}
		res.Body.Close()
	}
	if w.names == nil || len(w.names) > 500 {
		w.names = map[string]dockerName{}
	}
	w.names[id] = dockerName{name, time.Now()}
	return name
}

// Of names the process pid. Notices can be read just after a program ended:
// it then keeps the name it had a moment ago.
func (w *Who) Of(pid int, path string) Actor {
	a := w.look(pid, path)
	if a.Kind == "gone" {
		if k, ok := w.known[pid]; ok && time.Since(k.at) < 10*time.Second {
			return k.a
		}
		return a
	}
	if w.known == nil || len(w.known) > 2000 {
		w.known = map[int]knownActor{}
	}
	w.known[pid] = knownActor{a, time.Now()}
	return a
}

// look reads what a running process is. path is the file it touched; Docker's own programs
// write a container's log, and the path says which container.
func (w *Who) look(pid int, path string) Actor {
	comm := strings.TrimSpace(w.read(pid, "comm"))
	if comm == "" {
		return Actor{Kind: "gone", Name: "a program that had already ended", Pid: pid}
	}
	a := Actor{Kind: "program", Name: comm, Pid: pid, mergerfs: comm == "mergerfs"}
	cgroup := w.read(pid, "cgroup")
	args := strings.Split(strings.TrimRight(w.read(pid, "cmdline"), "\x00"), "\x00")
	if m := dockerRe.FindStringSubmatch(cgroup); m != nil {
		return Actor{Kind: "container", Name: w.container(m[1]), Program: comm, Pid: pid}
	}
	if m := lxcRe.FindStringSubmatch(cgroup); m != nil {
		return Actor{Kind: "lxc", Name: m[1], Program: comm, Pid: pid}
	}
	if strings.HasPrefix(comm, "qemu-system") || strings.HasPrefix(comm, "qemu-kvm") {
		for i := 0; i+1 < len(args); i++ {
			if args[i] != "-name" {
				continue
			}
			name, _, _ := strings.Cut(strings.TrimPrefix(args[i+1], "guest="), ",")
			return Actor{Kind: "vm", Name: name, Program: comm, Pid: pid}
		}
	}
	if m := vmRe.FindStringSubmatch(cgroup); m != nil {
		return Actor{Kind: "vm", Name: strings.ReplaceAll(m[1], `\x2d`, "-"), Program: comm, Pid: pid}
	}
	switch {
	case comm == "nfsd":
		a.Note = "serving a network (NFS) client; the server cannot say which one"
	case strings.HasPrefix(comm, "smbd"):
		a.Note = "Windows file sharing (SMB)"
		if ip := w.peer(pid, 445); ip != "" {
			a.Note += ", client " + ip
		}
	case comm == "mergerfs":
		a.Note = "the program that joins the disks of a pool"
	case comm == "dockerd" || strings.HasPrefix(comm, "containerd"):
		a.Note = "Docker itself"
		if m := idInPath.FindStringSubmatch(path); m != nil {
			a.Note += ", for container " + w.container(m[1])
		}
	default:
		if p := w.parent(pid); p != "" {
			a.Note = "started by " + p
		}
	}
	return a
}

// parent gives the name of the process that started pid, when that says something.
func (w *Who) parent(pid int) string {
	// proc_pid_stat(5): "pid (comm) state ppid ...", and comm may hold anything.
	s := w.read(pid, "stat")
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	if len(f) < 2 {
		return ""
	}
	ppid, err := strconv.Atoi(f[1])
	if err != nil || ppid <= 2 {
		return ""
	}
	return strings.TrimSpace(w.read(ppid, "comm"))
}

// peer gives the address of the client connected to pid on the local port.
func (w *Who) peer(pid, port int) string {
	dir := fmt.Sprintf("%s/%d/fd", w.Proc, pid)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	sockets := map[string]bool{}
	for _, e := range entries {
		if t, err := os.Readlink(dir + "/" + e.Name()); err == nil && strings.HasPrefix(t, "socket:[") {
			sockets[strings.TrimSuffix(t[len("socket:["):], "]")] = true
		}
	}
	for _, table := range []string{"net/tcp", "net/tcp6"} {
		for _, line := range strings.Split(w.read(pid, table), "\n") {
			f := strings.Fields(line)
			// local, remote, state (01 is established), ..., inode
			if len(f) < 10 || f[3] != "01" || !sockets[f[9]] || !strings.HasSuffix(f[1], fmt.Sprintf(":%04X", port)) {
				continue
			}
			if ip := address(f[2]); ip != "" {
				return ip
			}
		}
	}
	return ""
}

// address decodes an address of /proc/net/tcp: hex, in 4 byte words of the
// machine's byte order (little on amd64 and arm64).
func address(s string) string {
	h, _, _ := strings.Cut(s, ":")
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 4 && len(b) != 16 {
		return ""
	}
	for i := 0; i+4 <= len(b); i += 4 {
		binary.BigEndian.PutUint32(b[i:], binary.LittleEndian.Uint32(b[i:]))
	}
	ip, ok := netip.AddrFromSlice(b)
	if !ok {
		return ""
	}
	return ip.Unmap().String()
}
