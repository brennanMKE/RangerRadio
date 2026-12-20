package radio

import (
	"testing"
	"time"
)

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
		"from only": `[{"id":"a","name":"A","uri":"http://x","from":"12-01"}]`,
		"bad date":  `[{"id":"a","name":"A","uri":"http://x","from":"December","until":"12-31"}]`,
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

func TestParseTXT(t *testing.T) {
	m := ParseTXT([]string{"url=http://vega.local:8765", "Name=Vega", "flag", "=junk", "repo=https://x/y?a=b"})
	want := map[string]string{"url": "http://vega.local:8765", "name": "Vega", "flag": "", "repo": "https://x/y?a=b"}
	if len(m) != len(want) {
		t.Fatalf("got %v", m)
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s: got %q, want %q", k, m[k], v)
		}
	}
}

func TestVolumeRequest(t *testing.T) {
	for v, ok := range map[int]bool{-1: false, 0: true, 100: true, 101: false} {
		if (VolumeRequest{Volume: v}.Validate() == nil) != ok {
			t.Errorf("volume %d: ok should be %v", v, ok)
		}
	}
}

func TestInSeason(t *testing.T) {
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 12, 0, 0, 0, time.UTC) }
	december := Station{From: "12-01", Until: "12-31"}
	wraps := Station{From: "12-15", Until: "01-06"}
	for _, c := range []struct {
		s    Station
		t    time.Time
		want bool
	}{
		{Station{}, day(time.July, 4), true},
		{december, day(time.November, 30), false},
		{december, day(time.December, 1), true},
		{december, day(time.December, 31), true},
		{december, day(time.January, 1), false},
		{wraps, day(time.December, 14), false},
		{wraps, day(time.December, 25), true},
		{wraps, day(time.January, 6), true},
		{wraps, day(time.January, 7), false},
	} {
		if got := c.s.InSeason(c.t); got != c.want {
			t.Errorf("%s-%s on %s: got %v", c.s.From, c.s.Until, c.t.Format("01-02"), got)
		}
	}
}
