package common

// StringList reads a []string, or the []any of strings a JSON round trip
// produces, as a new []string; anything else is nil.
func StringList(v any) []string {
	switch l := v.(type) {
	case []string:
		return append([]string(nil), l...)
	case []any:
		var out []string
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
