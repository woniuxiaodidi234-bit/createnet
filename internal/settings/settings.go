// Package settings defines the hub's user-editable settings (docs/04
// section 2) with their defaults and validation.
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// Threshold is a (good, bad) pair: values at or better than good score
// 100, values at or worse than bad score 0.
type Threshold [2]float64

// Scene holds the scoring parameters of one scenario.
type Scene struct {
	Weights map[string]float64 `json:"weights"`
	Lat     Threshold          `json:"lat"`
	Jit     Threshold          `json:"jit"`
	Loss    Threshold          `json:"loss"`
	Spike   Threshold          `json:"spike"`
	Degr    Threshold          `json:"degr"`
}

// Score holds both scenarios.
type Score struct {
	Game   Scene `json:"game"`
	Stream Scene `json:"stream"`
}

// Acceptance holds the pass thresholds of the UDP burst test.
type Acceptance struct {
	UDPLossPct  float64 `json:"udp_loss_pct"`
	UDPMaxBurst int     `json:"udp_max_burst"`
	UDPSpikeMs  float64 `json:"udp_spike_ms"`
}

// RouteRule labels hops inside a prefix.
type RouteRule struct {
	Prefix string `json:"prefix"`
	Label  string `json:"label"`
}

// Webhook describes how alerts are delivered.
type Webhook struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// Alert holds the monitoring parameters.
type Alert struct {
	Enabled        bool    `json:"enabled"`
	LossPct        float64 `json:"loss_pct"`
	RTTIncreasePct float64 `json:"rtt_increase_pct"`
	WindowMin      int     `json:"window_min"`
	CooldownMin    int     `json:"cooldown_min"`
	Webhook        Webhook `json:"webhook"`
}

// Settings is the complete settings document.
type Settings struct {
	DefaultDays        int               `json:"default_days"`
	IPInfoEnabled      bool              `json:"ipinfo_enabled"`
	RetentionDays      int               `json:"retention_days"`
	TraceRetentionDays int               `json:"trace_retention_days"`
	Score              Score             `json:"score"`
	Acceptance         Acceptance        `json:"acceptance"`
	RouteRules         []RouteRule       `json:"route_rules"`
	ASNLabels          map[string]string `json:"asn_labels"`
	Alert              Alert             `json:"alert"`
}

// Default returns the documented defaults.
func Default() Settings {
	return Settings{
		DefaultDays:        7,
		IPInfoEnabled:      true,
		RetentionDays:      60,
		TraceRetentionDays: 30,
		Score: Score{
			Game: Scene{
				Weights: map[string]float64{"lat": 0.25, "jit": 0.20, "loss": 0.30, "spike": 0.10, "degr": 0.15},
				Lat:     Threshold{60, 250}, Jit: Threshold{2, 20}, Loss: Threshold{0.1, 5}, Spike: Threshold{5, 60}, Degr: Threshold{5, 60},
			},
			Stream: Scene{
				Weights: map[string]float64{"lat": 0.10, "jit": 0.10, "loss": 0.40, "spike": 0.15, "degr": 0.25},
				Lat:     Threshold{120, 400}, Jit: Threshold{5, 40}, Loss: Threshold{0.2, 5}, Spike: Threshold{10, 100}, Degr: Threshold{5, 60},
			},
		},
		Acceptance: Acceptance{UDPLossPct: 1, UDPMaxBurst: 5, UDPSpikeMs: 30},
		RouteRules: []RouteRule{
			{"59.43.0.0/16", "CN2"},
			{"202.97.0.0/16", "163骨干"},
			{"219.158.0.0/16", "联通169骨干"},
			{"218.105.0.0/16", "联通9929"},
			{"221.183.0.0/16", "移动CMNET"},
			{"223.120.0.0/16", "移动CMI"},
		},
		ASNLabels: map[string]string{
			"4809": "CN2", "4134": "163骨干", "4837": "联通169骨干", "9929": "联通9929",
			"10099": "联通CUG", "9808": "移动CMNET", "58453": "移动CMI", "58807": "移动CMIN2",
		},
		Alert: Alert{
			Enabled: false, LossPct: 2, RTTIncreasePct: 50, WindowMin: 5, CooldownMin: 30,
			Webhook: Webhook{
				Method:  "POST",
				Headers: map[string]string{"Content-Type": "application/json"},
				Body:    `{"title":"{{title}}","message":"{{message}}"}`,
			},
		},
	}
}

// Parse decodes a settings document on top of the defaults, so that keys
// missing from older documents keep their default values.
func Parse(data []byte) (Settings, error) {
	s := Default()
	if len(data) == 0 {
		return s, nil
	}
	// Decode maps freshly so user values replace (not merge into) defaults.
	s.Score.Game.Weights, s.Score.Stream.Weights = nil, nil
	s.ASNLabels = nil
	s.RouteRules = nil
	s.Alert.Webhook.Headers = nil
	if err := json.Unmarshal(data, &s); err != nil {
		return Default(), err
	}
	d := Default()
	if s.Score.Game.Weights == nil {
		s.Score.Game.Weights = d.Score.Game.Weights
	}
	if s.Score.Stream.Weights == nil {
		s.Score.Stream.Weights = d.Score.Stream.Weights
	}
	if s.ASNLabels == nil {
		s.ASNLabels = d.ASNLabels
	}
	if s.RouteRules == nil {
		s.RouteRules = d.RouteRules
	}
	return s, nil
}

// Validate checks the settings and returns a user-facing (Chinese) error.
func (s *Settings) Validate() error {
	var errs []string
	add := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	switch s.DefaultDays {
	case 1, 3, 7, 14, 30:
	default:
		add("默认时间窗口只能是 1、3、7、14、30 天")
	}
	if s.RetentionDays < 1 || s.RetentionDays > 3650 {
		add("数据保存天数应在 1–3650 之间")
	}
	if s.TraceRetentionDays < 1 || s.TraceRetentionDays > 3650 {
		add("路由追踪保存天数应在 1–3650 之间")
	}
	for name, sc := range map[string]Scene{"游戏": s.Score.Game, "直播": s.Score.Stream} {
		for k, th := range map[string]Threshold{"延迟": sc.Lat, "抖动": sc.Jit, "丢包": sc.Loss, "尖刺": sc.Spike, "高峰劣化": sc.Degr} {
			if !(th[0] < th[1]) || th[0] < 0 {
				add("%s评分的%s阈值需要满足 0 ≤ good < bad", name, k)
			}
		}
		if sc.Loss[0] <= 0 {
			add("%s评分的丢包 good 阈值必须大于 0（按对数计算）", name)
		}
		total := 0.0
		for k, w := range sc.Weights {
			switch k {
			case "lat", "jit", "loss", "spike", "degr":
			default:
				add("%s评分有未知的权重项 %q", name, k)
			}
			if w < 0 {
				add("%s评分的权重不能为负", name)
			}
			total += w
		}
		if total <= 0 {
			add("%s评分的权重之和必须大于 0", name)
		}
	}
	if s.Acceptance.UDPLossPct < 0 || s.Acceptance.UDPMaxBurst < 1 || s.Acceptance.UDPSpikeMs < 0 {
		add("验收标准的数值无效")
	}
	for _, r := range s.RouteRules {
		if _, err := netip.ParsePrefix(r.Prefix); err != nil {
			add("线路规则 %q 不是有效的网段", r.Prefix)
		}
		if strings.TrimSpace(r.Label) == "" {
			add("线路规则 %q 缺少标签", r.Prefix)
		}
	}
	a := s.Alert
	if a.LossPct <= 0 || a.RTTIncreasePct <= 0 || a.WindowMin < 1 || a.WindowMin > 60 || a.CooldownMin < 1 {
		add("告警参数无效：阈值需大于 0，检测窗口 1–60 分钟，冷却时间至少 1 分钟")
	}
	if a.Enabled {
		if !strings.HasPrefix(a.Webhook.URL, "http://") && !strings.HasPrefix(a.Webhook.URL, "https://") {
			add("启用告警时需要填写以 http:// 或 https:// 开头的 Webhook 地址")
		}
		switch strings.ToUpper(a.Webhook.Method) {
		case "GET", "POST", "PUT":
		default:
			add("Webhook 方法只能是 GET、POST 或 PUT")
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "；"))
	}
	return nil
}
