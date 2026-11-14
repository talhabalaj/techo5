package voice

import (
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/speaker"
)

// The thinking sound: while the device waits on an answer, a soft two-note pulse says it is still at
// work, so a slow model or a Home Assistant call is not mistaken for the device having given up. It
// starts only once an answer is late (a quick one never hears it) and stops the moment the turn leaves
// thinking, whatever it moves to.
var (
	thinkSoundAfter = 600 * time.Millisecond
	thinkSoundEvery = 1400 * time.Millisecond
	thinkSoundLevel = 0.12 // the wake and end tones' 0.3 would be nagging, repeated
	thinkSoundNotes = []speaker.Note{{Freq: 587, Ms: 70}, {Freq: 0, Ms: 50}, {Freq: 784, Ms: 90}}
	// thinkSoundPlay sounds one pulse; a test replaces it.
	thinkSoundPlay = func() {
		d := speaker.Sound()
		if d == nil {
			return
		}
		d.Interject(func(p *speaker.Player) { p.Chime(thinkSoundLevel, thinkSoundNotes...) })
	}
)

// startThinkingSound starts the pulse for this thinking phase. Called from the turn's own loop.
func (c *conversation) startThinkingSound() {
	c.stopThinkingSound()
	stop := make(chan struct{})
	c.thinkStop = stop
	// Read here, on the loop, so the pulse never reads them while a test sets them.
	after, every, play := thinkSoundAfter, thinkSoundEvery, thinkSoundPlay
	go func() {
		t := time.NewTimer(after)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
			}
			// The phase is read again as the pulse is due: the stop may be on its way.
			if phase(c.visible.Load()) != phaseThinking {
				return
			}
			if !config.Quiet() {
				play()
			}
			t.Reset(every)
		}
	}()
}

// stopThinkingSound ends the pulse, if one is going. Called from the turn's own loop.
func (c *conversation) stopThinkingSound() {
	if c.thinkStop != nil {
		close(c.thinkStop)
		c.thinkStop = nil
	}
}
