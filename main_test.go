package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"diskactivity/internal/activity"
)

func places(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	oldDir, oldRun := dir, runtimeDir
	dir, runtimeDir = filepath.Join(base, "conf"), filepath.Join(base, "run")
	os.MkdirAll(dir, 0o755)
	t.Cleanup(func() { dir, runtimeDir = oldDir, oldRun })
	return base
}

func TestSettingsDefaults(t *testing.T) {
	places(t)
	file := filepath.Join(dir, "settings.json")
	for text, want := range map[string]settings{
		"":                                {true, 1000},
		`{}`:                              {true, 1000},
		`{"enabled":false,"history":7}`:   {false, 100},
		`{"history":1000000}`:             {true, 5000},
		`{"enabled":true,"history":2000}`: {true, 2000},
	} {
		if text != "" {
			os.WriteFile(file, []byte(text), 0o644)
		}
		if s, err := readSettings(file); err != nil || s != want {
			t.Errorf("%q: %+v %v", text, s, err)
		}
		os.Remove(file)
	}
}

func history() savedHistory {
	return savedHistory{At: time.Now(), Entries: []activity.Entry{{Path: "/mnt/p/secret", Count: 1}}}
}

func TestSaveAndForget(t *testing.T) {
	places(t)
	if err := writeSaved(dir, history()); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, savedName))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode(), err)
	}
	var out bytes.Buffer
	if err := command(&out, []string{"status"}); err != nil {
		t.Fatal(err)
	}
	var r reply
	if json.Unmarshal(out.Bytes(), &r) != nil || r.Running || r.SavedAt == nil || len(r.Entries) != 1 {
		t.Fatal(out.String())
	}
	if err := command(&out, []string{"forget"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, savedName)); !os.IsNotExist(err) {
		t.Fatal("still there", err)
	}
}

func TestNothingGoesThroughALink(t *testing.T) {
	base := places(t)
	other := filepath.Join(base, "other")
	os.MkdirAll(other, 0o755)
	os.Symlink(other, filepath.Join(base, "link"))
	if err := writeSaved(filepath.Join(base, "link"), history()); err == nil {
		t.Fatal("wrote through a linked folder")
	}
	target := filepath.Join(other, "target")
	os.WriteFile(target, []byte(`{"at":"2026-01-01T00:00:00Z"}`), 0o600)
	os.Symlink(target, filepath.Join(dir, savedName))
	if _, err := readSaved(dir); err == nil {
		t.Fatal("read through a linked file")
	}
	// Writing replaces the link itself and leaves what it points at.
	if err := writeSaved(dir, history()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); strings.Contains(string(b), "secret") {
		t.Fatal("wrote into the link's target")
	}
	if h, err := readSaved(dir); err != nil || len(h.Entries) != 1 {
		t.Fatal(h, err)
	}
}

func TestStoppedSaysSo(t *testing.T) {
	places(t)
	if err := command(&bytes.Buffer{}, []string{"save"}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatal(err)
	}
	if err := command(&bytes.Buffer{}, []string{"stop"}); err != nil {
		t.Fatal(err)
	}
	if err := command(&bytes.Buffer{}, []string{"nonsense"}); err == nil {
		t.Fatal("accepted")
	}
}

// The socket goes before the daemon has ended; only its lock says it has.
func TestStopWaitsForTheDaemonToEnd(t *testing.T) {
	places(t)
	os.MkdirAll(runtimeDir, 0o700)
	lock, err := os.OpenFile(filepath.Join(runtimeDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	time.AfterFunc(400*time.Millisecond, func() { lock.Close() })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(began); d < 400*time.Millisecond {
		t.Fatal("reported after", d, "with the daemon still there")
	}
}
