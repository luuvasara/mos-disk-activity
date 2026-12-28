//go:build linux

package activity

import (
	"strings"
	"testing"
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
