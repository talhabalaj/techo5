package voice

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/feature/activity"
	"github.com/HuskerMinion/techo5/echod/internal/feature/media"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/speaker"
	"github.com/HuskerMinion/techo5/echod/internal/lib/hass"
	"github.com/HuskerMinion/techo5/echod/internal/lib/llm"
	"github.com/HuskerMinion/techo5/echod/internal/lib/mcp"
	"github.com/HuskerMinion/techo5/echod/internal/lib/realtime"
	"github.com/HuskerMinion/techo5/echod/internal/lib/safe"
)

// Realtime voice: a slot chosen for it (config.WakeWord.Realtime) is answered by a speech-to-speech model
// at OpenAI, xAI or Google (lib/realtime), the voice going up as it is heard and the answer coming back
// as speech while it is made. It is a backend like the others, so everything that stops or holds a turn
// (the microphones taken, a call, a ring, the stop word, another wake) stops it, and its speech plays
// through the reply, under the same claim on the speaker, so whatever outranks a reply cuts it off.
//
// Every turn has a session of its own, opened at its start and closed at its end: nothing a turn read is
// in the next one's session, and the next turn's lockout starts clean because its session does.
//
// The model may call the device's own tools and, with a token for it, Home Assistant's (its MCP server),
// every call under the same lockout as the assistant's own (feature/assistant's TurnGate): once a turn
// has read outside words, nothing that changes anything runs in it. A Home Assistant tool changes
// something unless it is known to only look things up, and brings outside words in unless it is one of
// Home Assistant's own intents that do not (bringsOutsideWords).
//
// Every session is held to a turn's length (realtimeTurn) and the day's minutes (config.Realtime), which
// the provider bills by.

// ToolGate is one turn's lockout, as feature/assistant makes it (SetRealtime).
type ToolGate interface {
	Tools() []llm.Tool
	Run(call llm.ToolCall) string
	Allow(readOnly bool) (ok bool, refused string)
	Saw(outside bool)
	EndRound()
}

var (
	newGate      func() ToolGate
	instructions = func() string { return "You are a voice assistant on a smart speaker. Answer briefly." }
)

// SetRealtime is feature/assistant handing realtime voice its lockout and its instructions, as SetThink
// hands the direct pipeline its thinking: it imports this package, so this one cannot import it.
func SetRealtime(gate func() ToolGate, instr func() string) {
	newGate, instructions = gate, instr
}

// hangUpTool is the function a fluid session's model calls to end the conversation, like hanging up a call:
// the microphone is open throughout, so it, not a silence timer alone, decides when nobody is talking to it.
const (
	hangUpTool         = "end_conversation"
	hangUpDescription  = "End this voice conversation and stop listening, like hanging up a call. Call it when the person is done, or when what you hear later is not meant for you; never on the first request."
	hangUpInstructions = "\n\nThis is an open conversation, like a phone call: the microphone stays on between turns, so you also hear the room. " +
		"Somebody said your wake word to start it, so the first thing you hear is meant for you: act on it. " +
		"If you only caught part of a request, act on what is clear, or ask in a few words what they want; do not hang up on it. " +
		"Later in the conversation, if what you hear is plainly not addressed to you (music or a TV, people talking to each other, noise), do not reply to it: call end_conversation. " +
		"Also call it when the person is finished (thanks, goodbye, that's all, nothing more to ask). " +
		"After calling end_conversation say nothing. Never ask whether they need anything else."
)

const (
	// realtimeTurn is the longest one turn's session may run, whatever happens in it.
	realtimeTurn = 5 * time.Minute
	// realtimeConversation is the same for a fluid session, which is a whole conversation, not one turn.
	realtimeConversation = 20 * time.Minute
	// fluidSilence and fluidThreshold are the provider's speech detection in a fluid session: how long a
	// pause ends a turn, and how loud speech has to be, from 0 to 1.
	// A pause of half a second cut people off mid-sentence ("Can you clean the?", "Is the volume for the").
	fluidSilence   = 1000 * time.Millisecond
	fluidThreshold = 0.5 // low enough for a request said across the room; the answer itself is not sent (Deafen)
	// realtimePreroll is the most speech kept while the session opens: what is said meanwhile is sent once
	// it is open.
	realtimePreroll = 16000 * 15
	// prerollPiece is how much of what was kept goes in one message: 100 ms.
	prerollPiece = 1600
	// mcpWithin is how long Home Assistant has to answer a tool call.
	mcpWithin = 15 * time.Second

	// What a Home Assistant tool may bring to the provider: its description, its parameters (as JSON),
	// and what a call answers; past these a description and an answer are cut, a tool is left out.
	maxToolDescription = 1 << 10
	maxToolSchema      = 4 << 10
	maxToolResult      = 32 << 10

	// Home Assistant's tool list is kept, so a turn does not wait on it: asked again in the background
	// once it is haStale, and waited for only on the first turn, haFirst at most.
	haStale = 2 * time.Minute
)

// haFirst is how long the first turn waits for Home Assistant's tools; a variable for the tests.
var haFirst = 3 * time.Second

// readOnlyTools are Home Assistant's tools known to only look things up.
var readOnlyTools = map[string]bool{"GetLiveContext": true, "GetDateTime": true}

// outsideWords is part of a tool's name that says it brings outside words into a turn, whatever else is
// true of it.
var outsideWords = []string{"calendar", "todo", "search", "web", "news", "feed", "mail", "message", "weather"}

type rtBackend struct {
	post func(event)

	// dial opens a session; mcpFor is Home Assistant's tools, or nil; both replaced in tests.
	dial   func(ctx context.Context, c realtime.Config) (rtSession, error)
	mcpFor func(token string) mcpClient
	now    func() time.Time

	// ha is Home Assistant's tools as last listed, for the token they were listed with.
	haMu      sync.Mutex
	haList    []mcp.Tool
	haToken   string
	haAt      time.Time
	haBusy    bool
	haUpdated chan struct{} // closed when a listing under way is done

	mu      sync.Mutex
	turn    *rtTurn // the open turn, or none
	gen     int     // which turn's events are wanted
	preroll []int16
	ended   bool // the speaker finished before the session was open
	fluid   bool // the open conversation is fluid (config.Realtime.Fluid), set as it opens
	// deaf is the device speaking an answer in a fluid conversation: the provider gets silence instead of
	// the microphone, which would otherwise carry the answer back to it (the echo canceller takes off only
	// a few dB), to be heard as somebody talking and answered. deafUntil keeps it so for the echo's tail.
	deaf      bool
	deafUntil time.Time

	// counting is the turns' minutes being counted (closeLocked), off the conversation's goroutine.
	counting sync.WaitGroup
}

// rtTurn is one turn's session and what goes with it, for as long as it is open.
//
// What goes to the session is sent under send, never under the backend's mu: a write can wait on the
// network, and Stop, which the conversation calls on its own goroutine, needs only mu, and closes the
// session, which ends any write waiting.
type rtTurn struct {
	gen  int
	send sync.Mutex
	sess rtSession
	at   time.Time // when the session opened, for the day's count
	// gate is the lockout for what the person last said: a fluid conversation is one session of many
	// things said, and something new said is asking again, so it starts a new one (realtime.Heard).
	// Only the session's reader goroutine reads or swaps it.
	gate   ToolGate
	tools  map[string]mcp.Tool
	token  string // Home Assistant's, for its tools' calls
	cap    *time.Timer
	saying strings.Builder
	spoke  bool // audio of the answer has gone to the reply
	// dropping is an answer canceled (CancelReply) whose audio may still be on its way: it is dropped,
	// and its end is not an answer, until the next answer begins.
	dropping bool
	// hungUp is the model having ended the conversation: nothing more is asked of it after that call.
	hungUp bool
	// said is what the model said lately, for its echo to be known when it comes back (echoOf).
	said []saidAt
	// created is an answer begun since the provider last heard somebody stop; dropNext is an echo heard
	// before the answer to it began, so that answer is dropped when it does.
	created  bool
	dropNext bool
	// playUntil is about when the answer's audio stops sounding (its length, counted from when it came),
	// and speechAt when the provider last heard speech start: only speech begun while an answer played,
	// or just after, can be its echo (echoAfter).
	playUntil time.Time
	speechAt  time.Time
}

type rtSession interface {
	Audio([]int16) error
	EndOfSpeech() error
	ToolResult(callID, name, output string) error
	Continue() error
	Cancel() error
	ClearInput() error
	Events() <-chan realtime.Event
	Close() error
}

type mcpClient interface {
	Start(ctx context.Context) error
	Tools(ctx context.Context) ([]mcp.Tool, error)
	Call(ctx context.Context, name string, args map[string]any) (string, bool, error)
}

func newRealtime(post func(event)) *rtBackend {
	return &rtBackend{
		post: post,
		dial: func(ctx context.Context, c realtime.Config) (rtSession, error) { return realtime.Dial(ctx, c) },
		mcpFor: func(token string) mcpClient {
			addr := hass.Get().Address()
			if token == "" || addr == "" {
				return nil
			}
			return mcp.New(addr+"/api/mcp", token)
		},
		now: time.Now,
	}
}

func (r *rtBackend) Name() string { return "realtime" }

// Ready is whether realtime voice is set up, and has minutes left today.
func (r *rtBackend) Ready() bool {
	rc := config.Get().Realtime
	return rc.Ready() && rc.SecondsLeft(r.now()) > 0
}

// Start opens a turn: a session of its own, opened meanwhile, with what is said until it is open kept to
// send then.
func (r *rtBackend) Start(string) error { return r.startFrom(-1) }

// generation is the turn now, for startFrom.
func (r *rtBackend) generation() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gen
}

// startFrom is Start for a turn opened at generation gen (any, for less than none): the conversation
// queues the start while it stops a turn at once (Stop), and a turn stopped before its start ran opens
// nothing, where it would hold a session open, its minutes counted, until the turn's time ran out.
func (r *rtBackend) startFrom(gen int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if gen >= 0 && gen != r.gen {
		slog.Debug("realtime: a start for a turn already over, not opened")
		return nil
	}
	r.closeLocked()
	r.gen++
	r.preroll, r.ended = r.preroll[:0], false
	r.fluid = config.Get().Realtime.Fluid()
	opening := r.gen
	safe.Go("realtime open", func() { r.open(opening) })
	return nil
}

// resume keeps the session the last turn opened, for a follow-up that carries the conversation (#487): its
// context, tools and lockout stay, and the day's minutes go on counting from when it opened. gen is the
// turn's generation when the conversation queued the resume; a Stop since (a cancel, another wake, the cap
// or a failure) has moved it on, and then this opens nothing, as a stale startFrom does, rather than dial a
// session with no turn behind it. It opens a fresh one only where the turn still stands but its session is
// gone - a branch the cap and failure paths, which end the turn, leave all but unreachable.
func (r *rtBackend) resume(gen int) error {
	r.mu.Lock()
	if gen != r.gen {
		r.mu.Unlock()
		slog.Debug("realtime: a resume for a turn already over, not opened")
		return nil
	}
	if r.turn != nil {
		r.mu.Unlock()
		slog.Info("realtime: keeping the session open for the follow-up")
		return nil
	}
	r.mu.Unlock()
	return r.startFrom(gen)
}

// open dials turn gen's session, gathering its tools first, and holds it to the turn's time.
func (r *rtBackend) open(gen int) {
	rc := config.Get().Realtime
	ctx := context.Background()
	var gate ToolGate
	if newGate != nil {
		gate = newGate()
	}
	t := &rtTurn{gen: gen, gate: gate, tools: map[string]mcp.Tool{}, token: rc.MCPToken}

	var fns []realtime.Function
	seen := map[string]bool{}
	if gate != nil {
		for _, d := range gate.Tools() {
			seen[d.Name] = true
			fns = append(fns, realtime.Function{Name: d.Name, Description: d.Description, Parameters: d.Parameters})
		}
	}
	for _, ht := range r.haTools(rc.MCPToken) {
		// A name the device's own tools or another of Home Assistant's has is left out: two of a
		// name could not be told apart, and a provider refuses a session with both.
		if seen[ht.Name] {
			slog.Info("realtime: a Home Assistant tool left out: its name is taken", "name", ht.Name)
			continue
		}
		if b, _ := json.Marshal(ht.InputSchema); len(b) > maxToolSchema {
			slog.Info("realtime: a Home Assistant tool left out: its parameters are too long", "name", ht.Name)
			continue
		}
		seen[ht.Name] = true
		t.tools[ht.Name] = ht
		fns = append(fns, realtime.Function{Name: ht.Name, Description: clipText(ht.Description, maxToolDescription),
			Parameters: ht.InputSchema})
	}

	r.mu.Lock()
	fluid := r.fluid
	r.mu.Unlock()
	cfg := realtime.Config{
		Provider: rc.Provider, Key: rc.Key, Endpoint: rc.Endpoint, Model: rc.Model, Voice: rc.Voice,
		Instructions: instructions(), Functions: fns,
	}
	if fluid {
		cfg.ServerTurns, cfg.Silence, cfg.Threshold = true, fluidSilence, fluidThreshold
		// The model decides when the call is over, as a person on the phone would.
		cfg.Functions = append(cfg.Functions, realtime.Function{Name: hangUpTool, Description: hangUpDescription,
			Parameters: map[string]any{"type": "object", "properties": map[string]any{}}})
		cfg.Instructions += hangUpInstructions
	}
	sess, err := r.dial(ctx, cfg)
	r.mu.Lock()
	if r.gen != gen {
		r.mu.Unlock()
		if sess != nil {
			_ = sess.Close()
		}
		return
	}
	if err != nil {
		r.mu.Unlock()
		slog.Warn("realtime: the session could not be opened", "provider", rc.Provider, "err", err)
		r.post(event{kind: evError, code: "realtime-failed", msg: err.Error()})
		return
	}
	t.sess, t.at = sess, r.now()
	most := realtimeTurn
	if fluid {
		most = realtimeConversation
	}
	limit := min(most, time.Duration(rc.SecondsLeft(t.at))*time.Second)
	t.cap = time.AfterFunc(limit, func() {
		r.mu.Lock()
		stale := r.gen != gen
		r.mu.Unlock()
		if stale {
			return
		}
		slog.Warn("realtime: the turn ran past its time, or the day's minutes", "limit", limit.Round(time.Second))
		_ = r.Stop()
		r.post(event{kind: evError, code: "realtime-limit", msg: "realtime voice reached its time limit"})
	})
	// What was said while it opened goes first, and the end of speech after it, before anything sent from
	// now on: the turn is published with its send lock held, so a frame arriving meanwhile waits behind
	// them, and the lock that Stop needs is let go before anything is written.
	pre, ended := r.preroll, r.ended
	r.preroll, r.ended = nil, false
	t.send.Lock()
	r.turn = t
	r.mu.Unlock()
	// In pieces the size of the microphone's own, as if it were coming in now: the provider's detector
	// heard nothing of 8 s sent as one message.
	for i := 0; i < len(pre); i += prerollPiece {
		_ = sess.Audio(pre[i:min(i+prerollPiece, len(pre))])
	}
	if ended && !fluid {
		err := sess.EndOfSpeech()
		slog.Info("realtime: end of speech sent as it opened", "err", err)
	}
	t.send.Unlock()
	slog.Info("realtime: session open", "provider", rc.Provider, "functions", len(fns), "fluid", fluid,
		"kept_s", float64(len(pre))/16000)
	if fluid {
		r.postFor(t, event{kind: evOpened})
	}
	safe.Go("realtime events", func() { r.pump(t) })
}

// sending is the open turn, to send to under its send lock, or nil, the frame kept, while none is open.
func (r *rtBackend) sending(keep func()) *rtTurn {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turn == nil {
		keep()
		return nil
	}
	return r.turn
}

// Audio sends a frame of the microphone, or keeps it while the session opens.
func (r *rtBackend) Audio(frame []byte) error {
	pcm := make([]int16, len(frame)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(frame[2*i:]))
	}
	t := r.sending(func() {
		if len(r.preroll)+len(pcm) <= realtimePreroll {
			r.preroll = append(r.preroll, pcm...)
		}
	})
	if t == nil {
		return nil
	}
	if r.deafened() {
		clear(pcm)
	}
	t.send.Lock()
	defer t.send.Unlock()
	return t.sess.Audio(pcm)
}

// Deafen stops (on) or restarts the microphone going to the provider, sending silence in its place; on
// restarting it stays silent for tail more, the room still ringing with the answer's end.
func (r *rtBackend) Deafen(on bool, tail time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if on == r.deaf {
		return
	}
	r.deaf = on
	r.deafUntil = time.Time{}
	if !on {
		r.deafUntil = r.now().Add(tail)
	}
	slog.Info("realtime: microphone to the provider", "deaf", on)
}

// deafened is whether the microphone goes to the provider as silence now.
func (r *rtBackend) deafened() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deaf || r.now().Before(r.deafUntil)
}

// End says the speaker has finished: the answer is asked for.
func (r *rtBackend) End() error {
	// A fluid session's provider hears that for itself, and answers without being asked.
	if r.isFluid() {
		return nil
	}
	t := r.sending(func() { r.ended = true })
	if t == nil {
		return nil
	}
	t.send.Lock()
	defer t.send.Unlock()
	err := t.sess.EndOfSpeech()
	slog.Info("realtime: end of speech sent", "err", err)
	return err
}

// isFluid is whether the open conversation is fluid.
func (r *rtBackend) isFluid() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fluid
}

// CancelReply stops the answer being made, somebody having talked over it: what is still to come of it is
// dropped, and the provider is told, off the conversation's goroutine since a write can wait.
func (r *rtBackend) CancelReply() {
	r.mu.Lock()
	t := r.turn
	if t == nil {
		r.mu.Unlock()
		return
	}
	t.dropping = true
	t.said = keepSpoken(t.said, t.saying.String(), r.now())
	t.saying.Reset()
	t.spoke = false
	r.mu.Unlock()
	safe.Go("realtime cancel", func() {
		t.send.Lock()
		err := t.sess.Cancel()
		t.send.Unlock()
		slog.Info("realtime: answer canceled", "err", err)
	})
}

// ClearInput drops what the provider has of the microphone and has not taken as speech: an answer's own
// echo, once it has played. Off the conversation's goroutine, as CancelReply.
func (r *rtBackend) ClearInput() {
	r.mu.Lock()
	t := r.turn
	r.mu.Unlock()
	if t == nil {
		return
	}
	safe.Go("realtime clear", func() {
		t.send.Lock()
		err := t.sess.ClearInput()
		t.send.Unlock()
		slog.Info("realtime: input cleared after the answer", "err", err)
	})
}

// Stop ends the turn's session at once, and what it was saying with it. Safe from any goroutine.
func (r *rtBackend) Stop() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gen++
	r.closeLocked()
	return nil
}

// closeLocked closes the turn's session and counts its minutes, with r.mu held.
func (r *rtBackend) closeLocked() {
	t := r.turn
	r.turn = nil
	if t == nil {
		return
	}
	if t.cap != nil {
		t.cap.Stop()
	}
	_ = t.sess.Close()
	now := r.now()
	secs := int(now.Sub(t.at).Round(time.Second) / time.Second)
	// Written on a goroutine of its own: the file is written and synced, and this runs on the
	// conversation's goroutine. Each count adds to the day's as it stands, whichever is written first.
	r.counting.Add(1)
	safe.Go("realtime minutes", func() {
		defer r.counting.Done()
		if err := config.Set().Realtime().Used(max(secs, 1), now); err != nil {
			slog.Warn("realtime: the day's minutes could not be counted", "err", err)
		}
	})
	slog.Info("realtime: session closed", "seconds", secs)
}

// current is whether t is still the open turn.
func (r *rtBackend) current(t *rtTurn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.turn == t && r.gen == t.gen
}

// pump turns the turn's session's events into the conversation's, until it closes.
func (r *rtBackend) pump(t *rtTurn) {
	for e := range t.sess.Events() {
		if !r.current(t) {
			return
		}
		switch e.Kind {
		case realtime.SpeechStarted:
			r.mu.Lock()
			t.dropNext = false // something new said: its answer is its own
			t.speechAt = r.now()
			r.mu.Unlock()
			r.postFor(t, event{kind: evUserSpeech})
			continue
		case realtime.SpeechStopped:
			r.mu.Lock()
			t.created = false
			r.mu.Unlock()
			r.postFor(t, event{kind: evUserDone})
			continue
		case realtime.Responding:
			r.mu.Lock()
			t.created = true
			drop := t.dropNext
			t.dropNext = false
			t.dropping = drop
			r.mu.Unlock()
			if drop {
				// The answer to the device's own words heard back: not given.
				t.send.Lock()
				err := t.sess.Cancel()
				t.send.Unlock()
				slog.Info("realtime: the answer to its own echo canceled", "err", err)
				continue
			}
			r.postFor(t, event{kind: evResponding})
			continue
		case realtime.Audio, realtime.Saying, realtime.Said, realtime.Done, realtime.Interrupt, realtime.Call, realtime.Calls:
			r.mu.Lock()
			dropping := t.dropping
			r.mu.Unlock()
			if dropping {
				if e.Kind == realtime.Call {
					// Not run: an echo's answer must not act (it hung up once, on "All the lights are off.").
					// Answered all the same, so the model is not left waiting on it.
					slog.Info("realtime: a call in a dropped answer not run", "name", e.Name)
					t.send.Lock()
					_ = t.sess.ToolResult(e.CallID, e.Name, "not done: what was heard was your own answer coming back through the speaker, not the person")
					t.send.Unlock()
				}
				continue
			}
		}
		switch e.Kind {
		case realtime.Heard:
			slog.Info("realtime: heard", "text", activity.Said(e.Text))
			r.mu.Lock()
			duringAnswer := !t.speechAt.IsZero() && !t.speechAt.After(t.playUntil.Add(echoAfter))
			echo := duringAnswer && echoOf(e.Text, t.said, r.now())
			cancelNow := echo && t.created
			if echo {
				// Its answer, under way or still to come, is dropped: as Responding does.
				t.dropping = true
				t.dropNext = !t.created
			}
			r.mu.Unlock()
			if echo {
				slog.Info("realtime: that was its own answer coming back; not taken as said")
				if cancelNow {
					t.send.Lock()
					err := t.sess.Cancel()
					t.send.Unlock()
					slog.Info("realtime: the answer to its own echo canceled", "err", err)
				}
				r.postFor(t, event{kind: evEcho})
				continue
			}
			// The person has said something new: that is them asking again, which a lockout tells the model
			// to have them do. Without this a fluid conversation that read the web once refused every
			// change for the rest of it ("play music" after a search: refused, and refused again).
			if t.gate != nil && newGate != nil && strings.TrimSpace(e.Text) != "" {
				t.gate = newGate()
			}
			r.postFor(t, event{kind: evHeard, text: strings.TrimSpace(e.Text)})
		case realtime.Saying:
			r.mu.Lock()
			t.saying.WriteString(e.Text)
			r.mu.Unlock()
		case realtime.Said:
			r.mu.Lock()
			t.saying.Reset()
			t.saying.WriteString(e.Text)
			r.mu.Unlock()
		case realtime.Audio:
			pcm := media.ToVoiceRate(e.PCM, e.Rate)
			out := make([]byte, 2*len(pcm))
			for i, s := range pcm {
				binary.LittleEndian.PutUint16(out[2*i:], uint16(s))
			}
			r.mu.Lock()
			t.spoke = true
			if now := r.now(); t.playUntil.Before(now) {
				t.playUntil = now
			}
			t.playUntil = t.playUntil.Add(time.Duration(len(pcm)) * time.Second / time.Duration(speaker.VoiceRate))
			r.mu.Unlock()
			r.postFor(t, event{kind: evStreamAudio, audio: out})
		case realtime.Call:
			out := r.call(t, e.Name, e.Args)
			t.send.Lock()
			_ = t.sess.ToolResult(e.CallID, e.Name, out)
			t.send.Unlock()
		case realtime.Calls:
			// Every call of the response is answered (each was, as it came): one request to go on. Not after
			// hanging up: asked to go on, the model says something anyway ("Silence.").
			r.mu.Lock()
			hungUp := t.hungUp
			r.mu.Unlock()
			if hungUp {
				continue
			}
			t.send.Lock()
			_ = t.sess.Continue()
			t.send.Unlock()
		case realtime.Empty:
			// Nothing was heard: the turn ends as any turn that heard nothing does.
			r.postFor(t, event{kind: evHeard, text: ""})
			r.postFor(t, event{kind: evRunEnd})
		case realtime.Done, realtime.Interrupt:
			r.finish(t)
		case realtime.Failed:
			slog.Warn("realtime: the session failed", "err", e.Err)
			if !r.current(t) {
				return
			}
			_ = r.Stop()
			r.post(event{kind: evError, code: "realtime-failed", msg: errorText(e.Err)})
			return
		}
	}
}

// finish is an answer done: its words, and its end. The conversation ends the turn, and the session with
// it.
func (r *rtBackend) finish(t *rtTurn) {
	r.mu.Lock()
	said := strings.TrimSpace(t.saying.String())
	t.said = keepSpoken(t.said, said, r.now())
	t.saying.Reset()
	spoke := t.spoke
	t.spoke = false
	r.mu.Unlock()

	// No listening after it, even for a question: the next turn is a session of its own, which would not
	// know what the question was.
	if said != "" {
		slog.Info("realtime: replying", "text", activity.Said(said))
		r.postFor(t, event{kind: evReplyText, text: said, spoken: spoke})
	}
	if spoke {
		r.postFor(t, event{kind: evStreamEnd})
	}
	r.postFor(t, event{kind: evRunEnd})
}

// postFor posts a turn's event, unless another turn has taken its place. The lock is not held across the
// post, which can wait for room: the conversation, which empties the queue, also stops turns.
func (r *rtBackend) postFor(t *rtTurn, e event) {
	if r.current(t) {
		r.post(e)
	}
}

// haTools is Home Assistant's tools for a token: as last listed, asking again in the background once that
// is haStale; listed now, haFirst at most, the first time.
func (r *rtBackend) haTools(token string) []mcp.Tool {
	if token == "" || r.mcpFor(token) == nil {
		return nil
	}
	r.haMu.Lock()
	have := r.haToken == token && !r.haAt.IsZero()
	list, stale := r.haList, r.now().Sub(r.haAt) > haStale
	wait := r.refreshHA(token, !have || stale)
	r.haMu.Unlock()
	if have {
		return list
	}
	select {
	case <-wait:
	case <-time.After(haFirst):
		slog.Info("realtime: Home Assistant's tools not listed in time; this turn has the device's own")
	}
	r.haMu.Lock()
	defer r.haMu.Unlock()
	if r.haToken == token {
		return r.haList
	}
	return nil
}

// refreshHA lists Home Assistant's tools in the background, when asked and none is under way; with
// r.haMu held. It answers what closes when the listing under way is done.
func (r *rtBackend) refreshHA(token string, ask bool) <-chan struct{} {
	if r.haBusy || !ask {
		if r.haUpdated == nil {
			done := make(chan struct{})
			close(done)
			return done
		}
		return r.haUpdated
	}
	r.haBusy = true
	done := make(chan struct{})
	r.haUpdated = done
	safe.Go("realtime home assistant tools", func() {
		defer close(done)
		c := r.mcpFor(token)
		if c == nil {
			// Home Assistant's address went meanwhile: no tools, and asked again next time.
			r.haMu.Lock()
			r.haBusy = false
			r.haMu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), mcpWithin)
		defer cancel()
		var ts []mcp.Tool
		err := c.Start(ctx)
		if err == nil {
			ts, err = c.Tools(ctx)
		}
		r.haMu.Lock()
		defer r.haMu.Unlock()
		r.haBusy = false
		if err != nil {
			slog.Warn("realtime: Home Assistant's tools could not be listed", "err", err)
			return
		}
		r.haList, r.haToken, r.haAt = ts, token, r.now()
	})
	return done
}

// call runs a function the model called, under the turn's lockout: the device's own through the gate,
// Home Assistant's through its MCP server once the gate allows it.
func (r *rtBackend) call(t *rtTurn, name, args string) string {
	if t.gate == nil {
		return "error: no tools are available"
	}
	defer t.gate.EndRound() // the model asks for one call at a time: each is a round

	if name == hangUpTool {
		slog.Info("realtime: tool", "name", name)
		r.mu.Lock()
		t.hungUp = true
		r.mu.Unlock()
		r.postFor(t, event{kind: evHangUp})
		return "ok: the conversation is ending. Say nothing more."
	}
	ht, fromHA := t.tools[name]
	if !fromHA {
		var tc llm.ToolCall
		tc.Function.Name, tc.Function.Arguments = name, args
		out := t.gate.Run(tc)
		slog.Info("realtime: tool", "name", name, "args", args, "result", out)
		return out
	}
	readOnly := ht.ReadOnly() || readOnlyTools[haBase(name)]
	if ok, refused := t.gate.Allow(readOnly); !ok {
		slog.Warn("realtime: a Home Assistant tool refused after reading outside words", "name", name)
		return refused
	}
	var a map[string]any
	if strings.TrimSpace(args) != "" {
		if err := json.Unmarshal([]byte(args), &a); err != nil {
			return "error: the arguments were not JSON"
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), mcpWithin)
	defer cancel()
	c := r.mcpFor(t.token)
	if c == nil {
		return "error: Home Assistant is not reachable"
	}
	if err := c.Start(ctx); err != nil {
		return "error: " + err.Error()
	}
	out, failed, err := c.Call(ctx, name, a)
	t.gate.Saw(bringsOutsideWords(name))
	// The answer can be the whole house, named: its length is logged, not the answer.
	slog.Info("realtime: Home Assistant tool", "name", name, "args", args, "result_bytes", len(out), "failed", failed)
	if err != nil {
		return "error: " + err.Error()
	}
	out = clipText(out, maxToolResult)
	if failed {
		return "error: " + out
	}
	return out
}

// bringsOutsideWords is whether a Home Assistant tool can bring outside words into a turn: any that is not
// one of Home Assistant's own intents (Hass..., which act on the house and say what they did), or that
// looks up what the house knows (the date, the house's own state), is taken to; and any whose name says
// it reads something from outside is, whatever it is.
func bringsOutsideWords(name string) bool {
	n := strings.ToLower(name)
	for _, w := range outsideWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	base := haBase(name)
	if readOnlyTools[base] {
		return false
	}
	return !strings.HasPrefix(base, "Hass")
}

// haBase is a Home Assistant tool's own name: since 2026.x its MCP server names a tool after the API that
// offers it, "intent__HassTurnOn" or "homeassistant__GetLiveContext", and the part after the last "__" is
// the name the rules above know.
func haBase(name string) string {
	if i := strings.LastIndex(name, "__"); i >= 0 {
		return name[i+2:]
	}
	return name
}

// clipText is s cut to at most n bytes, at a character's start.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func errorText(err error) string {
	if err == nil {
		return "the session ended"
	}
	return err.Error()
}
