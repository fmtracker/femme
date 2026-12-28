package art

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/fmtracker/femme/internal/logx"
)

// spotifyState is what must outlive a restart: without it, every deploy would search again for
// what was found, start a new day's budget, and ask on during a ban.
type spotifyState struct {
	Found     map[string]imagesItem `json:"found"`
	Searches  []time.Time           `json:"searches"`
	RestUntil time.Time             `json:"rest_until"`
}

// load restores the state in path and keeps it there from now on. A file that cannot be read is
// only logged: art matters more than the budget.
func (s *spotify) load(path string) {
	s.stateFile = path
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var st spotifyState
	if err == nil {
		err = json.Unmarshal(b, &st)
	}
	if err != nil {
		logx.Warn("art", "spotify: starting without the saved state: %v", err)
		return
	}
	s.found.restore(st.Found)
	s.day.restore(st.Searches)
	if d := time.Until(st.RestUntil); d > 0 {
		s.HTTP.rest(s.apiHost(), d.Round(time.Second))
	}
	logx.Info("art", "spotify: remembered %d results and %d searches of the last day", len(st.Found), len(st.Searches))
}

// save replaces the file in one step, so a crash leaves the old one.
func (s *spotify) save() {
	if s.stateFile == "" {
		return
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	b, err := json.Marshal(spotifyState{
		Found:     s.found.snapshot(),
		Searches:  s.day.snapshot(),
		RestUntil: s.HTTP.restUntil(s.apiHost()),
	})
	if err == nil {
		err = os.WriteFile(s.stateFile+".new", b, 0o600)
	}
	if err == nil {
		err = os.Rename(s.stateFile+".new", s.stateFile)
	}
	if err != nil {
		logx.Warn("art", "spotify: state not saved: %v", err)
	}
}
