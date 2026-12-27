package openai

import "testing"

// Zero-argument tool calls (browser_snapshot, browser_take_screenshot, ...)
// arrive from some OpenAI-compatible gateways with "" or "null" arguments.
// They must normalize to an empty object instead of failing the whole turn.
func TestValidatedFunctionCallArguments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		arguments string
		wantErr   bool
		wantLen   int
	}{
		{"empty string", "", false, 0},
		{"whitespace", "  \n", false, 0},
		{"null", "null", false, 0},
		{"empty object", "{}", false, 0},
		{"object", `{"url":"http://localhost:8765"}`, false, 1},
		{"padded object", ` {"a":1} `, false, 1},
		{"truncated", `{"url":"http://loc`, true, 0},
		{"array", `[1,2]`, true, 0},
		{"string", `"x"`, true, 0},
		{"number", `3`, true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			call, err := validatedFunctionCall("call_1", "browser_snapshot", tc.arguments)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q", tc.arguments)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.arguments, err)
			}
			if call.Args == nil || len(call.Args) != tc.wantLen {
				t.Fatalf("args = %#v, want non-nil map of len %d", call.Args, tc.wantLen)
			}
		})
	}
}

func TestValidatedFunctionCallRequiresIdentity(t *testing.T) {
	t.Parallel()
	if _, err := validatedFunctionCall("", "browser_snapshot", "{}"); err == nil {
		t.Fatal("expected error for missing ID")
	}
	if _, err := validatedFunctionCall("call_1", " ", "{}"); err == nil {
		t.Fatal("expected error for missing name")
	}
}
