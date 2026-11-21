// Package pryon runs Amazon's own "Alexa" wake word engine, the one the Echo Dot 2nd gen shipped with, in a helper
// process (tools/pryon/techo5-pryon.c).
//
// The engine (libpryon.so) and its ALEXA model stay where Amazon put them, in the Dot's Fire OS system partition,
// which TECHO5 leaves untouched. They are bionic code, so the helper runs chrooted into a read-only mount of that
// partition, with /dev, /proc and /sys bound in and a small tmpfs as /data. Nothing is written to the partition and
// nothing of Amazon's is copied into the image: on a device without the partition, the word is simply not offered.
package pryon

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// Helper is the helper's name on PATH or next to the daemon.
	Helper = "techo5-pryon"

	// ID and Phrase are how the word is offered to Home Assistant.
	ID     = "alexa_amazon"
	Phrase = "Alexa (Amazon)"

	// Keyword is the model's name for it. The stock model also spots STOP, which is not used here.
	Keyword = "ALEXA"

	// Manifest is the stock model, inside the Fire OS partition.
	Manifest = "/system/local/models/keyword/en-US/ALEXA/pryon.manifest"
)

// Client properties the stock model lowers its threshold for (kw.cfg.json): 0.923 normally, 0.864 while audio
// plays and 0.834 while an alarm rings.
const (
	AudioPlayerState = "AudioPlayerState"
	AlarmState       = "AlarmState"
)

// Event is what the engine reported: an accepted word, or a near miss.
type Event struct {
	Accept     bool
	Keyword    string
	Score      float64 // the classifier's, against Amazon's own threshold
	Begin, End uint64  // samples fed, for an accept
}

// queued is how many messages may wait for the helper: two seconds of frames. More than that is a helper that is
// stuck, and the frames are dropped rather than held up in the wake word loop.
const queued = 100

// Process is one running helper.
type Process struct {
	stop   func()
	queue  chan []byte
	events chan Event
	ready  atomic.Bool
	dead   atomic.Bool

	mu      sync.Mutex
	closed  bool // the queue is closed; under mu, as every send is
	props   map[string]int
	dropped int
}

// newProcess wires up a started helper's pipes. stop kills it.
func newProcess(in io.WriteCloser, out io.Reader, stop func()) *Process {
	p := &Process{stop: stop, queue: make(chan []byte, queued), events: make(chan Event, 16), props: map[string]int{}}
	go p.write(in)
	go p.read(out)
	return p
}

func (p *Process) write(in io.WriteCloser) {
	defer in.Close()
	for m := range p.queue {
		if _, err := in.Write(m); err != nil {
			p.dead.Store(true)
			// Drain, so a Feed racing the death never blocks.
			for range p.queue {
			}
			return
		}
	}
}

func (p *Process) read(out io.Reader) {
	s := bufio.NewScanner(out)
	for s.Scan() {
		line := s.Text()
		if line == "ready" {
			p.ready.Store(true)
			continue
		}
		ev, ok := parse(line)
		if !ok {
			slog.Warn("pryon: unexpected line from the helper", "line", line)
			continue
		}
		select {
		case p.events <- ev:
		default:
		}
	}
	p.dead.Store(true)
}

// parse reads one of the helper's event lines.
func parse(line string) (Event, bool) {
	f := strings.Fields(line)
	switch {
	case len(f) == 5 && f[0] == "accept":
		score, err1 := strconv.ParseFloat(f[2], 64)
		begin, err2 := strconv.ParseUint(f[3], 10, 64)
		end, err3 := strconv.ParseUint(f[4], 10, 64)
		if err := errors.Join(err1, err2, err3); err != nil {
			return Event{}, false
		}
		return Event{Accept: true, Keyword: f[1], Score: score, Begin: begin, End: end}, true
	case len(f) == 3 && f[0] == "nearmiss":
		score, err := strconv.ParseFloat(f[2], 64)
		if err != nil {
			return Event{}, false
		}
		return Event{Keyword: f[1], Score: score}, true
	}
	return Event{}, false
}

func message(kind byte, payload []byte) []byte {
	m := make([]byte, 3+len(payload))
	m[0] = kind
	binary.LittleEndian.PutUint16(m[1:], uint16(len(payload)))
	copy(m[3:], payload)
	return m
}

func (p *Process) send(m []byte) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.dead.Load() {
		return false
	}
	select {
	case p.queue <- m:
		return true
	default:
		return false
	}
}

// Feed hands the helper one frame without waiting for it. A frame the helper is too far behind to take is dropped,
// counted, and said in the log now and then.
func (p *Process) Feed(frame []int16) {
	b := make([]byte, 2*len(frame))
	for i, v := range frame {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(v))
	}
	if !p.send(message('a', b)) && p.Alive() {
		p.mu.Lock()
		p.dropped++
		n := p.dropped
		p.mu.Unlock()
		if n == 1 || n%250 == 0 {
			slog.Warn("pryon: the helper is behind; frames dropped", "dropped", n)
		}
	}
}

// Property sets a client property, only when it changes.
func (p *Process) Property(name string, value int) {
	p.mu.Lock()
	old, ok := p.props[name]
	p.props[name] = value
	p.mu.Unlock()
	if ok && old == value {
		return
	}
	p.send(message('p', []byte(name+"="+strconv.Itoa(value))))
}

// Events is what the engine reported, as it reports it.
func (p *Process) Events() <-chan Event { return p.events }

// Ready is whether the model has loaded and the engine is listening.
func (p *Process) Ready() bool { return p.ready.Load() }

// Alive is whether the helper is still running.
func (p *Process) Alive() bool { return !p.dead.Load() }

// Close ends the helper.
func (p *Process) Close() {
	p.dead.Store(true)
	p.stop()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.closed = true
		close(p.queue) // ends the writer
	}
}
