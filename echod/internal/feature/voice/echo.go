package voice

import (
	"strings"
	"time"
	"unicode"
)

// The echo canceller takes only part of an answer off the microphone, and what is left is enough for the
// provider to hear the answer as somebody talking, write it down, and answer it: the device talked to
// itself ("Turning off the lights." heard back, and answered "That's already done."). What it hears is
// checked against what it said a moment ago, and its own words coming back are not taken as said to it.

const (
	// echoWindow is how long what the model said stays what an echo is checked against: an answer plays
	// for longer than its text takes to arrive, and its tail can be heard well after.
	echoWindow = 30 * time.Second
	// echoShare is how much of what was heard, in order, has to be words just said for it to be their echo.
	// Measured on the device's own echoes: 0.67 ("Yep, that's right." after "That's right,") to 1.
	echoShare = 0.6
	// echoMinWords is the fewest words an echo is recognised by: one word ("yes", "okay") is an answer.
	echoMinWords = 2
	// echoRun is how many words in a row, just as they were said, make an echo whatever else was heard
	// with them: music and the answer together come back garbled ("Playing from your library. Ask them
	// as already started. It can take a few seconds." after "Asim Azhar is starting. It can take a few
	// seconds.").
	echoRun = 5
	// echoAfter is how long after an answer stops sounding speech that starts can still be its echo:
	// only speech begun while it played, or in the room's ring after, is checked at all, so somebody
	// repeating its words later is heard as them.
	echoAfter = 2 * time.Second
)

// saidAt is something the model said, and when.
type saidAt struct {
	text string
	at   time.Time
}

// echoOf reports whether heard is the device's own words coming back: most of its words, in order, are
// in what was said within echoWindow of now.
func echoOf(heard string, said []saidAt, now time.Time) bool {
	h := echoWords(heard)
	if len(h) < echoMinWords {
		return false
	}
	var s []string
	for _, x := range said {
		if now.Sub(x.at) <= echoWindow {
			s = append(s, echoWords(x.text)...)
		}
	}
	if len(s) == 0 {
		return false
	}
	return float64(commonRun(h, s)) >= echoShare*float64(len(h)) || longestRun(h, s) >= echoRun
}

// longestRun is the most words in a row that a and b have in common.
func longestRun(a, b []string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	best := 0
	for i := range a {
		for j := range b {
			if a[i] == b[j] {
				cur[j+1] = prev[j] + 1
				best = max(best, cur[j+1])
			} else {
				cur[j+1] = 0
			}
		}
		prev, cur = cur, prev
	}
	return best
}

// keepSpoken is said with text added at now, and what is older than echoWindow gone.
func keepSpoken(said []saidAt, text string, now time.Time) []saidAt {
	out := said[:0]
	for _, x := range said {
		if now.Sub(x.at) <= echoWindow {
			out = append(out, x)
		}
	}
	if strings.TrimSpace(text) != "" {
		out = append(out, saidAt{text: text, at: now})
	}
	return out
}

// echoWords is s in lower case, as words: letters with their marks (Devanagari's vowel signs are marks,
// not letters) and digits, an apostrophe kept inside a word.
func echoWords(s string) []string {
	var out []string
	var w strings.Builder
	flush := func() {
		if w.Len() > 0 {
			out = append(out, w.String())
			w.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r):
			w.WriteRune(r)
		case (r == '\'' || r == '’') && w.Len() > 0:
			w.WriteRune('\'')
		default:
			flush()
		}
	}
	flush()
	return out
}

// commonRun is the length of the longest common subsequence of a and b.
func commonRun(a, b []string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for i := range a {
		for j := range b {
			switch {
			case a[i] == b[j]:
				cur[j+1] = prev[j] + 1
			case prev[j+1] >= cur[j]:
				cur[j+1] = prev[j+1]
			default:
				cur[j+1] = cur[j]
			}
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
