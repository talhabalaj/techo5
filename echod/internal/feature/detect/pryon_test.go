package detect

import (
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/lib/wake"
)

// Amazon's engine judges the word itself, so its slot ignores the threshold setting: a near miss never wakes,
// however low the setting is, and an accept always does, however high.
func TestAmazonsEngineIgnoresTheThresholdSetting(t *testing.T) {
	made := fakes(t)
	e := New(1, nil)
	fired := make(chan int, 4)
	e.OnDetect = func(slot int) { fired <- slot }

	if err := e.Use(0, model("alexa_amazon", wake.KindPryon)); err != nil {
		t.Fatal(err)
	}
	f := made[wake.KindPryon]

	e.Threshold = func(int) float64 { return 0.3 }
	f.loaded["alexa_amazon"] = pryonNearMiss
	e.score([]int16{0}, nil)
	select {
	case <-fired:
		t.Fatal("a near miss woke the device")
	case <-time.After(100 * time.Millisecond):
	}

	f.loaded["alexa_amazon"] = 0
	e.slots[0].peak = 0
	e.Threshold = func(int) float64 { return 0.99 }
	f.loaded["alexa_amazon"] = pryonAccepted
	e.score([]int16{0}, nil)
	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("an accept did not wake the device")
	}
}
