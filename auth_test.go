package main

import "testing"

func TestCodeFromPaste(t *testing.T) {
	cases := []struct {
		in, want string
		wantErr  bool
	}{
		{"http://localhost:8765/callback?code=abc123&state=s1", "abc123", false},
		{"  http://localhost:8765/callback?state=s1&code=xyz \n", "xyz", false},
		{"http://localhost:8765/callback?code=abc&state=WRONG", "", true},
		{"http://localhost:8765/callback?error=access_denied&state=s1&code=", "", true},
		{"barecode", "barecode", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, err := codeFromPaste(c.in, "s1")
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("codeFromPaste(%q) = %q, %v; want %q, err=%v", c.in, got, err, c.want, c.wantErr)
		}
	}
}
