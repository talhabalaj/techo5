package assistant

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/HuskerMinion/techo5/echod/internal/lib/radiobrowser"
)

func TestBlockedStations(t *testing.T) {
	was := blockedStationsFile
	t.Cleanup(func() { blockedStationsFile = was })
	blockedStationsFile = filepath.Join(t.TempDir(), "radio-blocked.txt")

	if isBlocked("SomaFM Indie Pop Rocks!", "https://ice5.somafm.com/indiepop-128-aac") {
		t.Fatal("blocked with no list")
	}
	if err := os.WriteFile(blockedStationsFile, []byte("# never again\n\nIndie Pop Rocks\nindiepop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, url string
		want      bool
	}{
		{"SomaFM Indie Pop Rocks! (128k AAC)", "", true},
		{"", "https://ice5.somafm.com/indiepop-128-aac", true},
		{"Some other name", "https://ice5.somafm.com/indiepop-128-mp3", true},
		{"SomaFM PopTron", "https://ice5.somafm.com/poptron-128-mp3", false},
		{"", "", false},
	} {
		if got := isBlocked(c.name, c.url); got != c.want {
			t.Errorf("isBlocked(%q, %q) = %v, want %v", c.name, c.url, got, c.want)
		}
	}
	got := withoutBlocked([]radiobrowser.Station{
		{Name: "SomaFM PopTron", URL: "https://ice5.somafm.com/poptron-128-mp3"},
		{Name: "SomaFM Indie Pop Rocks! (128k AAC)", URL: "https://ice5.somafm.com/indiepop-128-aac"},
		{Name: "SomaFM Underground 80s", URL: "https://ice2.somafm.com/u80s-128-mp3"},
	})
	if len(got) != 2 || got[0].Name != "SomaFM PopTron" || got[1].Name != "SomaFM Underground 80s" {
		t.Fatalf("withoutBlocked = %v", got)
	}
	if err := playStation(radiobrowser.Station{Name: "x", URL: "https://ice5.somafm.com/indiepop-128-aac", Codec: "AAC"}); err == nil {
		t.Fatal("a blocked station played")
	}
}
