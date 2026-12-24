package voice

import (
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/hardware/mic"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/speaker"
)

// ownVoice keeps a wake sound that is a recording of the owner's own out of the request. Such a sound
// can be a word ("Yes?"), and the canceller, which has had nothing to learn from until it plays, now
// and then lets one through: speech-to-text then hears the device's own word as the request.
//
// Muting the microphones for as long as it plays would lose what people say straight after the wake
// word. So the live audio is kept back until the sound is over, compared with the recording that
// played, and only where that recording is heard in it is it silenced. Nobody waits for this: a request
// goes on longer than the sound does, and what was kept back goes out at once.
//
// What is left of the sound when the canceller does its work is too faint to compare, but was not too faint
// for speech-to-text, which made a "Yeah" of it with nobody talking. So the parts of what was kept back in
// which nobody talks are silenced as well (hush).
type ownVoice struct {
	ref  []float32 // the recording, at ownRate
	need int       // how much live audio to keep back, in microphone samples
	buf  []int16
}

const (
	// ownRate is the rate the comparison is made at: enough for speech, and a quarter of the work.
	ownRate = 8000
	// ownFrom and ownLag are how soon and how late after the turn opens the sound can start in the live
	// audio: the speaker's queue, the driver and the capture. On an Echo Dot 2nd gen it was 124 to 138 ms
	// every time. Looking nowhere else is what lets ownMatch be low.
	ownFrom = 90 * time.Millisecond
	ownLag  = 200 * time.Millisecond
	// ownTail is how much after the recording's end goes with it: the room's echo of it.
	ownTail = 150 * time.Millisecond
	// ownMatch is how alike the two have to be, 1 being the same. Words that got through scored 0.22 at
	// least and 0.5 to 0.7 mostly, ones that were canceled 0.16 at most, and a hundred recordings of people
	// talking to the device under 0.19 in all but one try of a thousand.
	ownMatch = 0.2
	// ownQuiet is how loud, over an ownWindow, somebody talking is at least, once leveled: people talking to
	// the device were at 390 and up, and what the canceller left of the sound at 125 at most.
	ownQuiet  = 250
	ownWindow = 100 * time.Millisecond
)

// newOwnVoice is nil when samples, mono at speaker.Rate, hold nothing to look for.
func newOwnVoice(samples []int16) *ownVoice {
	ref := lower(samples, speaker.Rate/ownRate)
	if len(ref) == 0 {
		return nil
	}
	return &ownVoice{ref: ref, need: len(ref)*(mic.Rate/ownRate) + samplesIn(ownLag)}
}

// keep takes a live frame, and gives back all that was kept once there is enough of it.
func (o *ownVoice) keep(frame []int16) ([]int16, bool) {
	o.buf = append(o.buf, frame...)
	if len(o.buf) < o.need {
		return nil, false
	}
	began := time.Now()
	at, like := o.find()
	took := time.Since(began)
	if like >= ownMatch {
		k := mic.Rate / ownRate
		from := max(at*k-samplesIn(20*time.Millisecond), 0)
		to := min((at+len(o.ref))*k+samplesIn(ownTail), len(o.buf))
		clear(o.buf[from:to])
	}
	hushed := o.hush()
	slog.Info("turn: the wake sound in the microphones", "like", math.Round(like*100)/100,
		"at_ms", at*1000/ownRate, "silenced", like >= ownMatch, "hushed_ms", hushed*1000/mic.Rate, "kept_ms", len(o.buf)*1000/mic.Rate, "took_ms", took.Milliseconds())
	return o.buf, true
}

// hush silences the windows of what was kept in which nobody talks, and says how many samples that was.
// The windows beside one that is loud enough are left alone: words begin and end softly.
func (o *ownVoice) hush() (n int) {
	var loud []bool
	for w := range slices.Chunk(o.buf, samplesIn(ownWindow)) {
		var sum float64
		for _, v := range w {
			sum += float64(v) * float64(v)
		}
		loud = append(loud, sum >= ownQuiet*ownQuiet*float64(len(w)))
	}
	k := 0
	for w := range slices.Chunk(o.buf, samplesIn(ownWindow)) {
		if !slices.Contains(loud[max(k-1, 0):min(k+2, len(loud))], true) {
			clear(w)
			n += len(w)
		}
		k++
	}
	return n
}

// find is where in what was kept the recording fits best, at ownRate, and how well.
func (o *ownVoice) find() (at int, like float64) {
	x := lower(o.buf, mic.Rate/ownRate)
	n := len(o.ref)
	if len(x) < n {
		return 0, 0
	}
	var want float64
	for _, v := range o.ref {
		want += float64(v) * float64(v)
	}
	// upTo[i] is the energy of the first i samples.
	upTo := make([]float64, len(x)+1)
	for i, v := range x {
		upTo[i+1] = upTo[i] + float64(v)*float64(v)
	}
	for lag := int(ownFrom * ownRate / time.Second); lag+n <= len(x); lag++ {
		have := upTo[lag+n] - upTo[lag]
		if have < 1 || want < 1 {
			continue
		}
		var dot float32
		there := x[lag : lag+n]
		for i, v := range o.ref {
			dot += v * there[i]
		}
		if l := math.Abs(float64(dot)) / math.Sqrt(want*have); l > like {
			at, like = lag, l
		}
	}
	return at, like
}

// lower is x at a k-th of its rate, each sample the mean of k less the one before it: the room's rumble
// and a voice's pitch, where any two voices look alike, count for less than what makes the words.
func lower(x []int16, k int) []float32 {
	out := make([]float32, len(x)/k)
	var last float32
	for i := range out {
		var sum float32
		for _, v := range x[i*k : (i+1)*k] {
			sum += float32(v)
		}
		sum /= float32(k)
		out[i], last = sum-last, sum
	}
	return out
}
