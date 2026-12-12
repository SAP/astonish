package sap

import "testing"

// Independent documented tariff checks, not assertions against the estimator
// itself. High-detail small images may be enlarged before tile accounting.
func TestSAPRasterBudgetTariffs(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		width, height, minimum int64
	}{
		{"gpt-4o-mini", 128, 128, 2833 + 4*5667},
		{"gpt-4o-mini", 1024, 768, 2833 + 4*5667},
		{"anthropic--claude-4.6-sonnet", 1024, 768, (1024*768 + 749) / 750},
		{"gemini-2.5-pro", 128, 128, 258},
	} {
		n, err := sapRasterTokens(tc.name, tc.width, tc.height)
		if err != nil || n < tc.minimum {
			t.Fatalf("%s %dx%d: estimate=%d minimum=%d err=%v", tc.name, tc.width, tc.height, n, tc.minimum, err)
		}
	}
}

func TestSAPClaudeRasterBudgetTariffs(t *testing.T) {
	for _, name := range []string{
		"anthropic--claude-3-sonnet", "anthropic--claude-3-haiku", "anthropic--claude-3-opus",
		"anthropic--claude-3.5-sonnet", "anthropic--claude-3.7-sonnet",
		"anthropic--claude-4-sonnet", "anthropic--claude-4-opus",
		"anthropic--claude-4.5-sonnet", "anthropic--claude-4.5-opus", "anthropic--claude-4.5-haiku",
		"anthropic--claude-4.6-sonnet", "anthropic--claude-4.6-opus",
		"anthropic--claude-4.7-opus", "anthropic--claude-4.8-opus",
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := ModelConfigs[name]; !ok {
				t.Fatal("tariff identity is not in the supported SAP catalog")
			}
			const want = (1024*768+749)/750 + 256
			if got, err := sapRasterTokens(name, 1024, 768); err != nil || got != want {
				t.Fatalf("estimate=%d want=%d err=%v", got, want, err)
			}
		})
	}
}
