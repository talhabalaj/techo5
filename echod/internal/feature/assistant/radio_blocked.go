package assistant

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/HuskerMinion/techo5/echod/internal/layout"
	"github.com/HuskerMinion/techo5/echod/internal/lib/radiobrowser"
)

// Stations the house never wants played. A model asked for "some music" picks a genre's stations, and
// one asked never to play a station again may forget, or fall to it when the others are down: so the
// list is the device's, not the model's. A blocked station is not offered by find_radio and not played
// by play_radio, whoever names it.
//
// The list is a file, one entry a line, read each time so it is edited without a restart: an entry is
// matched, without case, as part of a station's name or of its stream address ("indiepop" catches
// https://ice5.somafm.com/indiepop-128-aac). Blank lines and lines starting with # are skipped.
var blockedStationsFile = filepath.Join(layout.StateDir, "radio-blocked.txt")

// blockedEntries is the list as it is now; none when there is no file.
func blockedEntries() []string {
	b, err := os.ReadFile(blockedStationsFile)
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.ToLower(strings.TrimSpace(l))
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// isBlocked is whether a station, by its name and its stream address (either may be empty), is on the
// list.
func isBlocked(name, url string) bool {
	n, u := strings.ToLower(name), strings.ToLower(url)
	for _, e := range blockedEntries() {
		if (n != "" && strings.Contains(n, e)) || (u != "" && strings.Contains(u, e)) {
			return true
		}
	}
	return false
}

// withoutBlocked is ss less the blocked stations.
func withoutBlocked(ss []radiobrowser.Station) []radiobrowser.Station {
	out := ss[:0:0]
	for _, s := range ss {
		if !isBlocked(s.Name, s.URL) {
			out = append(out, s)
		}
	}
	return out
}

// blockedAnswer is what the model is told for a station that is blocked.
const blockedAnswer = "that station is blocked in this house and is never played. Do not offer it or try it again; offer something else"
