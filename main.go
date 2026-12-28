// mos-disk-activity says which container, virtual machine or program uses the
// disks of a MOS server.
// usage: mos-disk-activity start|stop|boot|restart|status|save|clear|reload|forget|remove
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"diskactivity/internal/activity"
)

// The places the program uses; tests point them elsewhere.
var (
	dir        = "/boot/optional/plugins/disk-activity"
	runtimeDir = "/run/mos-disk-activity"
	procDir    = "/proc"
	docker     = "/var/run/docker.sock"
)

const (
	defaultHistory, minHistory, maxHistory = 1000, 100, 5000
)

type settings struct {
	Enabled bool `json:"enabled"`
	History int  `json:"history"`
}

// readSettings gives the defaults for what is missing: on, 1000 lines.
func readSettings(file string) (settings, error) {
	s := settings{Enabled: true}
	b, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return s, err
	}
	if err == nil {
		if err := json.Unmarshal(b, &s); err != nil {
			return s, fmt.Errorf("%s is not valid JSON: %w", file, err)
		}
	}
	if s.History == 0 {
		s.History = defaultHistory
	}
	s.History = min(max(s.History, minHistory), maxHistory)
	return s, nil
}

func socket() string { return filepath.Join(runtimeDir, "socket") }

var errStopped = errors.New("the watching is not running")

// ask sends one word to the running program and returns its answer.
func ask(word string) ([]byte, error) {
	c, err := net.DialTimeout("unix", socket(), 2*time.Second)
	if err != nil {
		return nil, errStopped
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	if _, err := fmt.Fprintln(c, word); err != nil {
		return nil, err
	}
	return io.ReadAll(c)
}

type reply struct {
	activity.Status
	SavedAt *time.Time `json:"saved_at,omitempty"`
	Error   string     `json:"error,omitempty"`
}

func savedAt() *time.Time {
	h, err := readSaved(dir)
	if err != nil || h.At.IsZero() {
		return nil
	}
	return &h.At
}

func answer(w *activity.Watcher, word string) reply {
	var r reply
	switch word {
	case "status":
		r.Status = w.Status()
	case "save":
		if err := writeSaved(dir, savedHistory{At: time.Now(), Entries: w.History()}); err != nil {
			r.Error = "not saved: " + err.Error()
		}
		r.Running = true
	case "clear":
		w.Clear()
		r.Running = true
	case "reload":
		s, err := readSettings(filepath.Join(dir, "settings.json"))
		if err != nil {
			r.Error = err.Error()
		} else {
			w.Resize(s.History)
		}
		r.Running = true
	default:
		r.Error = "unknown word"
	}
	r.SavedAt = savedAt()
	return r
}

// daemon watches and answers on a socket that only root can open.
func daemon() error {
	s, err := readSettings(filepath.Join(dir, "settings.json"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(runtimeDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	// Held until the end: a closed file, also one Go tidies away, gives up its lock.
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("it is running already")
	}
	w, err := activity.New(s.History, procDir, docker)
	if err != nil {
		return err
	}
	if h, err := readSaved(dir); err != nil {
		fmt.Fprintln(os.Stderr, "saved history:", err)
	} else {
		w.Load(h.Entries)
	}
	if err := w.Rescan(); err != nil {
		return err
	}
	w.Count()
	_ = os.Remove(socket())
	l, err := net.Listen("unix", socket())
	if err != nil {
		return err
	}
	if err := os.Chmod(socket(), 0o600); err != nil {
		return err
	}
	failed := make(chan error, 1)
	go func() { failed <- w.Listen() }()
	go w.Housekeep()
	quit := make(chan struct{})
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				failed <- err
				return
			}
			_ = c.SetDeadline(time.Now().Add(30 * time.Second))
			word, _ := bufio.NewReader(io.LimitReader(c, 32)).ReadString('\n')
			word = strings.TrimSpace(word)
			if word == "quit" {
				fmt.Fprintln(c, `{"running":false}`)
				c.Close()
				close(quit)
				return
			}
			_ = json.NewEncoder(c).Encode(answer(w, word))
			c.Close()
		}
	}()
	select {
	case <-quit:
		return os.Remove(socket())
	case err := <-failed:
		return err
	}
}

// start runs the daemon in a session of its own, with an empty environment:
// MOS's API gives its programs more than they need.
func start() error {
	if _, err := ask("status"); err == nil {
		return nil
	}
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(runtimeDir, "log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	c := exec.Command(self, "daemon")
	c.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	c.Dir = "/"
	c.Stderr = log
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	for range 100 {
		select {
		case <-done:
			b, _ := os.ReadFile(log.Name())
			return fmt.Errorf("the watching did not start: %s", strings.TrimSpace(string(b)))
		case <-time.After(100 * time.Millisecond):
		}
		if _, err := ask("status"); err == nil {
			return nil
		}
	}
	return errors.New("the watching did not answer within 10 seconds")
}

func stop() error {
	if _, err := ask("quit"); err != nil && !errors.Is(err, errStopped) {
		return err
	}
	// The socket goes first; the daemon has ended when its lock is free.
	for range 50 {
		if ended() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the watching did not stop")
}

// ended says that no daemon holds the lock.
func ended() bool {
	lock, err := os.Open(filepath.Join(runtimeDir, "lock"))
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	defer lock.Close()
	return syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

func boot() error {
	s, err := readSettings(filepath.Join(dir, "settings.json"))
	if err != nil || !s.Enabled {
		return err
	}
	return start()
}

func stoppedReply(out io.Writer) error {
	s, err := readSettings(filepath.Join(dir, "settings.json"))
	if err != nil {
		return err
	}
	r := reply{Status: activity.Status{Limit: s.History, Disks: []activity.Disk{}, Entries: []activity.Entry{}}, SavedAt: savedAt()}
	if h, err := readSaved(dir); err != nil {
		return err
	} else if h.Entries != nil {
		r.Entries = activity.Shorten(h.Entries)
	}
	return json.NewEncoder(out).Encode(r)
}

// passOn asks the daemon and prints its answer; a refusal goes to stderr.
func passOn(out io.Writer, word string) error {
	b, err := ask(word)
	if errors.Is(err, errStopped) && word == "status" {
		return stoppedReply(out)
	}
	if err != nil {
		return err
	}
	var r struct{ Error string }
	if err := json.Unmarshal(b, &r); err != nil {
		return fmt.Errorf("the running program gave no usable answer: %w", err)
	}
	if r.Error != "" {
		return errors.New(r.Error)
	}
	_, err = out.Write(b)
	return err
}

func command(out io.Writer, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: mos-disk-activity start|stop|boot|restart|status|save|clear|reload|forget|remove")
	}
	done := func(err error) error {
		if err != nil {
			return err
		}
		return passOn(out, "status")
	}
	switch args[0] {
	case "daemon":
		return daemon()
	case "start":
		return done(start())
	case "stop":
		return done(stop())
	case "boot":
		return boot()
	case "restart":
		return errors.Join(stop(), boot())
	case "status", "save", "clear":
		return passOn(out, args[0])
	case "reload": // after the settings changed
		if _, err := ask("status"); errors.Is(err, errStopped) {
			return passOn(out, "status")
		}
		return passOn(out, "reload")
	case "forget":
		return done(removeSaved(dir))
	case "remove":
		return errors.Join(stop(), removeSaved(dir))
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func main() {
	if err := command(os.Stdout, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
