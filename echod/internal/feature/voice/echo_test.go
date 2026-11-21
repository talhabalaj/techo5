package voice

import (
	"testing"
	"time"
)

func TestEchoOf(t *testing.T) {
	now := time.Now()
	at := func(text string, ago time.Duration) saidAt { return saidAt{text: text, at: now.Add(-ago)} }
	cases := []struct {
		heard string
		said  []saidAt
		echo  bool
	}{
		// From the device's log: its own answers heard back.
		{"Turning off the lights.", []saidAt{at("Turning off the lights.", 3*time.Second)}, true},
		{"All the lights are off.", []saidAt{at("All the lights are off.", 2*time.Second)}, true},
		{"Turning on the lights and setting them to 50%.", []saidAt{at("Turning on the lights and setting them to fifty percent.Done. All the lights are on", time.Second)}, true},
		{"All, that's already", []saidAt{at("All the lights are off.", 3*time.Second), at("That's already done.", time.Second)}, true},
		{"All the lights are", []saidAt{at("All the lights are on.", time.Second)}, true},
		{"Yep, that's right.", []saidAt{at("That's right,", time.Second)}, true},
		{"म्यूज़िक लाइब्रेरी में ये गाना नहीं मिला। हिमेश रेशमिया चला रहा।", []saidAt{at("म्यूज़िक लाइब्रेरी में ये गाना नहीं मिला। हिमेश रेशमिया चला रहा हूँ।", 2*time.Second)}, true},
		{"Playing from your library. Ask them as already started. It can take a few seconds.", []saidAt{at("Asim Azhar is starting. It can take a few seconds.", 3*time.Second)}, true},
		// People.
		{"Turn off the lights.", []saidAt{at("All the lights are on.", 2*time.Second)}, false},
		{"Turn on the lights.", []saidAt{at("All the lights are on.", 2*time.Second)}, false},
		{"No, that's wrong.", []saidAt{at("That's right,", time.Second)}, false},
		{"Play some Coldplay.", []saidAt{at("Playing Himesh Reshammiya.", time.Second)}, false},
		{"Yes.", []saidAt{at("Yes. Anything else?", time.Second)}, false},
		{"Turning off the lights.", []saidAt{at("Turning off the lights.", time.Minute)}, false},
		{"Turning off the lights.", nil, false},
	}
	for _, c := range cases {
		if got := echoOf(c.heard, c.said, now); got != c.echo {
			t.Errorf("echoOf(%q) = %v, want %v", c.heard, got, c.echo)
		}
	}
}

func TestKeepSpoken(t *testing.T) {
	now := time.Now()
	s := keepSpoken(nil, "old", now.Add(-time.Minute))
	s = keepSpoken(s, "  ", now)
	s = keepSpoken(s, "new", now)
	if len(s) != 1 || s[0].text != "new" {
		t.Fatalf("keepSpoken = %+v, want only new", s)
	}
}
