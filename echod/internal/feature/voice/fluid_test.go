package voice

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/led"
	"github.com/HuskerMinion/techo5/echod/internal/lib/realtime"
	esphome "github.com/ygelfand/go-esphome-device"
)

// A fluid session asks the provider to take turns, never sends the end of speech itself, passes on when
// speech starts and stops, and drops what is left of an answer it canceled until the next one begins.
func TestFluidSession(t *testing.T) {
	g := newRTRig(t)
	_ = config.Set().Realtime().SetClassic(false)
	var dialed realtime.Config
	plain := g.r.dial
	g.r.dial = func(ctx context.Context, c realtime.Config) (rtSession, error) {
		dialed = c
		return plain(ctx, c)
	}
	_ = g.r.Start("")
	s := g.waitDial(t)
	if !dialed.ServerTurns || dialed.Silence != fluidSilence || dialed.Threshold != fluidThreshold {
		t.Fatalf("dialed %+v, want the provider taking turns", dialed)
	}
	// The conversation hears that it is open, to count the time to speak in from then.
	g.waitPosted(t, evOpened)
	_ = g.r.Audio(frame(160))
	_ = g.r.End()
	time.Sleep(20 * time.Millisecond)
	s.mu.Lock()
	ended := s.ended
	s.mu.Unlock()
	if ended != 0 {
		t.Fatalf("the device asked for the answer %d times; the provider decides", ended)
	}

	s.events <- realtime.Event{Kind: realtime.SpeechStarted}
	s.events <- realtime.Event{Kind: realtime.SpeechStopped}
	g.waitPosted(t, evUserDone)

	// An answer talked over: the rest of its audio, and its end, go nowhere.
	s.events <- realtime.Event{Kind: realtime.Responding}
	s.events <- realtime.Event{Kind: realtime.Audio, PCM: []int16{1, 2}, Rate: 24000}
	g.waitPosted(t, evStreamAudio)
	g.r.CancelReply()
	s.events <- realtime.Event{Kind: realtime.Audio, PCM: []int16{3, 4}, Rate: 24000}
	s.events <- realtime.Event{Kind: realtime.Said, Text: "half an ans"}
	s.events <- realtime.Event{Kind: realtime.Interrupt}
	// The next answer is heard whole.
	s.events <- realtime.Event{Kind: realtime.Responding}
	s.events <- realtime.Event{Kind: realtime.Audio, PCM: []int16{5, 6}, Rate: 24000}
	s.events <- realtime.Event{Kind: realtime.Said, Text: "The whole answer."}
	s.events <- realtime.Event{Kind: realtime.Done}
	evs := g.waitPosted(t, evRunEnd)
	var audio, runEnds int
	var said []string
	for _, e := range evs {
		switch e.kind {
		case evStreamAudio:
			audio++
		case evRunEnd:
			runEnds++
		case evReplyText:
			said = append(said, e.text)
		}
	}
	if audio != 2 || runEnds != 1 || len(said) != 1 || said[0] != "The whole answer." {
		t.Fatalf("audio %d, ends %d, said %q: the canceled answer leaked", audio, runEnds, said)
	}
	// The answer's echo is dropped at the provider once it has played.
	g.r.ClearInput()
	waitUntilT(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.cleared == 1 })

	// While the device speaks, the provider gets silence in the microphone's place, for the echo's tail too.
	loud := func() int { s.mu.Lock(); defer s.mu.Unlock(); return s.loud }
	speech := make([]byte, 320)
	for i := range speech {
		speech[i] = 0x11
	}
	before := loud()
	g.r.Deafen(true, 0)
	_ = g.r.Audio(speech)
	g.r.Deafen(false, time.Hour)
	_ = g.r.Audio(speech)
	if loud() != before {
		t.Fatal("the microphone reached the provider while the device was speaking")
	}
	g.r.Deafen(true, 0)
	g.r.Deafen(false, 0)
	_ = g.r.Audio(speech)
	if loud() != before+160 {
		t.Fatalf("loud samples %d, want %d once the answer is over", loud()-before, 160)
	}
}

// fluidTurn is a conversation listening in a fluid realtime turn, its backend with no session behind it.
func fluidTurn(t *testing.T) *conversation {
	t.Helper()
	config.Use(filepath.Join(t.TempDir(), "state.json"))
	c := newConversation(&esphome.VoiceSatellite{})
	c.claim = c.leds.Claim(led.PriorityTurn)
	rt := newRealtime(func(event) {})
	rt.fluid = true
	c.be = rt
	t.Cleanup(func() {
		c.handle(event{kind: evCancel})
		c.claim.Release()
	})
	c.enter(phaseListening)
	return c
}

// The phases go round in one turn: they stop and it thinks, its answer plays, talking over it stops it
// (when barge-in is on), an answer with nothing to say leaves it listening, and silence after that ends it.
func TestFluidConversation(t *testing.T) {
	was := bargeIn
	bargeIn = true
	t.Cleanup(func() { bargeIn = was })
	c := fluidTurn(t)
	stepSaid := func(kind eventKind, text string, want phase) {
		t.Helper()
		c.handle(event{kind: kind, text: text, audio: make([]byte, 64)})
		if c.phase != want {
			t.Fatalf("after event %d: %s, want %s", kind, c.phase, want)
		}
	}
	step := func(kind eventKind, want phase) { t.Helper(); stepSaid(kind, "", want) }
	step(evUserSpeech, phaseListening)
	step(evUserDone, phaseThinking)
	// No thinking sound with the microphone open: the provider hears it as somebody talking.
	if c.thinkStop != nil {
		t.Fatal("thinking sound in a fluid conversation")
	}
	step(evStreamAudio, phaseReplying)
	// Speech as the answer starts is its own echo.
	step(evUserSpeech, phaseReplying)
	c.replyAt = time.Now().Add(-time.Second)
	// Speech over the answer waits for its words: the answer's own, heard back, leave it playing.
	step(evUserSpeech, phaseReplying)
	step(evUserDone, phaseReplying)
	step(evEcho, phaseReplying)
	// Somebody's stop it, and they are answered.
	step(evUserSpeech, phaseReplying)
	step(evUserDone, phaseReplying)
	stepSaid(evHeard, "wait, stop", phaseThinking)
	step(evRunEnd, phaseListening)
	// An echo heard while waiting on an answer goes back to listening.
	step(evUserSpeech, phaseListening)
	step(evUserDone, phaseThinking)
	step(evEcho, phaseListening)
	// Still talking at the limit is not cut off.
	step(evUserSpeech, phaseListening)
	step(evTimeout, phaseListening)
	step(evUserDone, phaseThinking)
	step(evRunEnd, phaseListening)
	step(evTimeout, phaseIdle)
}

// By default nothing heard while the device speaks stops the answer: it would be the answer itself. The
// microphone goes to the provider as silence from the answer's start until its echo has died away.
func TestFluidAnswerNotStoppedByItsEcho(t *testing.T) {
	c := fluidTurn(t)
	rt := c.be.(*rtBackend)
	c.handle(event{kind: evUserSpeech})
	c.handle(event{kind: evUserDone})
	c.handle(event{kind: evStreamAudio, audio: make([]byte, 64)})
	if c.phase != phaseReplying {
		t.Fatalf("phase %s, want replying", c.phase)
	}
	if !rt.deafened() {
		t.Fatal("the provider hears the microphone while the answer plays")
	}
	c.replyAt = time.Now().Add(-5 * time.Second)
	c.handle(event{kind: evUserSpeech})
	if c.phase != phaseReplying {
		t.Fatalf("speech during the answer moved it to %s", c.phase)
	}
	c.fluidListen(true)
	if !rt.deafened() {
		t.Fatal("the echo's tail reaches the provider")
	}
	rt.mu.Lock()
	rt.deafUntil = time.Time{}
	rt.mu.Unlock()
	if rt.deafened() {
		t.Fatal("still deaf after the answer and its tail")
	}
}

// Talking that never pauses, through every limit, is the room: a song, not a person.
func TestFluidEndsOnEndlessTalk(t *testing.T) {
	c := fluidTurn(t)
	c.handle(event{kind: evUserSpeech})
	for i := 1; i < talkingLimits; i++ {
		c.handle(event{kind: evTimeout})
		if c.phase != phaseListening {
			t.Fatalf("ended after %d limits", i)
		}
	}
	c.handle(event{kind: evTimeout})
	if c.phase != phaseIdle {
		t.Fatalf("still %s after %d limits of unbroken talk", c.phase, talkingLimits)
	}
}

// The device's own detector does not end a fluid turn.
func TestFluidDeviceDoesNotEnd(t *testing.T) {
	rt := newRealtime(func(event) {})
	rt.fluid = true
	if deviceEnds(rt, false) {
		t.Fatal("the device ends a fluid turn")
	}
	rt.fluid = false
	if !deviceEnds(rt, false) {
		t.Fatal("the device does not end a classic one")
	}
}

// Nothing begun answering what was heard (a cough, a beep, the room) is not waited on to the slot's limit:
// it listens on, and silence after that ends it.
func TestFluidNoAnswerListensOn(t *testing.T) {
	c := fluidTurn(t)
	c.handle(event{kind: evUserSpeech})
	c.handle(event{kind: evUserDone})
	if c.phase != phaseThinking {
		t.Fatalf("%s, want thinking", c.phase)
	}
	c.handle(event{kind: evTimeout})
	if c.phase != phaseListening {
		t.Fatalf("no answer begun: %s, want listening", c.phase)
	}
	c.handle(event{kind: evTimeout})
	if c.phase != phaseIdle {
		t.Fatalf("silence after: %s, want idle", c.phase)
	}
}

// An answer begun is waited on, past the short wait for one to begin.
func TestFluidAnswerBegunIsWaitedOn(t *testing.T) {
	c := fluidTurn(t)
	c.handle(event{kind: evUserSpeech})
	c.handle(event{kind: evUserDone})
	c.handle(event{kind: evResponding})
	if !c.answering || c.phase != phaseThinking {
		t.Fatalf("answering=%v phase=%s", c.answering, c.phase)
	}
}

// The model hanging up ends the conversation: at once when nothing is being said, after the reply when
// one is.
func TestFluidHangUp(t *testing.T) {
	c := fluidTurn(t)
	c.handle(event{kind: evHangUp})
	if c.phase != phaseIdle {
		t.Fatalf("hang up while listening: %s, want idle", c.phase)
	}

	c = fluidTurn(t)
	c.handle(event{kind: evUserSpeech})
	c.handle(event{kind: evUserDone})
	c.handle(event{kind: evStreamAudio, audio: make([]byte, 64)})
	if c.phase != phaseReplying {
		t.Fatalf("%s, want replying", c.phase)
	}
	c.handle(event{kind: evHangUp})
	if c.phase != phaseReplying || !c.closing {
		t.Fatalf("hang up mid-reply: phase=%s closing=%v, want it to finish the reply first", c.phase, c.closing)
	}
}
