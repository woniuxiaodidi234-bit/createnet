package settings

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDefaultsValid(t *testing.T) {
	s := Default()
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestParseOverlay(t *testing.T) {
	s, err := Parse([]byte(`{"default_days": 3, "score": {"game": {"lat": [50, 200]}}, "asn_labels": {"13335": "CF"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if s.DefaultDays != 3 || s.RetentionDays != 60 {
		t.Fatalf("overlay %+v", s)
	}
	if s.Score.Game.Lat != (Threshold{50, 200}) || s.Score.Game.Jit != (Threshold{2, 20}) {
		t.Fatalf("scene overlay %+v", s.Score.Game)
	}
	if len(s.Score.Game.Weights) != 5 || len(s.RouteRules) == 0 {
		t.Fatal("missing maps must fall back to defaults")
	}
	if len(s.ASNLabels) != 1 || s.ASNLabels["13335"] != "CF" {
		t.Fatalf("user map must replace the default map: %v", s.ASNLabels)
	}
	// A round trip keeps everything.
	b, _ := json.Marshal(s)
	s2, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := json.Marshal(s2)
	if string(b) != string(b2) {
		t.Fatal("round trip changed the settings")
	}
	if _, err := Parse([]byte(`{"default_days": "x"}`)); err == nil {
		t.Fatal("type error not reported")
	}
}

func TestValidate(t *testing.T) {
	cases := map[string]func(*Settings){
		"窗口":   func(s *Settings) { s.DefaultDays = 5 },
		"阈值":   func(s *Settings) { s.Score.Game.Lat = Threshold{300, 100} },
		"权重":   func(s *Settings) { s.Score.Stream.Weights = map[string]float64{"lat": 0} },
		"未知":   func(s *Settings) { s.Score.Game.Weights["foo"] = 1 },
		"网段":   func(s *Settings) { s.RouteRules = append(s.RouteRules, RouteRule{"1.2.3.0/33", "x"}) },
		"告警":   func(s *Settings) { s.Alert.WindowMin = 0 },
		"地址":   func(s *Settings) { s.Alert.Enabled = true; s.Alert.Webhook.URL = "ftp://x" },
		"丢包对数": func(s *Settings) { s.Score.Game.Loss = Threshold{0, 5} },
	}
	for name, mutate := range cases {
		s := Default()
		mutate(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: invalid settings accepted", name)
		} else if !strings.ContainsFunc(err.Error(), func(r rune) bool { return r >= 0x4e00 && r <= 0x9fff }) {
			t.Errorf("%s: error should be Chinese: %v", name, err)
		}
	}
}
