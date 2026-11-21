package mic

import (
	"bufio"
	"os/exec"
	"testing"
	"time"
)

func TestProcessGivesUpOnAHelperThatStopsAnswering(t *testing.T) {
	// sleep takes the block into its pipe and never writes a word back, which is what a wedged
	// helper looks like from here.
	cmd := exec.Command("sleep", "60")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skip("no sleep to stand in for the helper:", err)
	}
	e := &external{cmd: cmd, in: in, out: bufio.NewReader(out)}
	go func() { _ = cmd.Wait() }()
	defer e.Close()

	done := make(chan error, 1)
	go func() {
		_, err := e.Process(make([]int16, 320), make([]int16, 320))
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Process returned a block the helper never sent")
		}
		if e.Healthy() {
			t.Error("a helper that was killed for stalling still reports healthy")
		}
	case <-time.After(helperStall + 5*time.Second):
		t.Fatal("Process is still waiting on a helper that will never answer")
	}
}

// A helper that dies is not the end of WebRTC's canceller: the built-in filter stands in, a new helper
// is started after a wait, and the wait grows while they keep dying.
func TestCancellerRevivesWebRTC(t *testing.T) {
	was := startHelper
	t.Cleanup(func() { startHelper = was })
	starts := 0
	startHelper = func(...string) (*external, error) { starts++; return &external{}, nil }

	c := &canceller{engine: "builtin"}
	if got := c.setEngine("webrtc"); got != "webrtc" || starts != 1 {
		t.Fatalf("setEngine = %q after %d starts", got, starts)
	}
	now := time.Now()
	c.ext, c.engine = nil, "builtin"
	c.died(now)
	if c.backoff != respawnFirst {
		t.Fatalf("first wait %v, want %v", c.backoff, respawnFirst)
	}
	c.revive(now)
	if c.respawn != nil {
		t.Fatal("a new helper started before the wait was over")
	}
	c.revive(now.Add(respawnFirst))
	for range 200 {
		c.revive(now.Add(respawnFirst))
		if c.ext != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if c.ext == nil || c.engine != "webrtc" || starts != 2 {
		t.Fatalf("engine %q, %d starts: WebRTC not back", c.engine, starts)
	}
	// Dying again soon after waits longer; after running a long while, the short wait again.
	c.ext = nil
	c.died(now.Add(respawnFirst + time.Second))
	if c.backoff != 2*respawnFirst {
		t.Fatalf("second wait %v, want %v", c.backoff, 2*respawnFirst)
	}
	c.since = now
	c.died(now.Add(respawnForgive + time.Minute))
	if c.backoff != respawnFirst {
		t.Fatalf("wait after a long run %v, want %v", c.backoff, respawnFirst)
	}
	// Asked for the built-in filter: nothing is started again.
	c.setEngine("builtin")
	c.retryAt = time.Time{}
	c.revive(now.Add(time.Hour))
	if c.respawn != nil {
		t.Fatal("a helper started for an engine not asked for")
	}
}
