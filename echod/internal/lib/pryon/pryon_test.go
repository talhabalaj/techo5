package pryon

import (
	"bufio"
	"encoding/binary"
	"io"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	ev, ok := parse("accept ALEXA 0.9415 42080 49920")
	if !ok || !ev.Accept || ev.Keyword != "ALEXA" || ev.Score != 0.9415 || ev.Begin != 42080 || ev.End != 49920 {
		t.Fatalf("accept: %+v %v", ev, ok)
	}
	ev, ok = parse("nearmiss ALEXA 0.7100")
	if !ok || ev.Accept || ev.Score != 0.71 {
		t.Fatalf("near miss: %+v %v", ev, ok)
	}
	for _, bad := range []string{"", "ready", "accept ALEXA x 1 2", "nearmiss ALEXA", "accept ALEXA 0.9 1"} {
		if _, ok := parse(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

// A fake helper on pipes: what the daemon writes is read back as messages, and lines written to it come out as
// events.
func TestProcessTalksTheProtocol(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p := newProcess(inW, outR, func() { outW.Close(); inR.Close() })
	defer p.Close()

	go func() {
		io.WriteString(outW, "ready\n")
		io.WriteString(outW, "accept ALEXA 0.95 10 20\n")
	}()
	r := bufio.NewReader(inR)
	next := func() (byte, []byte) {
		head := make([]byte, 3)
		if _, err := io.ReadFull(r, head); err != nil {
			t.Fatal(err)
		}
		body := make([]byte, binary.LittleEndian.Uint16(head[1:]))
		if _, err := io.ReadFull(r, body); err != nil {
			t.Fatal(err)
		}
		return head[0], body
	}

	p.Feed([]int16{1, -2})
	if k, body := next(); k != 'a' || len(body) != 4 || int16(binary.LittleEndian.Uint16(body[2:])) != -2 {
		t.Fatalf("audio: %c %v", k, body)
	}
	p.Property(AudioPlayerState, 1)
	p.Property(AudioPlayerState, 1) // unchanged: not sent again
	p.Property(AudioPlayerState, 0)
	if k, body := next(); k != 'p' || string(body) != "AudioPlayerState=1" {
		t.Fatalf("property: %c %q", k, body)
	}
	if k, body := next(); k != 'p' || string(body) != "AudioPlayerState=0" {
		t.Fatalf("property: %c %q", k, body)
	}

	select {
	case ev := <-p.Events():
		if !ev.Accept || ev.Score != 0.95 {
			t.Fatalf("event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
	if !p.Ready() {
		t.Fatal("not ready after the ready line")
	}
}

// A helper that went away is not waited on: Feed returns, and the process says it is gone.
func TestProcessDeadHelper(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p := newProcess(inW, outR, func() {})
	inR.Close()
	outW.Close()
	done := make(chan struct{})
	go func() {
		for range 500 {
			p.Feed(make([]int16, 320))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Feed blocked on a dead helper")
	}
	deadline := time.Now().Add(2 * time.Second)
	for p.Alive() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if p.Alive() {
		t.Fatal("still alive")
	}
	p.Close()
	p.Close()
}
