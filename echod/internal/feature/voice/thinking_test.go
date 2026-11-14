package voice

import (
	"sync/atomic"
	"testing"
	"time"
)

// The pulse sounds while the turn thinks, not before thinkSoundAfter, and stops once it moves on.
func TestThinkingSound(t *testing.T) {
	var n atomic.Int32
	oldPlay, oldAfter, oldEvery := thinkSoundPlay, thinkSoundAfter, thinkSoundEvery
	thinkSoundPlay = func() { n.Add(1) }
	thinkSoundAfter, thinkSoundEvery = 40*time.Millisecond, 30*time.Millisecond
	defer func() { thinkSoundPlay, thinkSoundAfter, thinkSoundEvery = oldPlay, oldAfter, oldEvery }()

	c := &conversation{}
	c.enter(phaseThinking)
	c.startThinkingSound()
	time.Sleep(20 * time.Millisecond)
	if got := n.Load(); got != 0 {
		t.Fatalf("a pulse before the answer was late: %d", got)
	}
	time.Sleep(120 * time.Millisecond)
	if got := n.Load(); got < 2 {
		t.Fatalf("pulses while thinking: %d, want at least 2", got)
	}
	c.enter(phaseReplying)
	if c.thinkStop != nil {
		t.Fatal("leaving thinking left the pulse going")
	}
	time.Sleep(10 * time.Millisecond)
	was := n.Load()
	time.Sleep(100 * time.Millisecond)
	if got := n.Load(); got != was {
		t.Fatalf("pulses after the reply started: %d more", got-was)
	}
}
