package voice

import "testing"

// A link that stalls through a whole request loses none of it, and the end of the audio always arrives
// after it, even with more audio than the queue keeps.
func TestSlowLinkKeepsTheRequestAndItsEnd(t *testing.T) {
	for _, l := range []struct{ frames, want int }{{750, 750}, {outDepth + 500, outDepth}} {
		c := &conversation{out: make(chan func() error, outDepth+controlRoom)}
		be := &sink{}
		ended, atEnd := false, 0
		for range l.frames {
			c.sendAudio(be, []byte{1, 2})
		}
		c.send("end of audio", func() error { ended, atEnd = true, be.samples; return nil })
		for len(c.out) > 0 {
			_ = (<-c.out)()
		}
		if !ended || atEnd != l.want {
			t.Errorf("%d frames: ended=%v after %d, want the end after %d", l.frames, ended, atEnd, l.want)
		}
	}
}
