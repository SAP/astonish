package launcher

import "testing"

// Host mime tables map some source extensions to binary types (".mmd" Mermaid
// to a karaoke format, ".ts" to MPEG transport stream). Saved text must stay
// textual so review can inspect it; binary sniffing still wins for real bytes.
func TestBotSavedFileMediaTypeKeepsSniffedTextTextual(t *testing.T) {
	text := []byte("graph TD\n  A[Editable source] --> B[Retained file]\n")
	for _, tc := range []struct {
		name   string
		prefix []byte
		want   func(string) bool
	}{
		{"outputs/design.mmd", text, botTextualMediaType},
		{"src/main.ts", []byte("export const x = 1\n"), botTextualMediaType},
		{"outputs/report.md", []byte("# Report\n"), botTextualMediaType},
		{"data.json", []byte("{\"a\":1}\n"), botTextualMediaType},
		{"proof.pdf", []byte("%PDF-1.7\n"), func(m string) bool { return m == "application/pdf" }},
		{"blob.bin", []byte{0, 1, 2, 3, 0xff}, func(m string) bool { return !botTextualMediaType(m) }},
	} {
		if got := botSavedFileMediaType(tc.name, tc.prefix); !tc.want(got) {
			t.Errorf("%s: media=%q", tc.name, got)
		}
	}
}
