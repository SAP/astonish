package process

import (
	"strings"
	"testing"
)

func TestSlugAndFeatureDir(t *testing.T) {
	cases := map[string]string{
		"Add a coupon field to the checkout page": "add-a-coupon-field-to-the-checkout-page",
		"  Fix: login BROKEN!!  ":                 "fix-login-broken",
		"日本語":                                     "feature",
		"":                                        "feature",
	}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Fatalf("Slug(%q) = %q", in, got)
		}
	}
	long := Slug(strings.Repeat("word ", 40))
	if len(long) > 48 || strings.HasSuffix(long, "-") {
		t.Fatalf("long slug %q", long)
	}
	taken := map[string]bool{"x": true, "x-2": true}
	if got := UniqueSlug("x", func(s string) bool { return taken[s] }); got != "x-3" {
		t.Fatalf("unique %q", got)
	}
	if got := UniqueSlug("y", func(s string) bool { return taken[s] }); got != "y" {
		t.Fatalf("unique %q", got)
	}
	if d, err := FeatureDir("docs", "x"); err != nil || d != "docs/x" {
		t.Fatalf("%q %v", d, err)
	}
	if d, err := FeatureDir("design/specs/", "x"); err != nil || d != "design/specs/x" {
		t.Fatalf("%q %v", d, err)
	}
	for _, bad := range [][2]string{{"/abs", "x"}, {"../up", "x"}, {"docs", ".."}, {"docs", "a/b"}, {"", "x"}, {"docs", ""}} {
		if _, err := FeatureDir(bad[0], bad[1]); err == nil {
			t.Fatalf("FeatureDir(%q,%q) accepted", bad[0], bad[1])
		}
	}
	if Branch("x") != "astonish/x" {
		t.Fatal("branch")
	}
}
