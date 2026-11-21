package voice

import (
	"log/slog"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/feature/activity"
	"github.com/HuskerMinion/techo5/echod/internal/feature/wakeword"
)

// Fluid realtime voice (config.Realtime.Fluid): the conversation is one session with the microphone open
// from the wake word to the end. The provider hears when somebody stops (evUserDone) and answers by
// itself; after the answer the device just goes on listening, with no sound and no new turn, for the
// slot's follow-up time; and somebody talking over an answer (evUserSpeech) stops it there and then.
//
// The phases are the ones every turn has, gone round as often as the conversation lasts:
// listening -> thinking (they stopped) -> replying (audio arrived) -> listening (it played out, or was
// talked over), and idle when nothing more is said, a closing phrase was heard, or it was canceled.

var (
	// bargeIn is whether talking over an answer stops it even with the built-in echo canceller. Off: that
	// one takes only a few dB off the answer, so the provider gets silence while the device speaks and
	// nothing it hears then is a person. With WebRTC's canceller (echoSafe) the microphone stays open and
	// talking over an answer stops it whatever this says.
	bargeIn = false
	// echoTail is how long after an answer stops sounding the provider still gets silence: the room and the
	// speaker ring on a little, and the start of what follows would otherwise be the answer's own end.
	echoTail = 600 * time.Millisecond
	// bargeInAfter is how long an answer plays before talking over it stops it: what the provider hears
	// at an answer's very start is mostly the answer itself, before the echo canceller has caught up.
	bargeInAfter = 700 * time.Millisecond
	// talkingLimits is how many listening limits in a row somebody may go on talking through, unbroken,
	// before it is taken for the room (music, a television) rather than a person, and the conversation
	// ends: a session left listening to a song would run, and be billed, to its cap.
	talkingLimits = 2
	// answerWait is how long the provider has, after somebody stops, to begin an answer before what it
	// heard is taken for nothing meant for it (a cough, the room) and the device listens on: it does not
	// sit thinking to the slot's limit for an answer that is not coming.
	answerWait = 5 * time.Second
)

// fluid is whether the open turn is a fluid realtime conversation.
func (c *conversation) fluid() bool {
	rt, ok := c.be.(*rtBackend)
	return ok && rt.isFluid()
}

// fluidEvent takes the events a fluid conversation handles its own way, and reports whether it did.
func (c *conversation) fluidEvent(e event) bool {
	if c.phase == phaseIdle || !c.fluid() {
		return false
	}
	switch e.kind {
	case evUserSpeech:
		c.talking = true
		switch c.phase {
		case phaseListening:
			// Somebody is talking: the follow-up's short window becomes the time to say it in.
			c.arm(wakeword.MaxListen(c.slot))
		case phaseThinking:
			// They went on after a pause: the provider takes it all as the one turn.
			slog.Info("fluid: still talking", "slot", c.slot+1)
			c.fluidListen(false)
		case phaseReplying:
			if !bargeIn && !c.echoSafe() {
				return true
			}
			if since := time.Since(c.replyAt); since < bargeInAfter {
				slog.Info("fluid: speech at the start of the answer, taken for its echo", "after", since.Round(time.Millisecond))
				return true
			}
			// The canceller leaves enough of the answer for the provider to hear it as somebody talking: it
			// stopped its own answers, and answered their words. The answer goes on until what was heard is
			// known (evHeard stops it; evEcho, the answer itself, does not).
			if !c.bargePending {
				slog.Info("fluid: talking over the answer? waiting for what was said", "slot", c.slot+1, "after", time.Since(c.replyAt).Round(time.Millisecond))
			}
			c.bargePending = true
		}
		return true

	case evHeard:
		// Somebody really did talk over the answer: it stops now, and their words are answered. They have
		// already stopped (the transcript follows the end of speech), so it is thinking, not listening.
		if c.bargePending && c.phase == phaseReplying && e.text != "" {
			c.bargePending = false
			c.bargeIn(false)
			c.fluidThink()
		}
		return false // and heard the usual way

	case evEcho:
		// The provider heard the device's own answer: not somebody talking. The answer, if it is still
		// playing, goes on; a turn waiting on an answer to it goes back to listening.
		c.bargePending = false
		c.talking = false
		if c.phase == phaseThinking {
			c.fluidListen(true)
			c.followUps-- // nothing was answered: not a follow-up
		}
		return true

	case evResponding:
		// An answer is on its way (a call to Home Assistant can take a while): the slot's own limit holds.
		c.answering = true
		if c.phase == phaseThinking {
			c.arm(wakeword.MaxThink(c.slot))
		}
		return true

	case evHangUp:
		slog.Info("fluid: the assistant ended the conversation", "slot", c.slot+1, "phase", c.phase.String())
		if c.phase == phaseReplying {
			// Let it finish what it is saying; the end of the reply then ends the turn (followsReply).
			c.closing = true
			return true
		}
		c.clearPending()
		c.idle("the assistant hung up", activity.Answered)
		return true

	case evOpened:
		// The time to speak in counts from when the provider can hear it: the session has taken up to 8 s
		// to open, and a window counted from the wake word ran out on a request it had only just been sent.
		if c.phase == phaseListening && !c.talking {
			c.arm(wakeword.MaxListen(c.slot))
		}
		return true

	case evUserDone:
		c.talking = false
		c.talkLimits = 0
		if c.phase == phaseListening {
			c.fluidThink()
		}
		return true

	case evSpokeEnd:
		// The device's own detector only logs here: the provider decides.
		return true

	case evPlayed:
		if c.phase != phaseReplying {
			return false
		}
		// A closing phrase, an answer left on the screen or follow-ups turned off end it the usual way.
		if !c.followsReply(c.slot) {
			return false
		}
		c.reported(e.at)
		c.fluidListen(true)
		return true

	case evRunEnd:
		switch c.phase {
		case phaseListening:
			// An answer canceled, or one that only acted: nothing to end on.
			return true
		case phaseThinking:
			// An answer with nothing to say out loud: listen on.
			c.fluidListen(true)
			return true
		}
		return false

	case evTimeout:
		if c.phase == phaseThinking && !c.answering {
			slog.Info("fluid: no answer begun; listening on", "slot", c.slot+1, "after", answerWait)
			c.fluidListen(true)
			return true
		}
		if c.phase == phaseListening && c.talking {
			if c.talkLimits++; c.talkLimits >= talkingLimits {
				c.clearPending()
				slog.Info("fluid: talking without a pause for too long; taken for the room, not a person", "slot", c.slot+1)
				c.idle("background sound", activity.NoSpeech)
				return true
			}
			// Still talking at the limit: they are not cut off; the provider says when they stop.
			c.arm(wakeword.MaxListen(c.slot))
			return true
		}
		if c.phase == phaseListening {
			c.clearPending()
			slog.Info("fluid: nothing more said", "slot", c.slot+1)
			c.idle("nothing said", activity.NoSpeech)
			return true
		}
		return false
	}
	return false
}

// fluidPhase follows a fluid conversation into phase p: while the device speaks an answer the provider
// hears silence, not the answer coming back through the microphone.
func (c *conversation) fluidPhase(p phase) {
	rt, ok := c.be.(*rtBackend)
	if !ok || !rt.isFluid() {
		return
	}
	rt.Deafen(p == phaseReplying && !c.echoSafe(), echoTail)
}

// echoSafe is whether the echo canceller running takes enough of an answer off the microphone for it to
// stay open while the device speaks: WebRTC's does; the built-in filter does not.
func (c *conversation) echoSafe() bool {
	return c.source != nil && c.source.CancelEngine() == "webrtc"
}

// fluidThink is think without closing the microphone, and without the thinking sound: with the microphone
// open the provider hears the pulse as somebody talking, which kept a turn alive with nobody there. It waits
// answerWait for an answer to begin, and the slot's limit once one has.
func (c *conversation) fluidThink() {
	c.bargePending = false
	c.enter(phaseThinking)
	c.answering = false
	c.arm(answerWait)
	c.showPhase(wakeword.ThinkingEffect(c.slot))
}

// fluidListen goes back to listening in the same turn, the microphone still open. After an answer it
// listens for the slot's follow-up time; otherwise for as long as a request may take.
func (c *conversation) fluidListen(afterReply bool) {
	c.bargePending = false
	c.enter(phaseListening)
	c.reply = reply{}
	c.player.Sounding(false)
	c.restyle()
	if afterReply {
		// What the microphone heard of the answer is still at the provider, faint but there: the next
		// sound would have it taken as said, and answered. Unless somebody is already talking.
		if rt, ok := c.be.(*rtBackend); ok && !c.talking {
			rt.ClearInput()
		}
		c.followUp = true
		c.followUps++
		window := wakeword.FollowUp(c.slot)
		if window <= 0 {
			window = 8 * time.Second
		}
		slog.Info("fluid: listening on", "slot", c.slot+1, "for", window)
		c.arm(window)
		return
	}
	c.arm(wakeword.MaxListen(c.slot))
}

// bargeIn stops the answer being spoken because somebody talked over it. listen: and listens to them,
// what is still to come of the answer dropped. Without, the provider has already heard them out, and the
// answer coming next is the one to them: only the sound stops (the provider stopped its answer itself).
func (c *conversation) bargeIn(listen bool) {
	slog.Info("fluid: talked over the answer; stopping it", "slot", c.slot+1, "after", time.Since(c.replyAt).Round(time.Millisecond))
	c.sound.Silence()
	if !listen {
		return
	}
	if rt, ok := c.be.(*rtBackend); ok {
		rt.CancelReply()
	}
	c.fluidListen(false)
}
