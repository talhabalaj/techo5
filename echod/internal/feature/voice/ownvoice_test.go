package voice

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/HuskerMinion/techo5/echod/internal/hardware/mic"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/speaker"
)

// babble is ms of noise that changes slowly enough to survive the change of rate, at speaker.Rate.
func babble(seed uint64, ms int) []int16 {
	r := rand.New(rand.NewPCG(seed, 1))
	out := make([]int16, speaker.Rate*ms/1000)
	v := 0.0
	for i := range out {
		if i%24 == 0 {
			v = r.Float64()*16000 - 8000
		}
		out[i] = int16(v)
	}
	return out
}

// heard is what the microphones have of played, starting at ms after the turn opened, over total ms.
func heard(played []int16, atMs, totalMs int, gain float64) []int16 {
	out := make([]int16, mic.Rate*totalMs/1000)
	k := speaker.Rate / mic.Rate
	for i := range len(played) / k {
		if at := mic.Rate*atMs/1000 + i; at < len(out) {
			out[at] = int16(float64(played[i*k]) * gain)
		}
	}
	return out
}

// keepAll is live as it goes out: what was kept back, then the rest as it came; nil if nothing came back.
func keepAll(o *ownVoice, live []int16) []int16 {
	for len(live) > 0 {
		n := min(mic.FrameSamples, len(live))
		b, done := o.keep(live[:n])
		live = live[n:]
		if done {
			return append(b, live...)
		}
	}
	return nil
}

func loudest(x []int16) (most int) {
	for _, v := range x {
		most = max(most, int(v), -int(v))
	}
	return most
}

// The device's own word that got past the canceller is silenced, and what was said after it is kept.
func TestTheWakeSoundIsSilencedWhereItIsHeard(t *testing.T) {
	clip, talk := babble(1, 500), babble(2, 400)
	live := heard(clip, 127, 1000, 0.5)
	for i, v := range heard(talk, 790, 1000, 0.5) {
		live[i] += v
	}
	got := keepAll(newOwnVoice(clip), live)
	if got == nil {
		t.Fatal("nothing came back")
	}
	if m := loudest(got[mic.Rate*110/1000 : mic.Rate*699/1000]); m != 0 {
		t.Errorf("the sound is still there, peak %d", m)
	}
	if m := loudest(got[mic.Rate*790/1000:]); m < 1000 {
		t.Errorf("what was said after it is gone, peak %d", m)
	}
}

// Somebody talking while the sound was canceled as it should be loses nothing.
func TestARequestOverTheWakeSoundIsKept(t *testing.T) {
	clip, talk := babble(1, 500), babble(2, 900)
	live := heard(talk, 50, 1000, 0.5)
	got := keepAll(newOwnVoice(clip), live)
	if got == nil {
		t.Fatal("nothing came back")
	}
	for i, v := range got {
		if v != live[i] {
			t.Fatalf("sample %d is %d, want %d", i, v, live[i])
		}
	}
	if newOwnVoice(nil) != nil {
		t.Error("a sound with nothing in it is looked for")
	}
}

// What is too faint to be anybody talking is silenced, and a word keeps its soft beginning.
func TestTheQuietUnderTheWakeSoundIsSilenced(t *testing.T) {
	clip := babble(1, 500)
	faint := heard(babble(3, 1000), 0, 1000, 0.01)
	if m := loudest(keepAll(newOwnVoice(clip), slices.Clone(faint))[:mic.Rate*700/1000]); m != 0 {
		t.Errorf("faint noise is still there, peak %d", m)
	}
	live := slices.Clone(faint)
	for i, v := range heard(babble(2, 300), 450, 1000, 0.5) {
		live[i] += v
	}
	got := keepAll(newOwnVoice(clip), live)
	if m := loudest(got[:mic.Rate*290/1000]); m != 0 {
		t.Errorf("faint noise well before the word is still there, peak %d", m)
	}
	for i := mic.Rate * 300 / 1000; i < len(live); i++ {
		if got[i] != live[i] {
			t.Fatalf("sample %d is %d, want %d", i, got[i], live[i])
		}
	}
}
