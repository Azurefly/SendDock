package proto

import "testing"

func TestServiceURLRules(t *testing.T) {
	for _, raw := range []string{"//example.org", "http://example.org", "https://user:password@example.org", "https://host/a%2fb", "https://host/a/../b", "https://host/#secret", "https://host/?key=token", "https://host:65536", "https://host:0", "https://host\u202e.example", "https://example.com\\foo", "https://x//foo", ""} {
		if _, e := ServiceURL(raw); e == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for raw, want := range map[string]string{" HTTPS://example.org/test-path/ ": "https://example.org/test-path", "http://[::1]:8787/": "http://[::1]:8787", "https://machine.tail.example/senddock": "https://machine.tail.example/senddock", "https://example.org:443/a/.hidden": ""} {
		u, e := ServiceURL(raw)
		if u != want || (e != nil) != (want == "") {
			t.Errorf("%q => %q, %v", raw, u, e)
		}
	}
}
