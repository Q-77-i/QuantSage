// Package golden loads the P6-Sm S0 golden vectors shared with the Python
// reference implementation. The JSON fixture is the single numeric contract;
// the Go engine tests (S1+) compare their outputs against it.
package golden

import (
	"encoding/json"
	"fmt"
	"os"
)

// Case is one golden vector entry. Inputs/Expected are group-specific.
type Case struct {
	ID       string         `json:"id"`
	Group    string         `json:"group"`
	Inputs   map[string]any `json:"inputs"`
	Expected map[string]any `json:"expected"`
}

// Fixture is the parsed p6_market_golden.json.
type Fixture struct {
	SchemaVersion int            `json:"schema_version"`
	GeneratedBy   string         `json:"generated_by"`
	Source        string         `json:"source"`
	FrozenRules   map[string]any `json:"frozen_rules"`
	Cases         []Case         `json:"cases"`
}

// Load reads and validates a fixture file.
func Load(path string) (*Fixture, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read golden fixture: %w", err)
	}
	var fixture Fixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		return nil, fmt.Errorf("parse golden fixture: %w", err)
	}
	if err := Validate(&fixture); err != nil {
		return nil, err
	}
	return &fixture, nil
}

// Validate checks the fixture schema and stable identifiers.
func Validate(fixture *Fixture) error {
	if fixture.SchemaVersion != 1 {
		return fmt.Errorf("unsupported schema_version %d", fixture.SchemaVersion)
	}
	if fixture.GeneratedBy == "" || fixture.Source == "" {
		return fmt.Errorf("generated_by/source must be set")
	}
	if len(fixture.FrozenRules) == 0 {
		return fmt.Errorf("frozen_rules must not be empty")
	}
	if len(fixture.Cases) == 0 {
		return fmt.Errorf("cases must not be empty")
	}
	seen := make(map[string]struct{}, len(fixture.Cases))
	for _, c := range fixture.Cases {
		if c.ID == "" || c.Group == "" {
			return fmt.Errorf("case id/group must be set")
		}
		if _, ok := seen[c.ID]; ok {
			return fmt.Errorf("duplicate case id %q", c.ID)
		}
		seen[c.ID] = struct{}{}
		if c.Inputs == nil || c.Expected == nil {
			return fmt.Errorf("case %q must have inputs and expected", c.ID)
		}
	}
	return nil
}

// Find returns the case with the given id.
func (f *Fixture) Find(id string) (*Case, bool) {
	for i := range f.Cases {
		if f.Cases[i].ID == id {
			return &f.Cases[i], true
		}
	}
	return nil, false
}
