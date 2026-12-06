package radio

import "testing"

func intp(n int) *int { return &n }

func TestValidate(t *testing.T) {
	ok := []Command{
		{Action: ActionPlay, Station: "bff"},
		{Action: ActionPause}, {Action: ActionResume}, {Action: ActionStop}, {Action: ActionStatus},
		{Action: ActionVolume, Volume: intp(0)}, {Action: ActionVolume, Volume: intp(100)},
	}
	for _, c := range ok {
		if err := c.Validate(); err != nil {
			t.Errorf("%+v: unexpected error %v", c, err)
		}
	}
	bad := []Command{
		{Action: ActionPlay}, {Action: ActionPlay, Station: "  "},
		{Action: ActionVolume}, {Action: ActionVolume, Volume: intp(-1)}, {Action: ActionVolume, Volume: intp(101)},
		{Action: "reboot"}, {},
	}
	for _, c := range bad {
		if c.Validate() == nil {
			t.Errorf("%+v: expected an error", c)
		}
	}
}

func TestParseStations(t *testing.T) {
	good := `[{"id":"bff","name":"BFF.fm","uri":"https://stream.bff.fm/1/mp3.mp3"}]`
	if list, err := ParseStations([]byte(good)); err != nil || len(list) != 1 {
		t.Fatalf("good list: %v %v", list, err)
	}
	for name, raw := range map[string]string{
		"duplicate": `[{"id":"a","name":"A","uri":"http://x"},{"id":"a","name":"B","uri":"http://y"}]`,
		"no uri":    `[{"id":"a","name":"A"}]`,
		"bad uri":   `[{"id":"a","name":"A","uri":"file:///etc/passwd"}]`,
		"not json":  `{`,
	} {
		if _, err := ParseStations([]byte(raw)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestSameIgnoresTimestamp(t *testing.T) {
	a := State{Status: "play", Volume: 25, Updated: 1}
	b := a
	b.Updated = 99
	if !a.Same(b) {
		t.Error("states differing only in Updated should be Same")
	}
	b.Volume = 30
	if a.Same(b) {
		t.Error("a volume change is a change")
	}
}
