package detect

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/feature/ring"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/mic"
	"github.com/HuskerMinion/techo5/echod/internal/lib/pryon"
	"github.com/HuskerMinion/techo5/echod/internal/lib/wake"
)

// Amazon's engine decides for itself: it reports a word it accepted, against its own threshold, and a near miss,
// rather than a score every frame. The engine here judges scores, so an accept is handed on as pryonAccepted and a
// near miss as pryonNearMiss, against a cutoff of its own between them (judge): the slot's threshold setting means
// nothing to this model, and the playing slack must not turn a near miss into a wake.
const (
	pryonAccepted = 1.0
	pryonCutoff   = 0.9
	pryonNearMiss = 0.6
)

// pryonRestart is how soon a helper that died is started again.
const pryonRestart = 5 * time.Second

// pryonHints are what the model lowers its threshold for, as stock did: audio playing, an alarm ringing.
var pryonHints = func() (playing, alarm bool) { return mic.Get().Canceling(), ring.IsSounding() }

// pryonBackend runs Amazon's "Alexa" in its helper. There is one model, so at most one id is loaded.
type pryonBackend struct {
	proc    *pryon.Process
	started time.Time
	loaded  bool
	ready   bool
	scores  map[string]float64
}

func newPryonBackend() (backend, error) {
	b := &pryonBackend{scores: map[string]float64{}}
	if err := b.start(); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *pryonBackend) start() error {
	b.started = time.Now()
	p, err := pryon.Start()
	if err != nil {
		return err
	}
	b.proc, b.ready = p, false
	return nil
}

func (b *pryonBackend) load(m wake.Model) error {
	if m.ID != pryon.ID {
		return fmt.Errorf("wake: %s is not Amazon's engine's", m.ID)
	}
	b.loaded = true
	return nil
}

func (b *pryonBackend) unload(id string) {
	if id == pryon.ID {
		b.loaded = false
		delete(b.scores, id)
	}
}

func (b *pryonBackend) feed(frame []int16) (map[string]float64, bool) {
	if b.proc == nil || !b.proc.Alive() {
		if b.proc != nil {
			b.proc.Close()
			b.proc = nil
		}
		if time.Since(b.started) < pryonRestart {
			return nil, false
		}
		slog.Warn("pryon: starting the helper again")
		if err := b.start(); err != nil {
			slog.Error("pryon: the helper would not start", "err", err)
			return nil, false
		}
	}
	p := b.proc
	p.Feed(frame)

	playing, alarm := pryonHints()
	p.Property(pryon.AudioPlayerState, boolInt(playing))
	p.Property(pryon.AlarmState, boolInt(alarm))

	if !p.Ready() {
		return nil, false
	}
	if !b.ready {
		b.ready = true
		slog.Info("pryon: Amazon's wake word engine is listening")
	}

	score := 0.0
	for more := true; more; {
		select {
		case ev := <-p.Events():
			if ev.Keyword != pryon.Keyword {
				continue
			}
			if ev.Accept {
				slog.Info("pryon: accepted", "keyword", ev.Keyword, "score", ev.Score, "playing", playing)
				score = pryonAccepted
			} else {
				slog.Info("pryon: near miss", "keyword", ev.Keyword, "score", ev.Score, "playing", playing)
				score = max(score, pryonNearMiss)
			}
		default:
			more = false
		}
	}
	if !b.loaded {
		return nil, false
	}
	b.scores[pryon.ID] = score
	return b.scores, true
}

func (b *pryonBackend) failed() []string { return nil }

func (b *pryonBackend) close() {
	if b.proc != nil {
		b.proc.Close()
		b.proc = nil
	}
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
