package radio

import "testing"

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
