package platform_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kshitijskumar/dom/internal/platform"
)

func TestProcessIdentity(t *testing.T) {
	a, err := platform.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := platform.ProcessIdentity(os.Getpid())
	if a != b {
		t.Fatalf("same process read twice differs: %q %q", a, b)
	}
	boot, err := platform.BootID()
	if err != nil || platform.IdentityBootPart(a) != boot {
		t.Fatalf("boot part %q vs %q (%v)", platform.IdentityBootPart(a), boot, err)
	}

	// Start times tick at 10ms; make sure the child starts in a later tick.
	time.Sleep(50 * time.Millisecond)
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	c, err := platform.ProcessIdentity(child.Process.Pid)
	if err != nil || c == a {
		t.Fatalf("a different process must differ: %q %q %v", c, a, err)
	}
	child.Process.Kill()
	child.Wait()
	if _, err := platform.ProcessIdentity(child.Process.Pid); err == nil {
		t.Fatal("a dead pid must be an error")
	}
}

// A process name containing a space and ')' must not confuse the parser.
func TestProcessIdentityOddProcessName(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	data, err := os.ReadFile(sleep)
	if err != nil {
		t.Skip("cannot read sleep binary")
	}
	odd := t.TempDir() + "/a b) (c"
	if err := os.WriteFile(odd, data, 0o700); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(odd, "30")
	if err := child.Start(); err != nil {
		t.Skip("cannot run a copied sleep: " + err.Error())
	}
	defer func() { child.Process.Kill(); child.Wait() }()
	id, err := platform.ProcessIdentity(child.Process.Pid)
	if err != nil || strings.Count(id, "|") != 1 {
		t.Fatalf("identity %q err %v", id, err)
	}
	again, _ := platform.ProcessIdentity(child.Process.Pid)
	if id != again {
		t.Fatalf("unstable: %q %q", id, again)
	}
}
