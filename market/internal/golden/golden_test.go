package golden

import (
	"path/filepath"
	"testing"
)

func fixturePath() string {
	return filepath.Join("..", "..", "..", "backend", "tests", "fixtures", "p6_market_golden.json")
}

func TestLoadGoldenFixture(t *testing.T) {
	fixture, err := Load(fixturePath())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if fixture.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", fixture.SchemaVersion)
	}
	if len(fixture.Cases) < 70 {
		t.Fatalf("cases = %d, want >= 70", len(fixture.Cases))
	}
	groups := map[string]int{}
	for _, c := range fixture.Cases {
		groups[c.Group]++
	}
	for _, want := range []string{"fee", "limits", "order_guard", "state_machine", "returns", "ledger", "ai", "matching"} {
		if groups[want] == 0 {
			t.Fatalf("missing golden group %q", want)
		}
	}
	if got := fixture.FrozenRules["self_trade_policy"]; got != "cancel_passive" {
		t.Fatalf("self_trade_policy = %v, want cancel_passive", got)
	}
	if got := fixture.FrozenRules["strategy_decision_time"]; got != "pre_open" {
		t.Fatalf("strategy_decision_time = %v, want pre_open", got)
	}
}

func TestKnownCases(t *testing.T) {
	fixture, err := Load(fixturePath())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	c, ok := fixture.Find("fee.buy_reserve_example_100x150000")
	if !ok {
		t.Fatal("missing fee.buy_reserve_example_100x150000")
	}
	// JSON numbers decode as float64; 15,003,750 is exact in float64.
	if got := c.Expected["reserve_cents"]; got != float64(15003750) {
		t.Fatalf("reserve_cents = %v, want 15003750", got)
	}
	label, ok := fixture.Find("ai.label.retail_conservative")
	if !ok {
		t.Fatal("missing ai.label.retail_conservative")
	}
	if got := label.Expected["display_name"]; got != "AI 散户·保守型" {
		t.Fatalf("display_name = %v", got)
	}
}

func TestValidateRejectsDuplicateIDs(t *testing.T) {
	bad := &Fixture{
		SchemaVersion: 1,
		GeneratedBy:   "test",
		Source:        "test",
		FrozenRules:   map[string]any{"x": true},
		Cases: []Case{
			{ID: "dup", Group: "fee", Inputs: map[string]any{}, Expected: map[string]any{}},
			{ID: "dup", Group: "fee", Inputs: map[string]any{}, Expected: map[string]any{}},
		},
	}
	if err := Validate(bad); err == nil {
		t.Fatal("expected duplicate id error")
	}
}
